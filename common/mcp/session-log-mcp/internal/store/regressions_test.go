package store

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/daanqq/agent-config/common/mcp/session-log-mcp/internal/model"
)

func openRegTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "reg.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestRegressionsNonMonotonicStepAndMetadataPreservation(t *testing.T) {
	s := openRegTestStore(t)

	// Initial full pass with steps 143..145.
	err := s.UpsertParsedSessions([]*model.ParseResult{{
		Session: model.Session{
			SessionID:      "ag-out-of-order",
			Agent:          "antigravity",
			Workspace:      "/home/user/echat",
			Title:          "Original task title",
			Preview:        "Original first prompt",
			StartedAt:      "2026-12-03T10:00:00Z",
			UpdatedAt:      "2026-12-03T10:05:00Z",
			StepCount:      146,
			HasCompaction:  true,
			TranscriptPath: "/tmp/ag.jsonl",
			FileMtimeNs:    100,
			FileSize:       500,
		},
		Events: []model.Event{
			{SessionID: "ag-out-of-order", StepIndex: 143, CreatedAt: "2026-12-03T10:01:00Z", Source: "user", EventType: "USER_INPUT", TextClean: "step 143 alpha"},
			{SessionID: "ag-out-of-order", StepIndex: 144, CreatedAt: "2026-12-03T10:02:00Z", Source: "assistant", EventType: "PLANNER_RESPONSE", TextClean: "step 144 beta"},
			{SessionID: "ag-out-of-order", StepIndex: 145, CreatedAt: "2026-12-03T10:03:00Z", Source: "tool", EventType: "GENERIC", TextClean: "step 145 gamma"},
		},
		NewOffset: 500,
	}}, map[string]bool{"ag-out-of-order": false})
	if err != nil {
		t.Fatalf("initial upsert: %v", err)
	}

	// Incremental pass arrives with an out-of-order background step 142 and a non-explicit
	// fallback title/preview "ok" (TitleExplicit == false).
	err = s.UpsertParsedSessions([]*model.ParseResult{{
		Session: model.Session{
			SessionID:      "ag-out-of-order",
			Agent:          "antigravity",
			Workspace:      "/tmp/drifted",
			Title:          "ok",
			TitleRank:      1,
			Preview:        "ok",
			UpdatedAt:      "2026-12-03T10:06:00Z",
			StepCount:      143,
			TranscriptPath: "/tmp/ag.jsonl",
			FileMtimeNs:    200,
			FileSize:       700,
		},
		Events: []model.Event{
			{SessionID: "ag-out-of-order", StepIndex: 142, CreatedAt: "2026-12-03T10:06:00Z", Source: "tool", EventType: "GENERIC", TextClean: "late background step 142"},
		},
		NewOffset: 700,
	}}, map[string]bool{"ag-out-of-order": true})
	if err != nil {
		t.Fatalf("incremental upsert: %v", err)
	}

	read, err := s.ReadSession(ReadOptions{SessionID: "ag-out-of-order", FromStep: 140, ToStep: 150})
	if err != nil {
		t.Fatalf("ReadSession: %v", err)
	}
	if len(read.Events) != 4 {
		t.Fatalf("events = %d, want 4 (142..145 preserved): %+v", len(read.Events), read.Events)
	}
	if read.Session.Title != "Original task title" || read.Session.Preview != "Original first prompt" || read.Session.Workspace != "/home/user/echat" {
		t.Errorf("incremental upsert clobbered metadata: %+v", read.Session)
	}

	// Explicit authoritative rename on incremental pass updates Title while preserving Preview/Workspace.
	err = s.UpsertParsedSessions([]*model.ParseResult{{
		Session: model.Session{
			SessionID:      "ag-out-of-order",
			Agent:          "antigravity",
			Title:          "Explicitly Renamed",
			TitleRank:      3,
			UpdatedAt:      "2026-12-03T10:07:00Z",
			StepCount:      146,
			TranscriptPath: "/tmp/ag.jsonl",
			FileMtimeNs:    250,
			FileSize:       750,
		},
		NewOffset: 750,
	}}, map[string]bool{"ag-out-of-order": true})
	if err != nil {
		t.Fatalf("incremental rename upsert: %v", err)
	}
	readRenamed, err := s.ReadSession(ReadOptions{SessionID: "ag-out-of-order", FromStep: 140, ToStep: 150})
	if err != nil || readRenamed.Session.Title != "Explicitly Renamed" || readRenamed.Session.Preview != "Original first prompt" {
		t.Fatalf("incremental rename failed: %+v err=%v", readRenamed, err)
	}

	// Full re-parse clears stale HasCompaction and overwrites metadata cleanly.
	err = s.UpsertParsedSessions([]*model.ParseResult{{
		Session: model.Session{
			SessionID:      "ag-out-of-order",
			Agent:          "antigravity",
			Workspace:      "/home/user/new-ws",
			Title:          "Rewritten file",
			Preview:        "New preview",
			StartedAt:      "2026-12-04T01:00:00Z",
			UpdatedAt:      "2026-12-04T01:00:00Z",
			StepCount:      1,
			HasCompaction:  false,
			TranscriptPath: "/tmp/ag.jsonl",
			FileMtimeNs:    300,
			FileSize:       100,
		},
		Events: []model.Event{
			{SessionID: "ag-out-of-order", StepIndex: 0, CreatedAt: "2026-12-04T01:00:00Z", Source: "user", EventType: "USER_INPUT", TextClean: "fresh content"},
		},
		NewOffset: 100,
	}}, map[string]bool{"ag-out-of-order": false})
	if err != nil {
		t.Fatalf("full re-parse upsert: %v", err)
	}
	read2, err := s.ReadSession(ReadOptions{SessionID: "ag-out-of-order", FromStep: 0, ToStep: 10})
	if err != nil {
		t.Fatalf("ReadSession2: %v", err)
	}
	if read2.Session.HasCompaction || read2.Session.Title != "Rewritten file" || len(read2.Events) != 1 {
		t.Errorf("full re-parse retained stale state: %+v events=%d", read2.Session, len(read2.Events))
	}
}

func TestRegressionsSearchSnippetsQuotingArtifactsAndDateUntil(t *testing.T) {
	s := openRegTestStore(t)

	err := s.UpsertParsedSessions([]*model.ParseResult{
		{
			Session: model.Session{
				SessionID: "pi-sub", Agent: "pi", Profile: "subagent",
				Workspace: "/home/user/echat", Title: "Subagent",
				UpdatedAt: "2026-12-03T15:00:00Z", StepCount: 1, TranscriptPath: "/tmp/pi-sub.jsonl",
			},
			Events: []model.Event{
				{SessionID: "pi-sub", StepIndex: 0, CreatedAt: "2026-12-03T15:00:00Z", Source: "tool", EventType: "tool_result", ToolNames: "special_grep_tool", ErrorText: "error: file not found in T-9001"},
			},
			NewOffset: 10,
		},
		{
			Session: model.Session{
				SessionID: "main-1", Agent: "antigravity",
				Workspace: "/home/user/echat", Title: "Main",
				UpdatedAt: "2026-12-03T16:00:00Z", StepCount: 3, TranscriptPath: "/tmp/main-1.jsonl",
			},
			Events: []model.Event{
				{SessionID: "main-1", StepIndex: 0, CreatedAt: "2026-12-03T16:00:00Z", Source: "user", EventType: "USER_INPUT", TextClean: "deployment checklist"},
				{SessionID: "main-1", StepIndex: 1, CreatedAt: "2026-12-03T16:01:00Z", Source: "assistant", EventType: "PLANNER_RESPONSE", TextClean: "deployment checklist step two"},
			},
			Artifacts: []model.Artifact{
				{SessionID: "main-1", ArtifactPath: "/brain/plan.md", Name: "deployment-plan.md", UpdatedAt: "2026-12-03T16:02:00Z", Content: "Full deployment checklist plan artifact."},
			},
			NewOffset: 20,
		},
	}, map[string]bool{})
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}

	// 1. include_children=false excludes profile='subagent' even with empty parent_session_id.
	listed, err := s.ListSessions(ListOptions{IncludeChildren: false, Since: "2026-12-03", Until: "2026-12-03"})
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(listed) != 1 || listed[0].SessionID != "main-1" {
		t.Fatalf("ListSessions(include_children=false, same-day until) = %+v, want only main-1", listed)
	}

	// 2. Match in tool_names/error_text with empty text_clean still produces non-empty snippet.
	toolHits, err := s.Search(SearchOptions{Query: "special_grep_tool", Limit: 5})
	if err != nil || len(toolHits) != 1 || toolHits[0].Snippet == "" {
		t.Fatalf("tool_names search hits = %+v, err=%v (want non-empty snippet)", toolHits, err)
	}

	// 3. Fallback quoting treats "not" and "or" literally (no inversion or syntax error).
	notHits, err := s.Search(SearchOptions{Query: "error: file not found", Limit: 5})
	if err != nil || len(notHits) != 1 {
		t.Fatalf("literal 'not found' search failed: hits=%+v err=%v", notHits, err)
	}
	if _, err := s.Search(SearchOptions{Query: "T-9001 working or not", Limit: 5}); err != nil {
		t.Fatalf("literal 'or not' query errored: %v", err)
	}

	// 4. Artifacts are not starved even when higher-TF events match limit, and respect Since/Until/EventTypes.
	_ = s.UpsertParsedSessions([]*model.ParseResult{{
		Session: model.Session{
			SessionID: "main-tf", Agent: "antigravity",
			Workspace: "/home/user/echat", Title: "High TF",
			UpdatedAt: "2026-12-03T16:05:00Z", StepCount: 2, TranscriptPath: "/tmp/main-tf.jsonl",
		},
		Events: []model.Event{
			{SessionID: "main-tf", StepIndex: 0, CreatedAt: "2026-12-03T16:05:00Z", Source: "user", EventType: "USER_INPUT", TextClean: "deploy deploy deploy"},
			{SessionID: "main-tf", StepIndex: 1, CreatedAt: "2026-12-03T16:06:00Z", Source: "assistant", EventType: "PLANNER_RESPONSE", TextClean: "deploy deploy deploy"},
		},
		Artifacts: []model.Artifact{
			{SessionID: "main-tf", ArtifactPath: "/brain/deploy-note.md", Name: "note.md", UpdatedAt: "2026-12-03T16:07:00Z", Content: "Single deploy mention in note."},
		},
		NewOffset: 30,
	}}, map[string]bool{})
	artHits, err := s.Search(SearchOptions{Query: "deploy", IncludeArtifacts: true, Limit: 2})
	if err != nil {
		t.Fatalf("search artifacts: %v", err)
	}
	foundArt := false
	for _, h := range artHits {
		if h.Kind == "artifact" {
			foundArt = true
		}
	}
	if !foundArt {
		t.Fatalf("artifact was starved when high-TF events matched limit: %+v", artHits)
	}

	// 5. StepIndex=0 is serialized in JSON for events and omitted for artifacts.
	stepZeroHits, err := s.Search(SearchOptions{Query: "special_grep_tool", Limit: 2})
	if err != nil || len(stepZeroHits) != 1 {
		t.Fatalf("step 0 search: %+v err=%v", stepZeroHits, err)
	}
	rawJSON, _ := json.Marshal(stepZeroHits[0])
	if !strings.Contains(string(rawJSON), `"step_index":0`) {
		t.Fatalf("step 0 omitted from SearchHit JSON: %s", string(rawJSON))
	}
	for _, h := range artHits {
		if h.Kind == "artifact" {
			artJSON, _ := json.Marshal(h)
			if strings.Contains(string(artJSON), `"step_index"`) {
				t.Fatalf("artifact hit should omit step_index: %s", string(artJSON))
			}
		}
	}
	futureHits, err := s.Search(SearchOptions{Query: "deployment checklist", IncludeArtifacts: true, Since: "2099-01-01", Limit: 10})
	if err != nil || len(futureHits) != 0 {
		t.Fatalf("artifacts ignored Since filter: hits=%+v err=%v", futureHits, err)
	}
	errOnlyHits, err := s.Search(SearchOptions{Query: "deployment checklist", IncludeArtifacts: true, EventTypes: []string{"error"}, Limit: 10})
	if err != nil || len(errOnlyHits) != 0 {
		t.Fatalf("artifacts ignored EventTypes filter: hits=%+v err=%v", errOnlyHits, err)
	}
}

func TestRegressionsQuerySQLValidatorAndLimitAndReadOnlyOpen(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "ro.db")
	s, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	_ = s.UpsertParsedSessions([]*model.ParseResult{{
		Session: model.Session{SessionID: "s1", Agent: "claude", Workspace: "/home/user/proj", UpdatedAt: "2026-12-03T10:00:00Z", StepCount: 1, TranscriptPath: "/tmp/s1.jsonl"},
		Events:  []model.Event{{SessionID: "s1", StepIndex: 0, CreatedAt: "2026-12-03T10:00:00Z", Source: "user", EventType: "user", TextClean: "please delete stale cache"}},
	}}, map[string]bool{})
	ctx := context.Background()

	// Valid scalar replace(), string literal '%delete%', and keyword aliases like AS release/update must be allowed.
	res, err := s.QuerySQL(ctx, `SELECT replace(workspace, '/home/user', '~') FROM sessions WHERE session_id = 's1'`, 10)
	if err != nil || res.RowCount != 1 || res.Rows[0][0] != "~/proj" {
		t.Fatalf("SELECT replace() failed: res=%+v err=%v", res, err)
	}
	res2, err := s.QuerySQL(ctx, `SELECT count(*) FROM events WHERE text_clean LIKE '%delete%'`, 10)
	if err != nil || res2.RowCount != 1 {
		t.Fatalf("SELECT LIKE '%%delete%%' failed: res=%+v err=%v", res2, err)
	}
	res3, err := s.QuerySQL(ctx, `SELECT 1 AS release, 2 AS update_count`, 10)
	if err != nil || res3.RowCount != 1 {
		t.Fatalf("SELECT with keyword alias failed: res=%+v err=%v", res3, err)
	}

	// Multi-statement and EXPLAIN / WITH mutations must be rejected.
	if _, err := s.QuerySQL(ctx, `SELECT 1; SELECT 2`, 10); err == nil {
		t.Fatal("expected multi-statement SQL to be rejected")
	}
	if _, err := s.QuerySQL(ctx, `EXPLAIN DELETE FROM sessions`, 10); err == nil {
		t.Fatal("expected EXPLAIN DELETE to be rejected")
	}
	if _, err := s.QuerySQL(ctx, `EXPLAIN WITH x AS (SELECT 1) DELETE FROM sessions`, 10); err == nil {
		t.Fatal("expected EXPLAIN WITH ... DELETE to be rejected")
	}
	if _, err := s.QuerySQL(ctx, `WITH x AS (SELECT 1) DELETE FROM sessions`, 10); err == nil {
		t.Fatal("expected WITH ... DELETE to be rejected")
	}
	// Missing DB path in ReadOnly mode fails cleanly without immutable fallback.
	if _, err := OpenWithOptions(filepath.Join(t.TempDir(), "does-not-exist.db"), OpenOptions{ReadOnly: true}); err == nil {
		t.Fatal("expected ReadOnly open on missing DB to fail")
	}

	// Huge zeroblob allocation must be blocked by SQLITE_LIMIT_LENGTH.
	if _, err := s.QuerySQL(ctx, `SELECT zeroblob(500000000)`, 10); err == nil || !strings.Contains(strings.ToLower(err.Error()), "too big") {
		t.Fatalf("expected SQLITE_LIMIT_LENGTH error on zeroblob(500M), got: %v", err)
	}
	s.Close()

	// OpenWithOptions ReadOnly=true rejects empty / wrong-schema DBs.
	emptyDB := filepath.Join(t.TempDir(), "empty.db")
	_ = os.WriteFile(emptyDB, nil, 0o600)
	if _, err := OpenWithOptions(emptyDB, OpenOptions{ReadOnly: true}); err == nil {
		t.Fatal("expected ReadOnly open on empty 0-byte DB to fail schema check")
	}

	// OpenWithOptions ReadOnly=true works cleanly on valid existing DB.
	ro, err := OpenWithOptions(dbPath, OpenOptions{ReadOnly: true})
	if err != nil {
		t.Fatalf("OpenWithOptions ReadOnly: %v", err)
	}
	defer ro.Close()
	if !ro.IsReadOnly() {
		t.Fatal("expected IsReadOnly() == true")
	}
	listed, err := ro.ListSessions(ListOptions{})
	if err != nil || len(listed) != 1 {
		t.Fatalf("RO ListSessions failed: listed=%+v err=%v", listed, err)
	}
}

func TestRegressionsV4MigrationBackfillsTitleRank(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "mig.db")
	s, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	// Simulate a migrated v4 row whose existing non-empty title has title_rank = 0.
	_, err = s.db.Exec(`INSERT INTO sessions (session_id, agent, title, title_rank, transcript_path) VALUES ('cl-v4', 'claude', 'Existing Custom Title', 0, '/tmp/cl-v4.jsonl')`)
	if err != nil {
		t.Fatalf("seed v4 row: %v", err)
	}
	if _, err := s.db.Exec(`PRAGMA user_version = 4`); err != nil {
		t.Fatalf("set user_version=4: %v", err)
	}
	s.Close()

	// Re-open triggers v4 -> v5 backfill of title_rank = 3 on existing non-empty titles.
	s2, err := Open(dbPath)
	if err != nil {
		t.Fatalf("re-open v5: %v", err)
	}
	defer s2.Close()

	// Subsequent incremental ai-title (rank 2) must NOT overwrite the migrated title.
	err = s2.UpsertParsedSessions([]*model.ParseResult{{
		Session: model.Session{
			SessionID:      "cl-v4",
			Agent:          "claude",
			Title:          "Later AI Title",
			TitleRank:      2,
			TranscriptPath: "/tmp/cl-v4.jsonl",
			FileMtimeNs:    200,
			FileSize:       300,
		},
		NewOffset: 300,
	}}, map[string]bool{"cl-v4": true})
	if err != nil {
		t.Fatalf("incremental ai-title: %v", err)
	}
	read, err := s2.ReadSession(ReadOptions{SessionID: "cl-v4", FromStep: 0, ToStep: 5})
	if err != nil || read.Session.Title != "Existing Custom Title" {
		t.Fatalf("migrated title was overwritten by ai-title: %+v err=%v", read, err)
	}
}
