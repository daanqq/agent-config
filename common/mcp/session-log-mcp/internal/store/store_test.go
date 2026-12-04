package store

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/daanqq/agent-config/common/mcp/session-log-mcp/internal/model"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "index.db")
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open(%q): %v", path, err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func countRows(t *testing.T, s *Store, query string, args ...any) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("count query %q: %v", query, err)
	}
	return n
}

func mustUpsert(t *testing.T, s *Store, incremental map[string]bool, results ...*model.ParseResult) {
	t.Helper()
	if err := s.UpsertParsedSessions(results, incremental); err != nil {
		t.Fatalf("UpsertParsedSessions: %v", err)
	}
}

func mkSession(id, agent, workspace, title, updated string, stepCount int) model.Session {
	return model.Session{
		SessionID:      id,
		Agent:          agent,
		Profile:        "default",
		Workspace:      workspace,
		Title:          title,
		Preview:        "preview of " + title,
		StartedAt:      updated,
		UpdatedAt:      updated,
		StepCount:      stepCount,
		TranscriptPath: "/transcripts/" + id + ".jsonl",
		FileMtimeNs:    1000,
		FileSize:       2000,
	}
}

func TestOpenCreatesSchema(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "dir", "index.db")

	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if got := s.DBPath(); got != path {
		t.Fatalf("DBPath() = %q, want %q", got, path)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat db file: %v", err)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		t.Errorf("db file permissions = %o, want no group/other bits", perm)
	}

	for _, name := range []string{"sessions", "events", "events_fts", "artifacts", "artifacts_fts"} {
		if got := countRows(t, s, `SELECT COUNT(*) FROM sqlite_master WHERE name = ?`, name); got != 1 {
			t.Errorf("schema object %q count = %d, want 1", name, got)
		}
	}
	var ver int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&ver); err != nil {
		t.Fatalf("read user_version: %v", err)
	}
	if ver != schemaVersion {
		t.Errorf("user_version = %d, want %d", ver, schemaVersion)
	}

	stats, err := s.Stats()
	if err != nil {
		t.Fatalf("Stats on empty index: %v", err)
	}
	if stats.DBPath != path || stats.TotalSessions != 0 || stats.TotalEvents != 0 || stats.TotalArtifacts != 0 {
		t.Errorf("unexpected empty-index stats: %+v", stats)
	}
	if len(stats.SessionsByAgent) != 0 {
		t.Errorf("SessionsByAgent = %v, want empty", stats.SessionsByAgent)
	}

	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Reopening an up-to-date index must not wipe data (schemaVersion fast path).
	s2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s2.Close()
	mustUpsert(t, s2, nil, &model.ParseResult{
		Session:   mkSession("reopen-1", "claude", "/home/user/proj", "survives reopen", "2024-01-01T00:00:00Z", 1),
		Events:    []model.Event{{SessionID: "reopen-1", StepIndex: 0, Source: "user", EventType: "message", TextClean: "hello"}},
		NewOffset: 10,
	})
	if got := countRows(t, s2, `SELECT COUNT(*) FROM sessions`); got != 1 {
		t.Errorf("sessions after reopen = %d, want 1", got)
	}
}

func TestForeignKeyCascade(t *testing.T) {
	s := newTestStore(t)
	res := &model.ParseResult{
		Session: mkSession("cascade-1", "claude", "/home/user/proj", "cascade", "2024-01-01T00:00:00Z", 2),
		Events: []model.Event{
			{SessionID: "cascade-1", StepIndex: 0, Source: "user", EventType: "message", TextClean: "one"},
			{SessionID: "cascade-1", StepIndex: 1, Source: "assistant", EventType: "message", TextClean: "two"},
		},
		Artifacts: []model.Artifact{{SessionID: "cascade-1", ArtifactPath: "/brain/notes.md", Name: "notes", Content: "content"}},
		NewOffset: 42,
	}
	mustUpsert(t, s, nil, res)

	if _, err := s.db.Exec(`INSERT INTO events (session_id, step_index) VALUES ('ghost', 0)`); err == nil {
		t.Fatal("inserting an event for a missing session should violate the foreign key")
	}

	if _, err := s.db.Exec(`DELETE FROM sessions WHERE session_id = 'cascade-1'`); err != nil {
		t.Fatalf("delete session: %v", err)
	}
	if got := countRows(t, s, `SELECT COUNT(*) FROM events`); got != 0 {
		t.Errorf("events after cascade delete = %d, want 0", got)
	}
	if got := countRows(t, s, `SELECT COUNT(*) FROM artifacts`); got != 0 {
		t.Errorf("artifacts after cascade delete = %d, want 0", got)
	}
}

func TestUpsertFullMode(t *testing.T) {
	s := newTestStore(t)
	sess := mkSession("full-1", "claude", "/home/user/proj-a", "Fix the parser", "2024-01-02T00:00:00Z", 2)
	res := &model.ParseResult{
		Session: sess,
		Events: []model.Event{
			{SessionID: "full-1", StepIndex: 0, CreatedAt: "2024-01-01T00:00:00Z", Source: "user", EventType: "message", TextClean: "please fix T-5420 in the parser", ByteOffset: 0, ByteLen: 40},
			{SessionID: "full-1", StepIndex: 1, CreatedAt: "2024-01-01T00:01:00Z", Source: "assistant", EventType: "tool", ToolNames: "Edit", TextClean: "patched parser.go", FilesTouched: "internal/parser/parser.go", ByteOffset: 40, ByteLen: 40},
		},
		Artifacts: []model.Artifact{
			{SessionID: "full-1", ArtifactPath: "/brain/plan.md", Name: "plan", UpdatedAt: "2024-01-02T00:00:00Z", FileMtimeNs: 555, FileSize: 12, Content: "gadget migration plan"},
		},
		NewOffset: 80,
	}
	mustUpsert(t, s, nil, res)

	stats, err := s.Stats()
	if err != nil {
		t.Fatalf("Stats: %v", err)
	}
	if stats.TotalSessions != 1 || stats.TotalEvents != 2 || stats.TotalArtifacts != 1 {
		t.Errorf("stats = %+v, want 1 session / 2 events / 1 artifact", stats)
	}
	if got := stats.SessionsByAgent["claude"]; got != 1 {
		t.Errorf("SessionsByAgent[claude] = %d, want 1", got)
	}

	if got := countRows(t, s, `SELECT COUNT(*) FROM events_fts`); got != 2 {
		t.Errorf("events_fts rows = %d, want 2", got)
	}
	if got := countRows(t, s, `SELECT COUNT(*) FROM artifacts_fts`); got != 1 {
		t.Errorf("artifacts_fts rows = %d, want 1", got)
	}

	sessions, err := s.ListSessions(ListOptions{})
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(sessions) != 1 {
		t.Fatalf("ListSessions returned %d sessions, want 1", len(sessions))
	}
	got := sessions[0]
	if got.SessionID != "full-1" || got.Agent != "claude" || got.Profile != "default" ||
		got.Workspace != "/home/user/proj-a" || got.Title != "Fix the parser" ||
		got.Preview != "preview of Fix the parser" || got.StepCount != 2 ||
		got.HasCompaction || got.TranscriptPath != "/transcripts/full-1.jsonl" {
		t.Errorf("session round trip mismatch: %+v", got)
	}

	files, err := s.IndexedFilesByPath()
	if err != nil {
		t.Fatalf("IndexedFilesByPath: %v", err)
	}
	state, ok := files["/transcripts/full-1.jsonl"]
	if !ok {
		t.Fatalf("IndexedFilesByPath missing transcript path, got %v", files)
	}
	if state.SessionID != "full-1" || state.ParsedOffset != 80 || state.StepCount != 2 ||
		state.FileMtimeNs != 1000 || state.FileSize != 2000 {
		t.Errorf("indexed state mismatch: %+v", state)
	}

	arts, err := s.IndexedArtifactsByPath()
	if err != nil {
		t.Fatalf("IndexedArtifactsByPath: %v", err)
	}
	if arts["/brain/plan.md"] != 555 {
		t.Errorf("artifact mtime map = %v, want /brain/plan.md -> 555", arts)
	}

	// Full re-parse replaces events and their FTS rows instead of appending.
	reparsed := &model.ParseResult{
		Session: mkSession("full-1", "claude", "/home/user/proj-a", "Fix the parser", "2024-01-03T00:00:00Z", 1),
		Events: []model.Event{
			{SessionID: "full-1", StepIndex: 0, Source: "user", EventType: "message", TextClean: "fresh text about quantums", ByteOffset: 0, ByteLen: 30},
		},
		NewOffset: 30,
	}
	mustUpsert(t, s, nil, reparsed)
	if got := countRows(t, s, `SELECT COUNT(*) FROM events`); got != 1 {
		t.Errorf("events after full re-parse = %d, want 1", got)
	}
	if got := countRows(t, s, `SELECT COUNT(*) FROM events_fts WHERE session_id = 'full-1'`); got != 1 {
		t.Errorf("events_fts after full re-parse = %d, want 1", got)
	}
	hits, err := s.Search(SearchOptions{Query: "patched"})
	if err != nil {
		t.Fatalf("Search after full re-parse: %v", err)
	}
	if len(hits) != 0 {
		t.Errorf("stale text still searchable after full re-parse: %+v", hits)
	}
	hits, err = s.Search(SearchOptions{Query: "quantums"})
	if err != nil {
		t.Fatalf("Search for new text: %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("hits for new text = %d, want 1", len(hits))
	}
}

func TestUpsertIncrementalMode(t *testing.T) {
	s := newTestStore(t)
	base := &model.ParseResult{
		Session: mkSession("inc-1", "claude", "/home/user/proj-a", "Incremental session", "2024-01-02T00:00:00Z", 2),
		Events: []model.Event{
			{SessionID: "inc-1", StepIndex: 0, Source: "user", EventType: "message", TextClean: "first step alpha", ByteOffset: 0, ByteLen: 20},
			{SessionID: "inc-1", StepIndex: 1, Source: "assistant", EventType: "message", TextClean: "second step beta", ByteOffset: 20, ByteLen: 20},
		},
		Artifacts: []model.Artifact{
			{SessionID: "inc-1", ArtifactPath: "/brain/notes.md", Name: "notes", Content: "old widget notes", FileMtimeNs: 100},
		},
		NewOffset: 40,
	}
	mustUpsert(t, s, nil, base)

	inc := &model.ParseResult{
		// Incremental results carry no workspace/title: the store must keep the previous values.
		Session: model.Session{
			SessionID:      "inc-1",
			Agent:          "claude",
			StepCount:      4,
			TranscriptPath: "/transcripts/inc-1.jsonl",
			FileSize:       4000,
		},
		Events: []model.Event{
			{SessionID: "inc-1", StepIndex: 2, Source: "user", EventType: "message", TextClean: "third step gamma", ByteOffset: 40, ByteLen: 20},
			{SessionID: "inc-1", StepIndex: 3, Source: "assistant", EventType: "tool", ToolNames: "Bash", TextClean: "fourth step delta", ByteOffset: 60, ByteLen: 20},
		},
		Artifacts: []model.Artifact{
			{SessionID: "inc-1", ArtifactPath: "/brain/notes.md", Name: "notes", Content: "fresh gadget summary", FileMtimeNs: 200},
		},
		NewOffset: 80,
	}
	incremental := map[string]bool{"inc-1": true}
	mustUpsert(t, s, incremental, inc)

	if got := countRows(t, s, `SELECT COUNT(*) FROM events`); got != 4 {
		t.Errorf("events after incremental = %d, want 4", got)
	}
	if got := countRows(t, s, `SELECT COUNT(*) FROM events_fts`); got != 4 {
		t.Errorf("events_fts after incremental = %d, want 4 (no duplicates)", got)
	}

	// Replaying the same incremental batch must stay idempotent.
	mustUpsert(t, s, incremental, inc)
	if got := countRows(t, s, `SELECT COUNT(*) FROM events`); got != 4 {
		t.Errorf("events after replayed incremental = %d, want 4", got)
	}
	if got := countRows(t, s, `SELECT COUNT(*) FROM events_fts`); got != 4 {
		t.Errorf("events_fts after replayed incremental = %d, want 4 (no duplicates)", got)
	}

	sessions, err := s.ListSessions(ListOptions{})
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(sessions) != 1 {
		t.Fatalf("sessions = %d, want 1", len(sessions))
	}
	merged := sessions[0]
	if merged.Workspace != "/home/user/proj-a" {
		t.Errorf("workspace after incremental = %q, want preserved %q", merged.Workspace, "/home/user/proj-a")
	}
	if merged.Title != "Incremental session" {
		t.Errorf("title after incremental = %q, want preserved %q", merged.Title, "Incremental session")
	}
	if merged.StepCount != 4 {
		t.Errorf("step_count = %d, want 4", merged.StepCount)
	}
	if merged.UpdatedAt != "2024-01-02T00:00:00.000Z" {
		t.Errorf("updated_at = %q, want preserved", merged.UpdatedAt)
	}

	var parsedOffset int64
	if err := s.db.QueryRow(`SELECT parsed_offset FROM sessions WHERE session_id = 'inc-1'`).Scan(&parsedOffset); err != nil {
		t.Fatalf("read parsed_offset: %v", err)
	}
	if parsedOffset != 80 {
		t.Errorf("parsed_offset = %d, want 80", parsedOffset)
	}

	// FTS search over incremental rows joins against the merged session workspace/title.
	incHits, err := s.Search(SearchOptions{Query: "gamma", Workspace: "/home/user/proj-a", Limit: 10})
	if err != nil {
		t.Fatalf("search incremental hit: %v", err)
	}
	if len(incHits) != 1 || incHits[0].Title != "Incremental session" || incHits[0].Workspace != "/home/user/proj-a" {
		t.Errorf("incremental search hit = %+v, want merged workspace/title", incHits)
	}

	// Artifacts are replaced per path, not appended.
	if got := countRows(t, s, `SELECT COUNT(*) FROM artifacts`); got != 1 {
		t.Errorf("artifacts = %d, want 1", got)
	}
	if got := countRows(t, s, `SELECT COUNT(*) FROM artifacts_fts`); got != 1 {
		t.Errorf("artifacts_fts = %d, want 1 (no duplicates)", got)
	}
	var content string
	if err := s.db.QueryRow(`SELECT content FROM artifacts WHERE artifact_path = '/brain/notes.md'`).Scan(&content); err != nil {
		t.Fatalf("read artifact content: %v", err)
	}
	if content != "fresh gadget summary" {
		t.Errorf("artifact content = %q, want replaced content", content)
	}
}

func TestListSessions(t *testing.T) {
	s := newTestStore(t)

	entries := []*model.ParseResult{
		{
			Session:   mkSession("s1", "claude", "/home/user/proj-a", "alpha", "2024-01-01T00:00:00Z", 1),
			Events:    []model.Event{{SessionID: "s1", StepIndex: 0, Source: "user", EventType: "message", TextClean: "alpha"}},
			NewOffset: 10,
		},
		{
			Session:   mkSession("s2", "t3", "/home/user/proj-b", "beta", "2024-02-01T00:00:00Z", 1),
			Events:    []model.Event{{SessionID: "s2", StepIndex: 0, Source: "user", EventType: "message", TextClean: "beta"}},
			NewOffset: 10,
		},
		{
			Session:   mkSession("s3", "claude", "/home/user/proj-a/sub", "child", "2024-03-01T00:00:00Z", 1),
			Events:    []model.Event{{SessionID: "s3", StepIndex: 0, Source: "user", EventType: "message", TextClean: "child"}},
			NewOffset: 10,
		},
		{
			Session:   mkSession("s4", "codex", "/home/user/other", "gamma", "2024-04-01T00:00:00Z", 1),
			Events:    []model.Event{{SessionID: "s4", StepIndex: 0, Source: "user", EventType: "message", TextClean: "gamma"}},
			NewOffset: 10,
		},
	}
	entries[1].Session.HasCompaction = true
	entries[3].Session.HasCompaction = true
	entries[2].Session.ParentSessionID = "s1"
	mustUpsert(t, s, nil, entries...)

	ids := func(sessions []model.Session) []string {
		out := make([]string, len(sessions))
		for i, sess := range sessions {
			out[i] = sess.SessionID
		}
		return out
	}
	check := func(name string, opts ListOptions, want ...string) {
		t.Helper()
		sessions, err := s.ListSessions(opts)
		if err != nil {
			t.Fatalf("%s: ListSessions: %v", name, err)
		}
		got := ids(sessions)
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%s: ids = %v, want %v", name, got, want)
		}
	}

	check("default excludes children newest first", ListOptions{}, "s4", "s2", "s1")
	check("include children", ListOptions{IncludeChildren: true}, "s4", "s3", "s2", "s1")
	check("workspace substring", ListOptions{Workspace: "proj-a"}, "s1")
	check("workspace substring with children", ListOptions{Workspace: "proj-a", IncludeChildren: true}, "s3", "s1")
	check("agent", ListOptions{Agent: "claude"}, "s1")
	check("agent with children", ListOptions{Agent: "claude", IncludeChildren: true}, "s3", "s1")
	check("since", ListOptions{Since: "2024-02-01T00:00:00Z"}, "s4", "s2")
	check("until", ListOptions{Until: "2024-02-01T00:00:00Z"}, "s2", "s1")
	check("since and until", ListOptions{Since: "2024-02-01T00:00:00Z", Until: "2024-03-01T00:00:00Z", IncludeChildren: true}, "s3", "s2")
	check("only compacted", ListOptions{OnlyCompacted: true}, "s4", "s2")
	check("limit", ListOptions{Limit: 2}, "s4", "s2")
	check("negative limit falls back to default", ListOptions{Limit: -3}, "s4", "s2", "s1")
	check("no matches", ListOptions{Workspace: "does-not-exist"})
}

func TestSearch(t *testing.T) {
	s := newTestStore(t)

	main := &model.ParseResult{
		Session: mkSession("s-fts", "claude", "/home/user/proj-a", "FTS session", "2024-01-02T00:00:00Z", 4),
		Events: []model.Event{
			{SessionID: "s-fts", StepIndex: 0, CreatedAt: "2024-01-01T00:00:00Z", Source: "user", EventType: "message", TextClean: "Please implement T-5420 for src/foo-bar.ts"},
			{SessionID: "s-fts", StepIndex: 1, CreatedAt: "2024-01-01T00:01:00Z", Source: "assistant", EventType: "message", TextClean: "Edited src/foo.go and rel/bar/baz.go"},
			{SessionID: "s-fts", StepIndex: 2, CreatedAt: "2024-01-01T00:02:00Z", Source: "assistant", EventType: "tool", ToolNames: "Bash", TextClean: "npm test failed for T-5420", ErrorText: "exit status 1"},
			{SessionID: "s-fts", StepIndex: 3, CreatedAt: "2024-01-01T00:03:00Z", Source: "tool", EventType: "message", TextClean: "gadget migration followup"},
		},
		Artifacts: []model.Artifact{
			{SessionID: "s-fts", ArtifactPath: "/brain/notes.md", Name: "notes", UpdatedAt: "2024-01-02T00:00:00Z", Content: "Compaction summary for gadget migration"},
		},
		NewOffset: 100,
	}
	other := &model.ParseResult{
		Session: mkSession("s-other", "codex", "/home/user/proj-b", "Other session", "2024-02-02T00:00:00Z", 1),
		Events: []model.Event{
			{SessionID: "s-other", StepIndex: 0, CreatedAt: "2024-02-01T00:00:00Z", Source: "user", EventType: "message", TextClean: "T-5420 unrelated hit"},
		},
		NewOffset: 10,
	}
	mustUpsert(t, s, nil, main, other)

	search := func(name string, opts SearchOptions) []model.SearchHit {
		t.Helper()
		hits, err := s.Search(opts)
		if err != nil {
			t.Fatalf("%s: Search: %v", name, err)
		}
		return hits
	}

	// Hyphenated query fails raw FTS5 parsing and must fall back to quoted literals.
	hits := search("hyphenated task id", SearchOptions{Query: "T-5420"})
	if len(hits) != 3 {
		t.Fatalf("T-5420 hits = %d, want 3: %+v", len(hits), hits)
	}
	for _, h := range hits {
		if h.Kind != "event" {
			t.Errorf("T-5420 hit kind = %q, want event", h.Kind)
		}
		if h.Snippet == "" {
			t.Errorf("hit %s#%v has empty snippet", h.SessionID, h.StepIndex)
		}
	}
	found := map[string]bool{}
	for _, h := range hits {
		found[h.SessionID] = true
		if h.SessionID == "s-fts" && h.StepIndex != nil && *h.StepIndex == 0 {
			if h.Agent != "claude" || h.Workspace != "/home/user/proj-a" || h.Title != "FTS session" {
				t.Errorf("unexpected metadata on hit: %+v", h)
			}
		}
	}
	if !found["s-fts"] || !found["s-other"] {
		t.Errorf("T-5420 hits missing sessions: %v", found)
	}

	// Slashes also break raw FTS5 syntax.
	hits = search("hyphenated path", SearchOptions{Query: "src/foo-bar.ts"})
	if len(hits) != 1 {
		t.Fatalf("src/foo-bar.ts hits = %d, want 1: %+v", len(hits), hits)
	}
	if hits[0].SessionID != "s-fts" || hits[0].StepIndex == nil || *hits[0].StepIndex != 0 {
		t.Errorf("wrong hit for path query: %+v", hits[0])
	}

	hits = search("session filter", SearchOptions{Query: "T-5420", SessionID: "s-other"})
	if len(hits) != 1 || hits[0].SessionID != "s-other" {
		t.Fatalf("session_id filter hits = %+v, want single s-other hit", hits)
	}

	hits = search("agent filter", SearchOptions{Query: "T-5420", Agent: "codex"})
	if len(hits) != 1 || hits[0].Agent != "codex" {
		t.Fatalf("agent filter hits = %+v, want single codex hit", hits)
	}

	hits = search("workspace filter", SearchOptions{Query: "T-5420", Workspace: "proj-b"})
	if len(hits) != 1 || hits[0].SessionID != "s-other" {
		t.Fatalf("workspace filter hits = %+v, want single s-other hit", hits)
	}

	// EventTypes matches either event_type or source.
	hits = search("event type filter", SearchOptions{Query: "T-5420", EventTypes: []string{"tool"}})
	if len(hits) != 1 || hits[0].StepIndex == nil || *hits[0].StepIndex != 2 {
		t.Fatalf("event_type=tool hits = %+v, want only step 2", hits)
	}
	hits = search("source filter", SearchOptions{Query: "gadget", EventTypes: []string{"tool"}})
	if len(hits) != 1 || hits[0].StepIndex == nil || *hits[0].StepIndex != 3 {
		t.Fatalf("source=tool hits = %+v, want only step 3", hits)
	}

	hits = search("missing token", SearchOptions{Query: "definitelymissingtoken"})
	if len(hits) != 0 {
		t.Fatalf("missing token hits = %d, want 0", len(hits))
	}

	// Artifacts are searched only when requested and after event hits.
	hits = search("artifacts excluded", SearchOptions{Query: "gadget"})
	for _, h := range hits {
		if h.Kind == "artifact" {
			t.Fatalf("artifact hit returned without IncludeArtifacts: %+v", h)
		}
	}
	hits = search("artifacts included", SearchOptions{Query: "compaction", IncludeArtifacts: true})
	if len(hits) != 1 {
		t.Fatalf("artifact hits = %d, want 1: %+v", len(hits), hits)
	}
	art := hits[0]
	if art.Kind != "artifact" || art.Artifact != "/brain/notes.md" || art.SessionID != "s-fts" || art.Snippet == "" {
		t.Errorf("unexpected artifact hit: %+v", art)
	}

	hits = search("limit", SearchOptions{Query: "T-5420", Limit: 1})
	if len(hits) != 1 {
		t.Fatalf("limit=1 hits = %d, want 1", len(hits))
	}

	if _, err := s.Search(SearchOptions{Query: "   "}); err == nil {
		t.Error("empty query should return an error")
	}
}

func writeTranscript(t *testing.T, lines []string) (path string, offsets []int64, lengths []int64) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "session.jsonl")
	var content strings.Builder
	for _, line := range lines {
		offsets = append(offsets, int64(content.Len()))
		content.WriteString(line)
		content.WriteString("\n")
		lengths = append(lengths, int64(len(line)+1))
	}
	if err := os.WriteFile(path, []byte(content.String()), 0o600); err != nil {
		t.Fatalf("write transcript: %v", err)
	}
	return path, offsets, lengths
}

func TestReadSession(t *testing.T) {
	s := newTestStore(t)
	lines := []string{
		`{"type":"user","text":"hello world"}`,
		`{"type":"assistant","text":"second line here"}`,
		`{"type":"assistant","text":"third line"}`,
	}
	path, offsets, lengths := writeTranscript(t, lines)

	res := &model.ParseResult{
		Session: mkSession("read-1", "claude", "/home/user/proj-a", "Read session", "2024-01-02T00:00:00Z", 3),
		Events: []model.Event{
			{SessionID: "read-1", StepIndex: 0, CreatedAt: "2024-01-01T00:00:00Z", Source: "user", EventType: "message", TextClean: "hello world", ByteOffset: offsets[0], ByteLen: lengths[0]},
			{SessionID: "read-1", StepIndex: 1, CreatedAt: "2024-01-01T00:01:00Z", Source: "assistant", EventType: "message", TextClean: "second line here", ByteOffset: offsets[1], ByteLen: lengths[1]},
			{SessionID: "read-1", StepIndex: 2, CreatedAt: "2024-01-01T00:02:00Z", Source: "assistant", EventType: "message", TextClean: "third line", ByteOffset: offsets[2], ByteLen: lengths[2]},
		},
		Artifacts: []model.Artifact{
			{SessionID: "read-1", ArtifactPath: "/brain/zeta.md", Name: "zeta", Content: "zeta"},
			{SessionID: "read-1", ArtifactPath: "/brain/alpha.md", Name: "alpha", Content: "alpha"},
		},
		NewOffset: int64(len(lines[0]) + len(lines[1]) + len(lines[2]) + 3),
	}
	res.Session.TranscriptPath = path
	if err := s.UpsertParsedSessions([]*model.ParseResult{res}, nil); err != nil {
		t.Fatalf("UpsertParsedSessions: %v", err)
	}

	// A zero ToStep with a non-zero FromStep opens the window to FromStep+19.
	full, err := s.ReadSession(ReadOptions{SessionID: "read-1", ToStep: 10})
	if err != nil {
		t.Fatalf("ReadSession: %v", err)
	}
	if full.Session.SessionID != "read-1" || full.Session.StepCount != 3 {
		t.Errorf("unexpected session metadata: %+v", full.Session)
	}
	if full.FromStep != 0 || full.ToStep != 10 {
		t.Errorf("window = %d..%d, want 0..10", full.FromStep, full.ToStep)
	}
	if len(full.Events) != 3 {
		t.Fatalf("events = %d, want 3", len(full.Events))
	}
	for i, ev := range full.Events {
		if ev.StepIndex != i {
			t.Errorf("event %d step_index = %d", i, ev.StepIndex)
		}
		if ev.Raw != "" || ev.RawTruncated {
			t.Errorf("raw data returned without Raw option: %+v", ev)
		}
	}
	if strings.Join(full.Artifacts, ",") != "/brain/alpha.md,/brain/zeta.md" {
		t.Errorf("artifacts = %v, want sorted by name", full.Artifacts)
	}

	// Default (zero) ToStep equals FromStep, so only one step is returned.
	zeroWindow, err := s.ReadSession(ReadOptions{SessionID: "read-1"})
	if err != nil {
		t.Fatalf("ReadSession zero window: %v", err)
	}
	if zeroWindow.ToStep != 0 || len(zeroWindow.Events) != 1 || zeroWindow.Events[0].StepIndex != 0 {
		t.Errorf("zero window = %d..%d with %d events, want 0..0 with step 0 only", zeroWindow.FromStep, zeroWindow.ToStep, len(zeroWindow.Events))
	}

	// Step window.
	window, err := s.ReadSession(ReadOptions{SessionID: "read-1", FromStep: 1, ToStep: 1})
	if err != nil {
		t.Fatalf("ReadSession window: %v", err)
	}
	if len(window.Events) != 1 || window.Events[0].StepIndex != 1 {
		t.Fatalf("window events = %+v, want single step 1", window.Events)
	}
	openEnded, err := s.ReadSession(ReadOptions{SessionID: "read-1", FromStep: 1, ToStep: 0})
	if err != nil {
		t.Fatalf("ReadSession open ended: %v", err)
	}
	if openEnded.ToStep != 20 || len(openEnded.Events) != 2 {
		t.Errorf("open ended window = %d..%d with %d events, want 1..20 with 2", openEnded.FromStep, openEnded.ToStep, len(openEnded.Events))
	}

	// Raw mode reads verbatim lines from the transcript by byte offset and length.
	raw, err := s.ReadSession(ReadOptions{SessionID: "read-1", ToStep: 10, Raw: true})
	if err != nil {
		t.Fatalf("ReadSession raw: %v", err)
	}
	if len(raw.Events) != 3 {
		t.Fatalf("raw events = %d, want 3", len(raw.Events))
	}
	for i, ev := range raw.Events {
		if ev.Raw != lines[i] {
			t.Errorf("raw line %d = %q, want %q", i, ev.Raw, lines[i])
		}
		if ev.RawTruncated {
			t.Errorf("raw line %d unexpectedly truncated", i)
		}
	}

	// MaxRawBytes truncates the verbatim line.
	truncated, err := s.ReadSession(ReadOptions{SessionID: "read-1", FromStep: 1, ToStep: 1, Raw: true, MaxRawBytes: 9})
	if err != nil {
		t.Fatalf("ReadSession raw truncated: %v", err)
	}
	if len(truncated.Events) != 1 {
		t.Fatalf("truncated events = %d, want 1", len(truncated.Events))
	}
	gotTrunc := truncated.Events[0]
	wantPrefix := strings.TrimSpace(lines[1][:9])
	if !gotTrunc.RawTruncated {
		t.Error("RawTruncated = false, want true")
	}
	if gotTrunc.Raw != wantPrefix {
		t.Errorf("truncated raw = %q, want prefix %q", gotTrunc.Raw, wantPrefix)
	}

	// Missing transcript file leaves Raw empty instead of failing the read.
	if _, err := s.db.Exec(`UPDATE sessions SET transcript_path = '/nonexistent/session.jsonl' WHERE session_id = 'read-1'`); err != nil {
		t.Fatalf("update transcript_path: %v", err)
	}
	missing, err := s.ReadSession(ReadOptions{SessionID: "read-1", ToStep: 10, Raw: true})
	if err != nil {
		t.Fatalf("ReadSession with missing transcript: %v", err)
	}
	if len(missing.Events) != 3 || missing.Events[0].Raw != "" {
		t.Errorf("missing transcript should yield empty raw, got %+v", missing.Events[0])
	}

	if _, err := s.ReadSession(ReadOptions{SessionID: "nope"}); err == nil {
		t.Error("ReadSession for unknown session should fail")
	}
	if _, err := s.ReadSession(ReadOptions{}); err == nil {
		t.Error("ReadSession without session_id should fail")
	}
}

func TestQuerySQL(t *testing.T) {
	s := newTestStore(t)
	entries := []*model.ParseResult{
		{
			Session:   mkSession("q1", "claude", "/home/user/proj-a", "one", "2024-01-01T00:00:00Z", 1),
			Events:    []model.Event{{SessionID: "q1", StepIndex: 0, Source: "user", EventType: "message", TextClean: "short"}},
			NewOffset: 1,
		},
		{
			Session:   mkSession("q2", "t3", "/home/user/proj-b", "two", "2024-02-01T00:00:00Z", 1),
			Events:    []model.Event{{SessionID: "q2", StepIndex: 0, Source: "user", EventType: "message", TextClean: strings.Repeat("long ", 1500)}},
			NewOffset: 1,
		},
		{
			Session:   mkSession("q3", "codex", "/home/user/other", "three", "2024-03-01T00:00:00Z", 1),
			Events:    []model.Event{{SessionID: "q3", StepIndex: 0, Source: "user", EventType: "message", TextClean: "three"}},
			NewOffset: 1,
		},
	}
	mustUpsert(t, s, nil, entries...)

	ctx := context.Background()
	run := func(name, query string, maxRows int) *model.QueryResult {
		t.Helper()
		res, err := s.QuerySQL(ctx, query, maxRows)
		if err != nil {
			t.Fatalf("%s: QuerySQL: %v", name, err)
		}
		return res
	}

	res := run("count", `SELECT COUNT(*) FROM sessions`, 10)
	if len(res.Columns) != 1 || res.Columns[0] != "COUNT(*)" {
		t.Errorf("columns = %v, want [COUNT(*)]", res.Columns)
	}
	if res.RowCount != 1 || len(res.Rows) != 1 || res.Truncated {
		t.Fatalf("count result = %+v, want single untruncated row", res)
	}
	if v, ok := res.Rows[0][0].(int64); !ok || v != 3 {
		t.Errorf("count value = %#v, want int64(3)", res.Rows[0][0])
	}

	res = run("cte", `WITH recent AS (SELECT session_id, updated_at FROM sessions WHERE updated_at >= '2024-02-01T00:00:00.000Z') SELECT session_id FROM recent ORDER BY session_id`, 10)
	if res.RowCount != 2 {
		t.Fatalf("CTE row count = %d, want 2", res.RowCount)
	}

	res = run("truncation", `SELECT session_id FROM sessions ORDER BY session_id`, 2)
	if res.RowCount != 2 || len(res.Rows) != 2 {
		t.Fatalf("truncated rows = %d, want 2", res.RowCount)
	}
	if !res.Truncated {
		t.Error("Truncated = false, want true when more rows are available")
	}

	res = run("exact fit", `SELECT session_id FROM sessions ORDER BY session_id`, 3)
	if res.RowCount != 3 || res.Truncated {
		t.Errorf("exact fit = %d rows truncated=%v, want 3 rows untruncated", res.RowCount, res.Truncated)
	}

	res = run("long values", `SELECT text_clean FROM events WHERE session_id = 'q2'`, 1)
	if res.RowCount != 1 {
		t.Fatalf("long value rows = %d, want 1", res.RowCount)
	}
	longVal, ok := res.Rows[0][0].(string)
	if !ok {
		t.Fatalf("long value type = %T, want string", res.Rows[0][0])
	}
	if len(longVal) > 4096 {
		t.Errorf("long value length = %d, want <= 4096", len(longVal))
	}
	if !strings.Contains(longVal, "[truncated") {
		t.Errorf("long value should carry a truncation marker: %q", longVal)
	}

	for _, forbidden := range []string{
		`DELETE FROM sessions`,
		`drop table events`,
		`UPDATE sessions SET title = 'x'`,
		`INSERT INTO sessions (session_id, agent) VALUES ('x', 'y')`,
		`PRAGMA user_version`,
		`ATTACH DATABASE '/tmp/evil.db' AS evil`,
		`ALTER TABLE sessions ADD COLUMN extra TEXT`,
		`CREATE TABLE extra (id INTEGER)`,
		`REPLACE INTO sessions (session_id, agent) VALUES ('x', 'y')`,
		`VACUUM`,
		`SELECT 1; DELETE FROM sessions`,
	} {
		if _, err := s.QuerySQL(ctx, forbidden, 10); err == nil {
			t.Errorf("QuerySQL accepted unsafe statement %q", forbidden)
		}
	}

	if _, err := s.QuerySQL(ctx, "   ", 10); err == nil {
		t.Error("QuerySQL accepted an empty statement")
	}

	// Rejected statements must not mutate the index.
	if got := countRows(t, s, `SELECT COUNT(*) FROM sessions`); got != 3 {
		t.Errorf("sessions after rejected statements = %d, want 3", got)
	}
	if got := countRows(t, s, `SELECT COUNT(*) FROM events`); got != 3 {
		t.Errorf("events after rejected statements = %d, want 3", got)
	}
}
