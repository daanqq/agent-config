package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"
	"unicode"

	sqlite "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/daanqq/agent-config/common/mcp/session-log-mcp/internal/model"
	"github.com/daanqq/agent-config/common/mcp/session-log-mcp/internal/parser"
)

const (
	schemaVersion       = 5
	maxTotalRawBytes    = 1024 * 1024 // 1 MiB total raw JSONL payload across one sessions_read call
	sqlMaxValueBytes    = 1024 * 1024 // 1 MiB engine-level SQLITE_LIMIT_LENGTH for QuerySQL
)

// OpenOptions configures how Store opens the SQLite database.
type OpenOptions struct {
	ReadOnly bool
}

// Store wraps the SQLite L1/L2 session log index.
type Store struct {
	dbPath   string
	roDSN    string
	db       *sql.DB
	readOnly bool
}

// IndexedFileState records the last indexed state of a transcript for incremental updates.
type IndexedFileState struct {
	SessionID    string
	Agent        string
	Title        string
	FileMtimeNs  int64
	FileSize     int64
	ParsedOffset int64
	StepCount    int
}

// ListOptions filters sessions_list results.
type ListOptions struct {
	Workspace       string
	Agent           string
	Since           string
	Until           string
	IncludeChildren bool
	OnlyCompacted   bool
	Limit           int
}

// SearchOptions filters sessions_search FTS5 results.
type SearchOptions struct {
	Query            string
	Workspace        string
	Agent            string
	SessionID        string
	EventTypes       []string
	Since            string
	Until            string
	IncludeArtifacts bool
	Limit            int
}

// ReadOptions configures sessions_read.
type ReadOptions struct {
	SessionID   string
	FromStep    int
	ToStep      int
	Raw         bool
	MaxRawBytes int
}

// Open opens or initializes the SQLite index at dbPath in read-write mode,
// automatically falling back to read-only if dbPath already exists on a read-only filesystem.
func Open(dbPath string) (*Store, error) {
	return OpenWithOptions(dbPath, OpenOptions{})
}

// OpenWithOptions opens the SQLite index with explicit read-only / read-write control.
func OpenWithOptions(dbPath string, opts OpenOptions) (*Store, error) {
	if opts.ReadOnly {
		return openReadOnly(dbPath)
	}

	s, rwErr := openReadWrite(dbPath)
	if rwErr == nil {
		return s, nil
	}

	// In read-only subagent sandboxes, an existing events.db can still serve all read tools.
	if info, statErr := os.Stat(dbPath); statErr == nil && !info.IsDir() {
		if ro, roErr := openReadOnly(dbPath); roErr == nil {
			return ro, nil
		}
	}
	return nil, rwErr
}

func sqliteURIPath(dbPath string) string {
	return strings.ReplaceAll(url.PathEscape(dbPath), "%2F", "/")
}

func openReadWrite(dbPath string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		return nil, fmt.Errorf("create db dir: %w", err)
	}
	dsn := fmt.Sprintf("file:%s?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(ON)&_pragma=temp_store(MEMORY)&_pragma=cache_size(-32000)",
		sqliteURIPath(dbPath))

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// Single writer connection prevents SQLITE_BUSY contention inside the process.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("ping sqlite: %w", err)
	}
	_ = os.Chmod(dbPath, 0o600)

	roDSN := fmt.Sprintf("file:%s?mode=ro&_pragma=query_only(ON)&_pragma=busy_timeout(3000)",
		sqliteURIPath(dbPath))
	s := &Store{dbPath: dbPath, roDSN: roDSN, db: db, readOnly: false}
	if err := s.ensureSchema(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func isBusyOrLockedErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "busy") || strings.Contains(msg, "locked")
}

func isReadOnlyFSOpenErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "readonly") ||
		strings.Contains(msg, "read-only") ||
		strings.Contains(msg, "permission denied")
}

func openReadOnly(dbPath string) (*Store, error) {
	info, statErr := os.Stat(dbPath)
	if statErr != nil {
		return nil, fmt.Errorf("open read-only sqlite: %w", statErr)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("open read-only sqlite: %s is a directory", dbPath)
	}

	escaped := sqliteURIPath(dbPath)
	primaryDSN := fmt.Sprintf("file:%s?mode=ro&_pragma=query_only(ON)&_pragma=busy_timeout(3000)", escaped)
	immutableDSN := fmt.Sprintf("file:%s?mode=ro&immutable=1&_pragma=query_only(ON)", escaped)

	tryOpen := func(dsn string) (*Store, error) {
		db, err := sql.Open("sqlite", dsn)
		if err != nil {
			return nil, err
		}
		db.SetMaxOpenConns(1)
		db.SetMaxIdleConns(1)
		var ver int
		if err := db.QueryRow(`PRAGMA user_version`).Scan(&ver); err != nil {
			db.Close()
			return nil, err
		}
		if ver != schemaVersion {
			db.Close()
			return nil, fmt.Errorf("index schema version mismatch: got %d, want %d (run session-log-mcp --index-only)", ver, schemaVersion)
		}
		return &Store{dbPath: dbPath, roDSN: dsn, db: db, readOnly: true}, nil
	}

	s, err := tryOpen(primaryDSN)
	if err == nil {
		return s, nil
	}
	// Never use immutable=1 on SQLITE_BUSY / locked live WAL databases.
	if isBusyOrLockedErr(err) {
		return nil, fmt.Errorf("open read-only sqlite: %w", err)
	}
	// Only fall back to immutable=1 when the existing DB resides on a read-only filesystem
	// (EROFS / EACCES / EPERM blocking -shm creation).
	if isReadOnlyFSOpenErr(err) || dirIsReadOnly(filepath.Dir(dbPath)) {
		if imm, immErr := tryOpen(immutableDSN); immErr == nil {
			return imm, nil
		}
	}
	return nil, fmt.Errorf("open read-only sqlite: %w", err)
}

func dirIsReadOnly(dir string) bool {
	f, err := os.CreateTemp(dir, ".ro-probe-*")
	if err != nil {
		return errors.Is(err, syscall.EROFS) || errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM)
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return false
}

// IsReadOnly reports whether the store was opened in read-only mode (or fell back to it).
func (s *Store) IsReadOnly() bool {
	return s.readOnly
}

// Close closes the underlying SQLite database.
func (s *Store) Close() error {
	if s.db == nil {
		return nil
	}
	return s.db.Close()
}

// DBPath returns the database file path.
func (s *Store) DBPath() string {
	return s.dbPath
}

func (s *Store) ensureSchema() error {
	var ver int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&ver); err != nil {
		return fmt.Errorf("read user_version: %w", err)
	}
	if ver == schemaVersion {
		return nil
	}

	// Acquire an immediate write lock and re-check user_version inside the transaction
	// so two processes starting simultaneously never drop each other's newly created tables.
	ctx := context.Background()
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire schema conn: %w", err)
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return fmt.Errorf("begin immediate schema tx: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(ctx, "ROLLBACK")
		}
	}()

	if err := conn.QueryRowContext(ctx, "PRAGMA user_version").Scan(&ver); err != nil {
		return fmt.Errorf("re-read user_version: %w", err)
	}
	if ver == schemaVersion {
		if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
			return err
		}
		committed = true
		return nil
	}

	// Fast in-place migrations from v3/v4 -> v5 without rebuilding the 2GB index.
	// Existing non-empty migrated titles receive conservative rank 3 so legacy custom-titles
	// are never downgraded by later incremental ai-title/summary records.
	if ver == 3 || ver == 4 {
		if ver == 3 {
			if _, err := conn.ExecContext(ctx, `ALTER TABLE sessions ADD COLUMN title_rank INTEGER NOT NULL DEFAULT 0`); err != nil {
				return fmt.Errorf("migrate v3->v5: %w", err)
			}
		}
		if _, err := conn.ExecContext(ctx, `UPDATE sessions SET title_rank = 3 WHERE title != '' AND title_rank = 0`); err != nil {
			return fmt.Errorf("migrate title_rank backfill: %w", err)
		}
		if _, err := conn.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version = %d`, schemaVersion)); err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
			return err
		}
		committed = true
		return nil
	}

	// Derived index over immutable logs: rebuild cleanly on version change.
	ddl := []string{
		`DROP TRIGGER IF EXISTS artifacts_ad`,
		`DROP TRIGGER IF EXISTS artifacts_ai`,
		`DROP TRIGGER IF EXISTS events_ad`,
		`DROP TRIGGER IF EXISTS events_ai`,
		`DROP TABLE IF EXISTS artifacts_fts`,
		`DROP TABLE IF EXISTS artifacts`,
		`DROP TABLE IF EXISTS events_fts`,
		`DROP TABLE IF EXISTS events`,
		`DROP TABLE IF EXISTS sessions`,
		`CREATE TABLE sessions (
			session_id TEXT PRIMARY KEY,
			agent TEXT NOT NULL,
			profile TEXT NOT NULL DEFAULT '',
			workspace TEXT NOT NULL DEFAULT '',
			title TEXT NOT NULL DEFAULT '',
			title_rank INTEGER NOT NULL DEFAULT 0,
			preview TEXT NOT NULL DEFAULT '',
			parent_session_id TEXT NOT NULL DEFAULT '',
			started_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT '',
			step_count INTEGER NOT NULL DEFAULT 0,
			has_compaction INTEGER NOT NULL DEFAULT 0,
			transcript_path TEXT NOT NULL DEFAULT '',
			file_mtime_ns INTEGER NOT NULL DEFAULT 0,
			file_size INTEGER NOT NULL DEFAULT 0,
			parsed_offset INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE INDEX idx_sessions_updated_at ON sessions(updated_at DESC)`,
		`CREATE INDEX idx_sessions_workspace ON sessions(workspace)`,
		`CREATE INDEX idx_sessions_agent ON sessions(agent)`,
		`CREATE INDEX idx_sessions_transcript_path ON sessions(transcript_path)`,
		`CREATE TABLE events (
			id INTEGER PRIMARY KEY,
			session_id TEXT NOT NULL,
			step_index INTEGER NOT NULL,
			created_at TEXT NOT NULL DEFAULT '',
			source TEXT NOT NULL DEFAULT '',
			event_type TEXT NOT NULL DEFAULT '',
			model TEXT NOT NULL DEFAULT '',
			text_clean TEXT NOT NULL DEFAULT '',
			tool_names TEXT NOT NULL DEFAULT '',
			files_touched TEXT NOT NULL DEFAULT '',
			error_text TEXT NOT NULL DEFAULT '',
			byte_offset INTEGER NOT NULL DEFAULT 0,
			byte_len INTEGER NOT NULL DEFAULT 0,
			UNIQUE (session_id, step_index),
			FOREIGN KEY (session_id) REFERENCES sessions(session_id) ON DELETE CASCADE
		)`,
		`CREATE INDEX idx_events_created_at ON events(created_at DESC)`,
		`CREATE INDEX idx_events_type ON events(event_type)`,
		`CREATE VIRTUAL TABLE events_fts USING fts5(
			session_id UNINDEXED,
			step_index UNINDEXED,
			text_clean,
			tool_names,
			files_touched,
			error_text,
			content='events',
			content_rowid='id',
			tokenize='unicode61'
		)`,
		`CREATE TRIGGER events_ai AFTER INSERT ON events BEGIN
			INSERT INTO events_fts(rowid, session_id, step_index, text_clean, tool_names, files_touched, error_text)
			VALUES (new.id, new.session_id, new.step_index, new.text_clean, new.tool_names, new.files_touched, new.error_text);
		END`,
		`CREATE TRIGGER events_ad AFTER DELETE ON events BEGIN
			INSERT INTO events_fts(events_fts, rowid, session_id, step_index, text_clean, tool_names, files_touched, error_text)
			VALUES ('delete', old.id, old.session_id, old.step_index, old.text_clean, old.tool_names, old.files_touched, old.error_text);
		END`,
		`CREATE TABLE artifacts (
			id INTEGER PRIMARY KEY,
			session_id TEXT NOT NULL,
			artifact_path TEXT NOT NULL,
			name TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT '',
			file_mtime_ns INTEGER NOT NULL DEFAULT 0,
			file_size INTEGER NOT NULL DEFAULT 0,
			content TEXT NOT NULL DEFAULT '',
			UNIQUE (session_id, artifact_path),
			FOREIGN KEY (session_id) REFERENCES sessions(session_id) ON DELETE CASCADE
		)`,
		`CREATE VIRTUAL TABLE artifacts_fts USING fts5(
			session_id UNINDEXED,
			artifact_path UNINDEXED,
			name,
			content,
			content='artifacts',
			content_rowid='id',
			tokenize='unicode61'
		)`,
		`CREATE TRIGGER artifacts_ai AFTER INSERT ON artifacts BEGIN
			INSERT INTO artifacts_fts(rowid, session_id, artifact_path, name, content)
			VALUES (new.id, new.session_id, new.artifact_path, new.name, new.content);
		END`,
		`CREATE TRIGGER artifacts_ad AFTER DELETE ON artifacts BEGIN
			INSERT INTO artifacts_fts(artifacts_fts, rowid, session_id, artifact_path, name, content)
			VALUES ('delete', old.id, old.session_id, old.artifact_path, old.name, old.content);
		END`,
		fmt.Sprintf(`PRAGMA user_version = %d`, schemaVersion),
	}

	for _, stmt := range ddl {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("init schema (%s): %w", stmt[:min(40, len(stmt))], err)
		}
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return err
	}
	committed = true
	return nil
}

// IndexedFilesByPath returns a map of transcript_path -> IndexedFileState for fast change detection.
func (s *Store) IndexedFilesByPath() (map[string]IndexedFileState, error) {
	rows, err := s.db.Query(`SELECT transcript_path, session_id, agent, title, file_mtime_ns, file_size, parsed_offset, step_count FROM sessions`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[string]IndexedFileState)
	for rows.Next() {
		var path string
		var st IndexedFileState
		if err := rows.Scan(&path, &st.SessionID, &st.Agent, &st.Title, &st.FileMtimeNs, &st.FileSize, &st.ParsedOffset, &st.StepCount); err != nil {
			return nil, err
		}
		out[path] = st
	}
	return out, rows.Err()
}

// IndexedArtifactsByPath returns a map of artifact_path -> file_mtime_ns.
func (s *Store) IndexedArtifactsByPath() (map[string]int64, error) {
	rows, err := s.db.Query(`SELECT artifact_path, file_mtime_ns FROM artifacts`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[string]int64)
	for rows.Next() {
		var p string
		var mtime int64
		if err := rows.Scan(&p, &mtime); err != nil {
			return nil, err
		}
		out[p] = mtime
	}
	return out, rows.Err()
}

// UpdateSessionTitles applies delayed external title updates (e.g. session_index.jsonl,
// custom-title.json, conversation_summaries.db) without re-parsing unchanged transcripts.
func (s *Store) UpdateSessionTitles(updates map[string]string) error {
	if s.readOnly || len(updates) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	stmt, err := tx.Prepare(`UPDATE sessions SET title = ?, title_rank = 3 WHERE session_id = ?`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for sid, title := range updates {
		if sid == "" || title == "" {
			continue
		}
		if _, err := stmt.Exec(title, sid); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// PruneAgentMissing removes sessions and artifacts for agent whose source files no longer exist on disk.
// Callers must only invoke this after successfully scanning the provider's root directories.
func (s *Store) PruneAgentMissing(agent string, keepTranscripts map[string]bool, keepArtifacts map[string]bool) (int, int, error) {
	if s.readOnly || agent == "" {
		return 0, 0, nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()

	var dropSessions []string
	rows, err := tx.Query(`SELECT session_id, transcript_path FROM sessions WHERE agent = ?`, agent)
	if err != nil {
		return 0, 0, err
	}
	for rows.Next() {
		var sid, path string
		if err := rows.Scan(&sid, &path); err != nil {
			rows.Close()
			return 0, 0, err
		}
		if !keepTranscripts[path] {
			dropSessions = append(dropSessions, sid)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, 0, err
	}

	for _, sid := range dropSessions {
		if _, err := tx.Exec(`DELETE FROM sessions WHERE session_id = ?`, sid); err != nil {
			return 0, 0, err
		}
	}

	var dropArtifacts []struct{ sid, path string }
	aRows, err := tx.Query(`
		SELECT a.session_id, a.artifact_path
		FROM artifacts a
		JOIN sessions s ON s.session_id = a.session_id
		WHERE s.agent = ?`, agent)
	if err != nil {
		return 0, 0, err
	}
	for aRows.Next() {
		var sid, path string
		if err := aRows.Scan(&sid, &path); err != nil {
			aRows.Close()
			return 0, 0, err
		}
		if !keepArtifacts[path] {
			dropArtifacts = append(dropArtifacts, struct{ sid, path string }{sid, path})
		}
	}
	aRows.Close()
	if err := aRows.Err(); err != nil {
		return 0, 0, err
	}

	for _, item := range dropArtifacts {
		if _, err := tx.Exec(`DELETE FROM artifacts WHERE session_id = ? AND artifact_path = ?`, item.sid, item.path); err != nil {
			return 0, 0, err
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, 0, err
	}
	return len(dropSessions), len(dropArtifacts), nil
}

// UpsertParsedSessions writes a batch of full or incremental session parse results in one transaction.
func (s *Store) UpsertParsedSessions(results []*model.ParseResult, incremental map[string]bool) error {
	if s.readOnly || len(results) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// Full re-parse overwrites all session fields so rewritten/truncated files never retain stale metadata.
	stmtSessionFull, err := tx.Prepare(`
		INSERT INTO sessions (
			session_id, agent, profile, workspace, title, title_rank, preview, parent_session_id,
			started_at, updated_at, step_count, has_compaction, transcript_path,
			file_mtime_ns, file_size, parsed_offset
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(session_id) DO UPDATE SET
			agent = excluded.agent,
			profile = excluded.profile,
			workspace = excluded.workspace,
			title = excluded.title,
			title_rank = excluded.title_rank,
			preview = excluded.preview,
			parent_session_id = excluded.parent_session_id,
			started_at = excluded.started_at,
			updated_at = excluded.updated_at,
			step_count = excluded.step_count,
			has_compaction = excluded.has_compaction,
			transcript_path = excluded.transcript_path,
			file_mtime_ns = excluded.file_mtime_ns,
			file_size = excluded.file_size,
			parsed_offset = excluded.parsed_offset
	`)
	if err != nil {
		return err
	}
	defer stmtSessionFull.Close()

	// Incremental append preserves first-turn preview/workspace/started_at, applies higher-ranked
	// titles (or explicit rank-3 renames), fills empty titles, and never rolls back cursors.
	stmtSessionInc, err := tx.Prepare(`
		INSERT INTO sessions (
			session_id, agent, profile, workspace, title, title_rank, preview, parent_session_id,
			started_at, updated_at, step_count, has_compaction, transcript_path,
			file_mtime_ns, file_size, parsed_offset
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(session_id) DO UPDATE SET
			agent = excluded.agent,
			profile = CASE WHEN sessions.profile != '' THEN sessions.profile ELSE excluded.profile END,
			workspace = CASE WHEN sessions.workspace != '' THEN sessions.workspace ELSE excluded.workspace END,
			title = CASE
				WHEN excluded.title != '' AND (sessions.title = '' OR excluded.title_rank > sessions.title_rank OR excluded.title_rank >= 3) THEN excluded.title
				ELSE sessions.title
			END,
			title_rank = CASE
				WHEN excluded.title != '' AND (sessions.title = '' OR excluded.title_rank > sessions.title_rank OR excluded.title_rank >= 3) THEN excluded.title_rank
				ELSE sessions.title_rank
			END,
			preview = CASE WHEN sessions.preview != '' THEN sessions.preview ELSE excluded.preview END,
			parent_session_id = CASE WHEN sessions.parent_session_id != '' THEN sessions.parent_session_id ELSE excluded.parent_session_id END,
			started_at = CASE WHEN sessions.started_at = '' OR (excluded.started_at != '' AND excluded.started_at < sessions.started_at) THEN excluded.started_at ELSE sessions.started_at END,
			updated_at = CASE WHEN excluded.updated_at > sessions.updated_at THEN excluded.updated_at ELSE sessions.updated_at END,
			step_count = MAX(sessions.step_count, excluded.step_count),
			has_compaction = CASE WHEN excluded.has_compaction = 1 THEN 1 ELSE sessions.has_compaction END,
			transcript_path = excluded.transcript_path,
			file_mtime_ns = MAX(sessions.file_mtime_ns, excluded.file_mtime_ns),
			file_size = MAX(sessions.file_size, excluded.file_size),
			parsed_offset = MAX(sessions.parsed_offset, excluded.parsed_offset)
	`)
	if err != nil {
		return err
	}
	defer stmtSessionInc.Close()

	stmtEvent, err := tx.Prepare(`
		INSERT INTO events (
			session_id, step_index, created_at, source, event_type, model,
			text_clean, tool_names, files_touched, error_text, byte_offset, byte_len
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return err
	}
	defer stmtEvent.Close()

	stmtDelEventOne, err := tx.Prepare(`DELETE FROM events WHERE session_id = ? AND step_index = ?`)
	if err != nil {
		return err
	}
	defer stmtDelEventOne.Close()

	stmtArtifact, err := tx.Prepare(`
		INSERT INTO artifacts (
			session_id, artifact_path, name, updated_at, file_mtime_ns, file_size, content
		) VALUES (?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return err
	}
	defer stmtArtifact.Close()

	stmtDelArtifact, err := tx.Prepare(`DELETE FROM artifacts WHERE session_id = ? AND artifact_path = ?`)
	if err != nil {
		return err
	}
	defer stmtDelArtifact.Close()

	for _, res := range results {
		if res == nil || res.Session.SessionID == "" {
			continue
		}
		sess := res.Session
		isInc := incremental[sess.SessionID]

		if !isInc {
			if _, err := tx.Exec(`DELETE FROM events WHERE session_id = ?`, sess.SessionID); err != nil {
				return err
			}
		}

		hasComp := 0
		if sess.HasCompaction {
			hasComp = 1
		}
		startedAt := sess.StartedAt
		if norm := parser.NormalizeTimestamp(startedAt); norm != "" {
			startedAt = norm
		}
		updatedAt := sess.UpdatedAt
		if norm := parser.NormalizeTimestamp(updatedAt); norm != "" {
			updatedAt = norm
		}
		titleRank := sess.TitleRank
		if titleRank == 0 && sess.Title != "" {
			titleRank = 1
		}
		sessionStmt := stmtSessionFull
		if isInc {
			sessionStmt = stmtSessionInc
		}
		if _, err := sessionStmt.Exec(
			sess.SessionID, sess.Agent, sess.Profile, sess.Workspace, sess.Title, titleRank, sess.Preview,
			sess.ParentSessionID, startedAt, updatedAt, sess.StepCount, hasComp,
			sess.TranscriptPath, sess.FileMtimeNs, sess.FileSize, res.NewOffset,
		); err != nil {
			return fmt.Errorf("upsert session %s: %w", sess.SessionID, err)
		}

		for _, ev := range res.Events {
			// Delete only the specific step_index being written so out-of-order steps never wipe
			// higher-numbered steps and duplicate step_index entries within one file never fail the batch.
			if _, err := stmtDelEventOne.Exec(sess.SessionID, ev.StepIndex); err != nil {
				return err
			}
			evCreatedAt := ev.CreatedAt
			if norm := parser.NormalizeTimestamp(evCreatedAt); norm != "" {
				evCreatedAt = norm
			}
			if _, err := stmtEvent.Exec(
				sess.SessionID, ev.StepIndex, evCreatedAt, ev.Source, ev.EventType, ev.Model,
				ev.TextClean, ev.ToolNames, ev.FilesTouched, ev.ErrorText, ev.ByteOffset, ev.ByteLen,
			); err != nil {
				return fmt.Errorf("insert event %s#%d: %w", sess.SessionID, ev.StepIndex, err)
			}
		}

		for _, art := range res.Artifacts {
			if _, err := stmtDelArtifact.Exec(sess.SessionID, art.ArtifactPath); err != nil {
				return err
			}
			artUpdatedAt := art.UpdatedAt
			if norm := parser.NormalizeTimestamp(artUpdatedAt); norm != "" {
				artUpdatedAt = norm
			}
			if _, err := stmtArtifact.Exec(
				sess.SessionID, art.ArtifactPath, art.Name, artUpdatedAt, art.FileMtimeNs, art.FileSize, art.Content,
			); err != nil {
				return fmt.Errorf("insert artifact %s: %w", art.ArtifactPath, err)
			}
		}
	}

	return tx.Commit()
}

var reDateOnly = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

// expandUntilBound expands a YYYY-MM-DD date to include the entire UTC day.
func expandUntilBound(raw string) string {
	s := strings.TrimSpace(raw)
	if reDateOnly.MatchString(s) {
		return s + "T23:59:59.999Z"
	}
	if norm := parser.NormalizeTimestamp(s); norm != "" {
		return norm
	}
	return s
}

func normalizeSinceBound(raw string) string {
	s := strings.TrimSpace(raw)
	if reDateOnly.MatchString(s) {
		return s + "T00:00:00.000Z"
	}
	if norm := parser.NormalizeTimestamp(s); norm != "" {
		return norm
	}
	return s
}

// ListSessions lists indexed sessions matching filters, newest first.
func (s *Store) ListSessions(opts ListOptions) ([]model.Session, error) {
	limit := opts.Limit
	if limit <= 0 {
		limit = 30
	}
	if limit > 200 {
		limit = 200
	}

	where := []string{"1=1"}
	args := []any{}
	if opts.Workspace != "" {
		where = append(where, "workspace LIKE ?")
		args = append(args, "%"+opts.Workspace+"%")
	}
	if opts.Agent != "" {
		where = append(where, "agent = ?")
		args = append(args, opts.Agent)
	}
	if opts.Since != "" {
		where = append(where, "updated_at >= ?")
		args = append(args, normalizeSinceBound(opts.Since))
	}
	if opts.Until != "" {
		where = append(where, "updated_at <= ?")
		args = append(args, expandUntilBound(opts.Until))
	}
	if !opts.IncludeChildren {
		where = append(where, "parent_session_id = '' AND profile != 'subagent'")
	}
	if opts.OnlyCompacted {
		where = append(where, "has_compaction = 1")
	}
	args = append(args, limit)

	q := fmt.Sprintf(`
		SELECT session_id, agent, profile, workspace, title, preview, parent_session_id,
		       started_at, updated_at, step_count, has_compaction, transcript_path
		FROM sessions
		WHERE %s
		ORDER BY updated_at DESC
		LIMIT ?`, strings.Join(where, " AND "))

	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]model.Session, 0)
	for rows.Next() {
		var sess model.Session
		var hasComp int
		if err := rows.Scan(
			&sess.SessionID, &sess.Agent, &sess.Profile, &sess.Workspace, &sess.Title,
			&sess.Preview, &sess.ParentSessionID, &sess.StartedAt, &sess.UpdatedAt,
			&sess.StepCount, &hasComp, &sess.TranscriptPath,
		); err != nil {
			return nil, err
		}
		sess.HasCompaction = hasComp != 0
		out = append(out, sess)
	}
	return out, rows.Err()
}

// Search runs FTS5 full-text search across events (and optionally artifacts), merging by BM25 rank.
func (s *Store) Search(opts SearchOptions) ([]model.SearchHit, error) {
	query := strings.TrimSpace(opts.Query)
	if query == "" {
		return nil, fmt.Errorf("query must not be empty")
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}

	effectiveQuery := query
	hits, err := s.searchEvents(effectiveQuery, opts, limit)
	if err != nil {
		safeQuery := quoteFTSQuery(query)
		if safeQuery != "" && safeQuery != effectiveQuery {
			hits, err = s.searchEvents(safeQuery, opts, limit)
			if err == nil {
				effectiveQuery = safeQuery
			}
		}
		if err != nil {
			return nil, fmt.Errorf("fts search failed: %w", err)
		}
	}

	includeArt := opts.IncludeArtifacts && shouldIncludeArtifacts(opts.EventTypes)
	if includeArt {
		artHits, aErr := s.searchArtifacts(effectiveQuery, opts, limit)
		if aErr != nil {
			safeQuery := quoteFTSQuery(query)
			if safeQuery != "" && safeQuery != effectiveQuery {
				artHits, aErr = s.searchArtifacts(safeQuery, opts, limit)
			}
		}
		if aErr == nil && len(artHits) > 0 {
			hits = mergeEventAndArtifactHits(hits, artHits, limit)
		}
	}
	if hits == nil {
		hits = make([]model.SearchHit, 0)
	}
	return hits, nil
}

func shouldIncludeArtifacts(eventTypes []string) bool {
	if len(eventTypes) == 0 {
		return true
	}
	for _, t := range eventTypes {
		if strings.EqualFold(strings.TrimSpace(t), "artifact") {
			return true
		}
	}
	return false
}

func (s *Store) searchEvents(ftsQuery string, opts SearchOptions, limit int) ([]model.SearchHit, error) {
	where := []string{"events_fts MATCH ?"}
	args := []any{ftsQuery}

	if opts.Workspace != "" {
		where = append(where, "s.workspace LIKE ?")
		args = append(args, "%"+opts.Workspace+"%")
	}
	if opts.Agent != "" {
		where = append(where, "s.agent = ?")
		args = append(args, opts.Agent)
	}
	if opts.SessionID != "" {
		where = append(where, "e.session_id = ?")
		args = append(args, opts.SessionID)
	}
	if opts.Since != "" {
		where = append(where, "e.created_at >= ?")
		args = append(args, normalizeSinceBound(opts.Since))
	}
	if opts.Until != "" {
		where = append(where, "e.created_at <= ?")
		args = append(args, expandUntilBound(opts.Until))
	}
	if len(opts.EventTypes) > 0 {
		placeholders := make([]string, len(opts.EventTypes))
		for i, t := range opts.EventTypes {
			placeholders[i] = "?"
			args = append(args, t)
		}
		where = append(where, fmt.Sprintf("(e.event_type IN (%s) OR e.source IN (%s))",
			strings.Join(placeholders, ","), strings.Join(placeholders, ",")))
		for _, t := range opts.EventTypes {
			args = append(args, t)
		}
	}
	args = append(args, limit)

	// Column index -1 lets FTS5 pick the best matching column (text_clean, tool_names, files_touched, or error_text).
	q := fmt.Sprintf(`
		SELECT e.session_id, s.agent, s.workspace, s.title, e.step_index,
		       e.created_at, e.source, e.event_type, e.tool_names,
		       snippet(events_fts, -1, '[', ']', '...', 24) AS snip,
		       bm25(events_fts, 0.0, 0.0, 1.0, 1.5, 1.5, 1.2) AS rank
		FROM events_fts
		JOIN events e ON e.id = events_fts.rowid
		JOIN sessions s ON s.session_id = e.session_id
		WHERE %s
		ORDER BY rank ASC
		LIMIT ?`, strings.Join(where, " AND "))

	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	hits := make([]model.SearchHit, 0)
	for rows.Next() {
		var h model.SearchHit
		var stepIdx int
		h.Kind = "event"
		if err := rows.Scan(
			&h.SessionID, &h.Agent, &h.Workspace, &h.Title, &stepIdx,
			&h.CreatedAt, &h.Source, &h.EventType, &h.ToolNames, &h.Snippet, &h.Rank,
		); err != nil {
			return nil, err
		}
		h.StepIndex = &stepIdx
		hits = append(hits, h)
	}
	return hits, rows.Err()
}

func (s *Store) searchArtifacts(ftsQuery string, opts SearchOptions, limit int) ([]model.SearchHit, error) {
	where := []string{"artifacts_fts MATCH ?"}
	args := []any{ftsQuery}
	if opts.Workspace != "" {
		where = append(where, "s.workspace LIKE ?")
		args = append(args, "%"+opts.Workspace+"%")
	}
	if opts.Agent != "" {
		where = append(where, "s.agent = ?")
		args = append(args, opts.Agent)
	}
	if opts.SessionID != "" {
		where = append(where, "a.session_id = ?")
		args = append(args, opts.SessionID)
	}
	if opts.Since != "" {
		where = append(where, "a.updated_at >= ?")
		args = append(args, normalizeSinceBound(opts.Since))
	}
	if opts.Until != "" {
		where = append(where, "a.updated_at <= ?")
		args = append(args, expandUntilBound(opts.Until))
	}
	args = append(args, limit)

	q := fmt.Sprintf(`
		SELECT a.session_id, s.agent, s.workspace, s.title, a.artifact_path, a.updated_at,
		       snippet(artifacts_fts, -1, '[', ']', '...', 24) AS snip,
		       bm25(artifacts_fts, 0.0, 0.0, 2.0, 1.0) AS rank
		FROM artifacts_fts
		JOIN artifacts a ON a.id = artifacts_fts.rowid
		JOIN sessions s ON s.session_id = a.session_id
		WHERE %s
		ORDER BY rank ASC
		LIMIT ?`, strings.Join(where, " AND "))

	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	hits := make([]model.SearchHit, 0)
	for rows.Next() {
		var h model.SearchHit
		h.Kind = "artifact"
		if err := rows.Scan(
			&h.SessionID, &h.Agent, &h.Workspace, &h.Title, &h.Artifact, &h.CreatedAt,
			&h.Snippet, &h.Rank,
		); err != nil {
			return nil, err
		}
		hits = append(hits, h)
	}
	return hits, rows.Err()
}

// mergeEventAndArtifactHits combines event and artifact FTS5 results by BM25 rank while
// guaranteeing artifacts are not completely drowned out by IDF scale differences across tables.
func mergeEventAndArtifactHits(events, artifacts []model.SearchHit, limit int) []model.SearchHit {
	merged := make([]model.SearchHit, 0, len(events)+len(artifacts))
	merged = append(merged, events...)
	merged = append(merged, artifacts...)
	sort.SliceStable(merged, func(i, j int) bool {
		return merged[i].Rank < merged[j].Rank
	})
	if len(merged) <= limit {
		return merged
	}
	top := merged[:limit]
	for _, h := range top {
		if h.Kind == "artifact" {
			return top
		}
	}
	// Pure BM25 rank dropped all artifacts (common because events_fts has far larger N);
	// reserve a modest quota for the top matching artifacts.
	quota := min(len(artifacts), max(1, limit/4))
	eventSlots := max(0, limit-quota)
	out := make([]model.SearchHit, 0, limit)
	out = append(out, events[:min(len(events), eventSlots)]...)
	out = append(out, artifacts[:quota]...)
	return out
}

// quoteFTSQuery quotes every whitespace-delimited token literally so fallback searches
// never invert meaning on English words like "not", "and", or "or".
func quoteFTSQuery(q string) string {
	fields := strings.Fields(q)
	if len(fields) == 0 {
		return ""
	}
	parts := make([]string, 0, len(fields))
	for _, f := range fields {
		clean := strings.ReplaceAll(f, `"`, `""`)
		parts = append(parts, `"`+clean+`"`)
	}
	return strings.Join(parts, " ")
}

// ReadSession reads a contiguous window of events from a session, optionally reading raw JSONL lines.
func (s *Store) ReadSession(opts ReadOptions) (*model.ReadSessionResult, error) {
	if opts.SessionID == "" {
		return nil, fmt.Errorf("session_id is required")
	}
	var sess model.Session
	var hasComp int
	err := s.db.QueryRow(`
		SELECT session_id, agent, profile, workspace, title, preview, parent_session_id,
		       started_at, updated_at, step_count, has_compaction, transcript_path
		FROM sessions WHERE session_id = ?`, opts.SessionID).Scan(
		&sess.SessionID, &sess.Agent, &sess.Profile, &sess.Workspace, &sess.Title,
		&sess.Preview, &sess.ParentSessionID, &sess.StartedAt, &sess.UpdatedAt,
		&sess.StepCount, &hasComp, &sess.TranscriptPath,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("session not found: %s", opts.SessionID)
		}
		return nil, err
	}
	sess.HasCompaction = hasComp != 0

	fromStep := opts.FromStep
	if fromStep < 0 {
		fromStep = 0
	}
	toStep := opts.ToStep
	if toStep < fromStep {
		toStep = fromStep + 19
	}
	// Inclusive range [fromStep..toStep] capped at 100 steps.
	if toStep-fromStep >= 100 {
		toStep = fromStep + 99
	}
	maxRaw := opts.MaxRawBytes
	if maxRaw <= 0 {
		maxRaw = 32768
	}
	if maxRaw > parser.MaxRawLineBytes {
		maxRaw = parser.MaxRawLineBytes
	}

	rows, err := s.db.Query(`
		SELECT step_index, created_at, source, event_type, model, text_clean,
		       tool_names, files_touched, error_text, byte_offset, byte_len
		FROM events
		WHERE session_id = ? AND step_index >= ? AND step_index <= ?
		ORDER BY step_index ASC`, opts.SessionID, fromStep, toStep)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	events := make([]model.ReadEvent, 0)
	totalRawUsed := 0
	for rows.Next() {
		var ev model.ReadEvent
		var byteOffset, byteLen int64
		if err := rows.Scan(
			&ev.StepIndex, &ev.CreatedAt, &ev.Source, &ev.EventType, &ev.Model,
			&ev.Text, &ev.ToolNames, &ev.FilesTouched, &ev.Error, &byteOffset, &byteLen,
		); err != nil {
			return nil, err
		}
		if opts.Raw && byteLen > 0 && sess.TranscriptPath != "" {
			remaining := maxTotalRawBytes - totalRawUsed
			if remaining > 0 {
				budget := min(maxRaw, remaining)
				rawLine, truncated, rErr := parser.ReadRawLine(sess.TranscriptPath, byteOffset, byteLen, budget)
				if rErr == nil {
					ev.Raw = rawLine
					ev.RawTruncated = truncated
					totalRawUsed += len(rawLine)
				}
			} else {
				ev.RawTruncated = true
			}
		}
		events = append(events, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	var artifacts []string
	artRows, err := s.db.Query(`SELECT artifact_path FROM artifacts WHERE session_id = ? ORDER BY name ASC`, opts.SessionID)
	if err == nil {
		defer artRows.Close()
		for artRows.Next() {
			var p string
			if err := artRows.Scan(&p); err == nil {
				artifacts = append(artifacts, p)
			}
		}
	}

	return &model.ReadSessionResult{
		Session:   sess,
		FromStep:  fromStep,
		ToStep:    toStep,
		Events:    events,
		Artifacts: artifacts,
	}, nil
}

// validateReadOnlySQL tokenizes SQL outside comments and quoted strings/identifiers to enforce
// a single read-only SELECT / WITH / EXPLAIN statement. For WITH CTEs (including under EXPLAIN),
// it also verifies the top-level main statement following the CTE definitions is SELECT or VALUES,
// rejecting EXPLAIN WITH ... DELETE/UPDATE/INSERT while allowing aliases like AS release/update.
func validateReadOnlySQL(sqlText string) error {
	trimmed := strings.TrimSpace(sqlText)
	if trimmed == "" {
		return fmt.Errorf("sql query must not be empty")
	}

	type sqlTok struct {
		text  string
		depth int
	}
	var toks []sqlTok
	seenSemicolon := false
	depth := 0
	n := len(trimmed)
	for i := 0; i < n; {
		ch := trimmed[i]
		if unicode.IsSpace(rune(ch)) {
			i++
			continue
		}
		if ch == '-' && i+1 < n && trimmed[i+1] == '-' {
			i += 2
			for i < n && trimmed[i] != '\n' {
				i++
			}
			continue
		}
		if ch == '/' && i+1 < n && trimmed[i+1] == '*' {
			i += 2
			for i+1 < n && !(trimmed[i] == '*' && trimmed[i+1] == '/') {
				i++
			}
			if i+1 < n {
				i += 2
			} else {
				i = n
			}
			continue
		}
		if seenSemicolon {
			return fmt.Errorf("only a single SQL statement is allowed")
		}
		if ch == ';' {
			seenSemicolon = true
			i++
			continue
		}
		if ch == '\'' || ch == '"' || ch == '`' {
			quote := ch
			i++
			for i < n {
				if trimmed[i] == quote {
					if i+1 < n && trimmed[i+1] == quote {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			continue
		}
		if ch == '[' {
			i++
			for i < n && trimmed[i] != ']' {
				i++
			}
			if i < n {
				i++
			}
			continue
		}
		if ch == '(' {
			toks = append(toks, sqlTok{text: "(", depth: depth})
			depth++
			i++
			continue
		}
		if ch == ')' {
			if depth > 0 {
				depth--
			}
			toks = append(toks, sqlTok{text: ")", depth: depth})
			i++
			continue
		}
		if ch == ',' {
			toks = append(toks, sqlTok{text: ",", depth: depth})
			i++
			continue
		}
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || ch == '_' {
			start := i
			for i < n && ((trimmed[i] >= 'a' && trimmed[i] <= 'z') ||
				(trimmed[i] >= 'A' && trimmed[i] <= 'Z') ||
				(trimmed[i] >= '0' && trimmed[i] <= '9') ||
				trimmed[i] == '_') {
				i++
			}
			toks = append(toks, sqlTok{text: strings.ToUpper(trimmed[start:i]), depth: depth})
			continue
		}
		i++
	}

	if len(toks) == 0 {
		return fmt.Errorf("sql query must not be empty")
	}

	idx := 0
	if toks[0].text == "EXPLAIN" {
		idx = 1
		if idx+1 < len(toks) && toks[idx].text == "QUERY" && toks[idx+1].text == "PLAN" {
			idx += 2
		}
	}
	if idx >= len(toks) {
		return fmt.Errorf("only read-only SELECT / WITH / EXPLAIN queries are allowed")
	}

	switch toks[idx].text {
	case "SELECT", "VALUES":
		return nil
	case "WITH":
		// Every CTE body closes with ')' at depth 0; the first token after a depth-0 ')'
		// that is not ',' or 'AS' is the main statement keyword and must be SELECT or VALUES.
		for j := idx + 1; j < len(toks)-1; j++ {
			if toks[j].text == ")" && toks[j].depth == 0 {
				next := toks[j+1].text
				if next == "," || next == "AS" {
					continue
				}
				if next == "SELECT" || next == "VALUES" {
					return nil
				}
				return fmt.Errorf("only read-only SELECT / WITH / EXPLAIN queries are allowed")
			}
		}
		return fmt.Errorf("only read-only SELECT / WITH / EXPLAIN queries are allowed")
	}
	return fmt.Errorf("only read-only SELECT / WITH / EXPLAIN queries are allowed")
}

// QuerySQL executes a read-only SQL query against a dedicated read-only SQLite connection.
func (s *Store) QuerySQL(ctx context.Context, sqlText string, maxRows int) (*model.QueryResult, error) {
	if err := validateReadOnlySQL(sqlText); err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(sqlText)
	if maxRows <= 0 {
		maxRows = 100
	}
	if maxRows > 500 {
		maxRows = 500
	}

	roDB, err := sql.Open("sqlite", s.roDSN)
	if err != nil {
		return nil, fmt.Errorf("open read-only sqlite: %w", err)
	}
	defer roDB.Close()

	qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	roConn, err := roDB.Conn(qctx)
	if err != nil {
		return nil, fmt.Errorf("acquire read-only conn: %w", err)
	}
	defer roConn.Close()

	// Cap string/blob allocation inside SQLite itself to block zeroblob/randomblob OOM.
	_, _ = sqlite.Limit(roConn, sqlite3.SQLITE_LIMIT_LENGTH, sqlMaxValueBytes)

	rows, err := roConn.QueryContext(qctx, trimmed)
	if err != nil {
		return nil, fmt.Errorf("query error: %w", err)
	}
	defer rows.Close()

	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}

	resultRows := make([][]any, 0, min(maxRows, 32))
	truncated := false
	for rows.Next() {
		if len(resultRows) >= maxRows {
			truncated = true
			break
		}
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		for i, v := range vals {
			switch tv := v.(type) {
			case []byte:
				str := string(tv)
				if len(str) > 4096 {
					str = parser.TruncateMiddle(str, 4096)
				}
				vals[i] = str
			case string:
				if len(tv) > 4096 {
					vals[i] = parser.TruncateMiddle(tv, 4096)
				}
			}
		}
		resultRows = append(resultRows, vals)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	return &model.QueryResult{
		Columns:   cols,
		Rows:      resultRows,
		RowCount:  len(resultRows),
		Truncated: truncated,
	}, nil
}

// Stats returns high-level counts and size metrics of the index.
func (s *Store) Stats() (*model.IndexStats, error) {
	st := &model.IndexStats{
		DBPath:          s.dbPath,
		SessionsByAgent: make(map[string]int),
	}
	if info, err := os.Stat(s.dbPath); err == nil {
		st.DBSizeBytes = info.Size()
	}
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&st.TotalSessions)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM events`).Scan(&st.TotalEvents)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM artifacts`).Scan(&st.TotalArtifacts)

	rows, err := s.db.Query(`SELECT agent, COUNT(*) FROM sessions GROUP BY agent`)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var ag string
			var cnt int
			if err := rows.Scan(&ag, &cnt); err == nil {
				st.SessionsByAgent[ag] = cnt
			}
		}
	}
	return st, nil
}
