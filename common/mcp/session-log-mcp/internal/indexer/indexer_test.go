package indexer

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/daanqq/agent-config/common/mcp/session-log-mcp/internal/mcp"
	"github.com/daanqq/agent-config/common/mcp/session-log-mcp/internal/store"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func appendFile(t *testing.T, path, content string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open append %s: %v", path, err)
	}
	defer f.Close()
	if _, err := f.WriteString(content); err != nil {
		t.Fatalf("append %s: %v", path, err)
	}
	// Ensure mtime visibly advances on filesystems with coarse timestamp resolution.
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(path, future, future)
}

func TestIndexerAllProvidersAndIncrementalSync(t *testing.T) {
	home := t.TempDir()
	dbPath := filepath.Join(t.TempDir(), "events.db")

	// 1. Antigravity transcript + artifact
	agTranscript := filepath.Join(home, ".t3", "userdata", "providers", "antigravity",
		"prof1", "antigravity-acp", "brain", "ag-conv-1", ".system_generated", "logs", "transcript_full.jsonl")
	writeFile(t, agTranscript, strings.Join([]string{
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","created_at":"2026-12-01T10:00:00Z","content":"<workspace_folders>\n- Your working directory: /home/user/echat\n</workspace_folders>\n<user_request>Investigate T-7777 redis timeout</user_request>"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","created_at":"2026-12-01T10:00:05Z","model":"gemini-4-neon","content":"Checking redis client config","tool_calls":[{"name":"read_file","args":{"Path":"/home/user/echat/redis.ts"}}]}`,
	}, "\n")+"\n")
	agArtifact := filepath.Join(home, ".t3", "userdata", "providers", "antigravity",
		"prof1", "antigravity-acp", "brain", "ag-conv-1", "report.md")
	writeFile(t, agArtifact, "# Redis Timeout Report\nRoot cause: keepalive interval mismatch.\n")

	// 2. Claude transcript
	claudeTranscript := filepath.Join(home, ".claude", "projects", "-home-user-echat", "cl-sess-1.jsonl")
	writeFile(t, claudeTranscript, strings.Join([]string{
		`{"type":"api-request-blob","sessionId":"cl-sess-1","timestamp":"2026-12-01T11:00:00Z","message":{"role":"user","content":"noise"}}`,
		`{"type":"user","cwd":"/home/user/echat","timestamp":"2026-12-01T11:00:01Z","message":{"role":"user","content":"Fix webpack sourcemaps in T-8888"}}`,
		`{"type":"assistant","cwd":"/home/user/echat","timestamp":"2026-12-01T11:00:05Z","message":{"model":"claude-opus-5-5","role":"assistant","content":[{"type":"text","text":"Updated devtool to hidden-source-map"}]}}`,
	}, "\n")+"\n")

	// 3. Pi transcript
	piTranscript := filepath.Join(home, ".pi", "agent", "sessions", "--home-user-personal-imdither--", "2026-12-01T12-00-00-000Z_pi-sess-1.jsonl")
	writeFile(t, piTranscript, strings.Join([]string{
		`{"type":"session","version":3,"id":"pi-sess-1","timestamp":"2026-12-01T12:00:00Z","cwd":"/home/user/personal/imdither"}`,
		`{"type":"session_info","id":"si1","timestamp":"2026-12-01T12:00:01Z","name":"Bayer dithering shader"}`,
		`{"type":"message","id":"m1","timestamp":"2026-12-01T12:00:02Z","message":{"role":"user","content":"Optimize ordered Bayer matrix shader"}}`,
	}, "\n")+"\n")

	// 4. Codex transcript + session_index.jsonl
	writeFile(t, filepath.Join(home, ".codex", "session_index.jsonl"),
		`{"id":"01a232b1-71f5-7621-8d51-103ff19b80dd","thread_name":"Migration audit","updated_at":"2026-12-01T13:00:00Z"}`+"\n")
	codexTranscript := filepath.Join(home, ".codex", "sessions", "2026", "12", "01",
		"rollout-2026-12-01T13-00-00-01a232b1-71f5-7621-8d51-103ff19b80dd.jsonl")
	writeFile(t, codexTranscript, strings.Join([]string{
		`{"timestamp":"2026-12-01T13:00:00Z","ordinal":0,"type":"session_meta","payload":{"id":"01a232b1-71f5-7621-8d51-103ff19b80dd","cwd":"/home/user/agent-config"}}`,
		`{"timestamp":"2026-12-01T13:00:02Z","ordinal":1,"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Audit postgres migration prc_v2 column"}]}}`,
	}, "\n")+"\n")

	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	ix := New(st, Config{HomeDir: home, Workers: 4, MinSyncInterval: time.Millisecond})
	ctx := context.Background()

	// Cold sync
	sync1, err := ix.Sync(ctx)
	if err != nil {
		t.Fatalf("sync1: %v", err)
	}
	if sync1.Discovered != 4 || sync1.IndexedFull != 4 || sync1.Errors != 0 {
		t.Fatalf("unexpected sync1 stats: %+v", sync1)
	}

	dbStats, err := st.Stats()
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	if dbStats.TotalSessions != 4 || dbStats.TotalArtifacts != 1 {
		t.Fatalf("unexpected dbStats: %+v", dbStats)
	}
	for _, ag := range []string{"antigravity", "claude", "pi", "codex"} {
		if dbStats.SessionsByAgent[ag] != 1 {
			t.Fatalf("expected 1 session for %s, got %+v", ag, dbStats.SessionsByAgent)
		}
	}

	// Second sync without changes skips all 4
	sync2, err := ix.Sync(ctx)
	if err != nil {
		t.Fatalf("sync2: %v", err)
	}
	if sync2.SkippedUnchanged != 4 || sync2.IndexedFull != 0 || sync2.IndexedInc != 0 {
		t.Fatalf("expected all skipped on sync2, got %+v", sync2)
	}

	// Append compaction event to Antigravity session -> incremental sync
	appendFile(t, agTranscript,
		`{"step_index":2,"source":"SYSTEM","type":"CHECKPOINT","created_at":"2026-12-01T10:05:00Z","content":"Compacted summary: keepalive fixed"}`+"\n")
	sync3, err := ix.Sync(ctx)
	if err != nil {
		t.Fatalf("sync3: %v", err)
	}
	if sync3.IndexedInc != 1 || sync3.SkippedUnchanged != 3 {
		t.Fatalf("expected 1 incremental + 3 skipped, got %+v", sync3)
	}

	// Search across all providers + artifacts
	hits, err := ix.Search(store.SearchOptions{Query: "keepalive", IncludeArtifacts: true, Limit: 10})
	if err != nil || len(hits) < 2 {
		t.Fatalf("expected >=2 hits for keepalive (checkpoint + artifact), got err=%v len=%d", err, len(hits))
	}

	// End-to-end MCP stdio call through Indexer backend
	reqLines := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"sessions_search","arguments":{"query":"prc_v2"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"sessions_read","arguments":{"session_id":"ag-conv-1","from_step":0,"to_step":2,"raw":true}}}`,
	}, "\n") + "\n"

	var outBuf, errBuf bytes.Buffer
	srv := mcp.NewServer(ix, strings.NewReader(reqLines), &outBuf, &errBuf)
	if err := srv.Serve(ctx); err != nil {
		t.Fatalf("mcp serve: %v (stderr=%s)", err, errBuf.String())
	}

	respLines := strings.Split(strings.TrimSpace(outBuf.String()), "\n")
	if len(respLines) != 3 {
		t.Fatalf("expected 3 JSON-RPC responses, got %d:\n%s", len(respLines), outBuf.String())
	}
	if !strings.Contains(respLines[1], "01a232b1-71f5-7621-8d51-103ff19b80dd") {
		t.Fatalf("expected codex session hit in search response: %s", respLines[1])
	}
	var readResp struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(respLines[2]), &readResp); err != nil {
		t.Fatalf("unmarshal read response: %v", err)
	}
	if len(readResp.Result.Content) == 0 {
		t.Fatalf("empty read content: %s", respLines[2])
	}
	readText := readResp.Result.Content[0].Text
	if !strings.Contains(readText, "CHECKPOINT") || !strings.Contains(readText, `"raw"`) {
		t.Fatalf("expected raw CHECKPOINT event in read response: %s", readText)
	}

	// Verify valid JSON on every MCP response line
	for i, line := range respLines {
		var parsed map[string]any
		if err := json.Unmarshal([]byte(line), &parsed); err != nil {
			t.Fatalf("response line %d invalid json: %v", i, err)
		}
	}
}

func TestIndexerRegressionsRewriteTitlePruneAndPiID(t *testing.T) {
	home := t.TempDir()
	dbPath := filepath.Join(t.TempDir(), "events.db")

	// Pi file whose header id differs from filename suffix.
	piPath := filepath.Join(home, ".pi", "agent", "sessions", "--home-user-proj--", "2026-12-01T10-00-00-000Z_file-id-old.jsonl")
	writeFile(t, piPath, strings.Join([]string{
		`{"type":"session","version":3,"id":"header-id-canonical","timestamp":"2026-12-01T10:00:00Z","cwd":"/home/user/proj"}`,
		`{"type":"message","id":"m1","timestamp":"2026-12-01T10:00:01Z","message":{"role":"user","content":"alpha token"}}`,
	}, "\n")+"\n")

	// Codex file + session_index.jsonl
	codexIndex := filepath.Join(home, ".codex", "session_index.jsonl")
	codexID := "01a232b1-71f5-7621-8d51-103ff19b80dd"
	writeFile(t, codexIndex, `{"id":"`+codexID+`","thread_name":"Old Title","updated_at":"2026-12-01T10:00:00Z"}`+"\n")
	codexPath := filepath.Join(home, ".codex", "sessions", "2026", "12", "01", "rollout-2026-12-01T10-00-00-"+codexID+".jsonl")
	writeFile(t, codexPath, strings.Join([]string{
		`{"timestamp":"2026-12-01T10:00:00Z","ordinal":0,"type":"session_meta","payload":{"id":"`+codexID+`","cwd":"/home/user/proj"}}`,
		`{"timestamp":"2026-12-01T10:00:01Z","ordinal":1,"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"codex_v1_word"}]}}`,
	}, "\n")+"\n")

	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()
	ix := New(st, Config{HomeDir: home, Workers: 2, MinSyncInterval: time.Millisecond})
	ctx := context.Background()

	if _, err := ix.Sync(ctx); err != nil {
		t.Fatalf("sync1: %v", err)
	}

	// 1. Append to Pi file (including a session_info rename) -> keeps single canonical session and applies rename.
	appendFile(t, piPath, strings.Join([]string{
		`{"type":"session_info","id":"si2","timestamp":"2026-12-01T10:00:30Z","name":"Renamed Pi Session"}`,
		`{"type":"message","id":"m2","timestamp":"2026-12-01T10:01:00Z","message":{"role":"user","content":"beta token"}}`,
	}, "\n")+"\n")
	if _, err := ix.Sync(ctx); err != nil {
		t.Fatalf("sync2: %v", err)
	}
	piList, err := ix.ListSessions(store.ListOptions{Agent: "pi"})
	if err != nil || len(piList) != 1 || piList[0].SessionID != "header-id-canonical" || piList[0].StepCount != 2 || piList[0].Title != "Renamed Pi Session" {
		t.Fatalf("Pi incremental split session or missed rename: %+v err=%v", piList, err)
	}

	// 2. Update Codex title in session_index.jsonl without touching rollout file.
	writeFile(t, codexIndex, `{"id":"`+codexID+`","thread_name":"Renamed Title","updated_at":"2026-12-01T11:00:00Z"}`+"\n")
	s3, err := ix.Sync(ctx)
	if err != nil {
		t.Fatalf("sync3: %v", err)
	}
	if s3.TitlesUpdated != 1 {
		t.Fatalf("expected 1 delayed title update, got %+v", s3)
	}
	codexRead, err := ix.ReadSession(store.ReadOptions{SessionID: codexID, FromStep: 0, ToStep: 5})
	if err != nil || codexRead.Session.Title != "Renamed Title" {
		t.Fatalf("delayed title not applied: %+v err=%v", codexRead, err)
	}

	// 3. Rewrite Codex file in-place to the EXACT same byte size with new content & newer mtime.
	writeFile(t, codexPath, strings.Join([]string{
		`{"timestamp":"2026-12-01T10:00:00Z","ordinal":0,"type":"session_meta","payload":{"id":"`+codexID+`","cwd":"/home/user/proj"}}`,
		`{"timestamp":"2026-12-01T10:00:01Z","ordinal":1,"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"codex_v2_word"}]}}`,
	}, "\n")+"\n")
	future := time.Now().Add(4 * time.Second)
	_ = os.Chtimes(codexPath, future, future)
	if _, err := ix.Sync(ctx); err != nil {
		t.Fatalf("sync4: %v", err)
	}
	hitsV1, _ := ix.Search(store.SearchOptions{Query: "codex_v1_word", Limit: 5})
	hitsV2, _ := ix.Search(store.SearchOptions{Query: "codex_v2_word", Limit: 5})
	if len(hitsV1) != 0 || len(hitsV2) != 1 {
		t.Fatalf("same-size rewrite not re-indexed: v1=%d v2=%d", len(hitsV1), len(hitsV2))
	}

	// 4. Delete Codex file -> pruned from sessions and FTS5.
	if err := os.Remove(codexPath); err != nil {
		t.Fatalf("remove codex: %v", err)
	}
	s5, err := ix.Sync(ctx)
	if err != nil {
		t.Fatalf("sync5: %v", err)
	}
	if s5.PrunedSessions != 1 {
		t.Fatalf("expected 1 pruned session, got %+v", s5)
	}
	hitsAfterDelete, _ := ix.Search(store.SearchOptions{Query: "codex_v2_word", Limit: 5})
	if len(hitsAfterDelete) != 0 {
		t.Fatalf("deleted session still searchable: %+v", hitsAfterDelete)
	}

	// 5. Partial directory EACCES must NOT prune sessions in unreadable subtrees.
	piProjDir := filepath.Dir(piPath)
	if os.Geteuid() != 0 {
		if err := os.Chmod(piProjDir, 0o000); err != nil {
			t.Fatalf("chmod 0000: %v", err)
		}
		t.Cleanup(func() { _ = os.Chmod(piProjDir, 0o755) })
		s6, err := ix.Sync(ctx)
		if err != nil {
			t.Fatalf("sync6: %v", err)
		}
		_ = os.Chmod(piProjDir, 0o755)
		if s6.PrunedSessions != 0 {
			t.Fatalf("partial EACCES pruned %d sessions, want 0", s6.PrunedSessions)
		}
		piAfter, _ := ix.ListSessions(store.ListOptions{Agent: "pi"})
		if len(piAfter) != 1 {
			t.Fatalf("Pi session disappeared after partial EACCES: %+v", piAfter)
		}
	}

	// 6. Sync(ctx) honors context cancellation while waiting on an external flock.
	lockPath := dbPath + ".lock"
	holder, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("open lock holder: %v", err)
	}
	defer holder.Close()
	if err := syscall.Flock(int(holder.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatalf("flock holder: %v", err)
	}
	defer syscall.Flock(int(holder.Fd()), syscall.LOCK_UN)

	cctx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if _, err := ix.Sync(cctx); err == nil {
		t.Fatal("expected Sync(ctx) to fail with context error while flock is held")
	}
}

func TestIndexerRegressionsR2TitlePrecedenceAndHeaderDedup(t *testing.T) {
	home := t.TempDir()
	dbPath := filepath.Join(t.TempDir(), "r2.db")

	// 1. Antigravity starts with SYSTEM_MESSAGE (no title yet), then receives first USER_INPUT incrementally.
	agPath := filepath.Join(home, ".t3", "userdata", "providers", "antigravity",
		"p1", "antigravity-acp", "brain", "ag-sys-first", ".system_generated", "logs", "transcript_full.jsonl")
	writeFile(t, agPath, `{"step_index":0,"source":"SYSTEM","type":"SYSTEM_MESSAGE","created_at":"2026-12-03T10:00:00Z","content":"boot notice"}`+"\n")

	// 2. Claude has custom-title initially, then receives a later summary incrementally (must NOT overwrite custom-title).
	clPath := filepath.Join(home, ".claude", "projects", "-home-user-proj", "cl-custom.jsonl")
	writeFile(t, clPath, strings.Join([]string{
		`{"type":"custom-title","customTitle":"My Manual Title","timestamp":"2026-12-03T10:00:00Z"}`,
		`{"type":"user","cwd":"/home/user/proj","timestamp":"2026-12-03T10:00:01Z","message":{"role":"user","content":"start work"}}`,
	}, "\n")+"\n")

	// 3. Two Pi files with DIFFERENT filenames sharing the SAME header session_id -> newer/larger copy wins deterministically.
	piOld := filepath.Join(home, ".pi", "agent", "sessions", "--home-user-proj--", "2026-12-03T09-00-00-000Z_copy-a.jsonl")
	piNew := filepath.Join(home, ".pi", "agent", "sessions", "--home-user-proj--", "2026-12-03T09-00-00-000Z_copy-b.jsonl")
	writeFile(t, piOld, strings.Join([]string{
		`{"type":"session","version":3,"id":"shared-pi-hdr","timestamp":"2026-12-03T09:00:00Z","cwd":"/home/user/proj"}`,
		`{"type":"message","id":"m1","timestamp":"2026-12-03T09:00:01Z","message":{"role":"user","content":"stale copy"}}`,
	}, "\n")+"\n")
	writeFile(t, piNew, strings.Join([]string{
		`{"type":"session","version":3,"id":"shared-pi-hdr","timestamp":"2026-12-03T09:00:00Z","cwd":"/home/user/proj"}`,
		`{"type":"message","id":"m1","timestamp":"2026-12-03T09:00:01Z","message":{"role":"user","content":"stale copy"}}`,
		`{"type":"message","id":"m2","timestamp":"2026-12-03T09:05:00Z","message":{"role":"user","content":"newer copy step"}}`,
	}, "\n")+"\n")
	newer := time.Now().Add(5 * time.Second)
	_ = os.Chtimes(piNew, newer, newer)

	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()
	ix := New(st, Config{HomeDir: home, Workers: 4, MinSyncInterval: time.Millisecond})
	ctx := context.Background()

	if _, err := ix.Sync(ctx); err != nil {
		t.Fatalf("sync1: %v", err)
	}

	// Verify Pi header dedup kept the newer 2-step copy across repeated syncs (second Sync must not let stale copy overwrite).
	piRead, err := ix.ReadSession(store.ReadOptions{SessionID: "shared-pi-hdr", FromStep: 0, ToStep: 10})
	if err != nil || len(piRead.Events) != 2 {
		t.Fatalf("expected newer Pi copy with 2 events after sync1, got %+v err=%v", piRead, err)
	}

	// 4. Claude starts with legacy summary (rank 1), then receives ai-title (rank 2 -> upgrades),
	// then custom-title (rank 3 -> upgrades), then later ai-title (must NOT downgrade).
	clUpgrade := filepath.Join(home, ".claude", "projects", "-home-user-proj", "cl-upgrade.jsonl")
	writeFile(t, clUpgrade, strings.Join([]string{
		`{"type":"summary","summary":"Legacy Summary Title","timestamp":"2026-12-03T10:00:00Z"}`,
		`{"type":"user","cwd":"/home/user/proj","timestamp":"2026-12-03T10:00:01Z","message":{"role":"user","content":"work"}}`,
	}, "\n")+"\n")

	// Append first USER_INPUT to Antigravity and compaction summary to Claude.
	appendFile(t, agPath, `{"step_index":1,"source":"USER_EXPLICIT","type":"USER_INPUT","created_at":"2026-12-03T10:01:00Z","content":"First real user task"}`+"\n")
	appendFile(t, clPath, `{"type":"summary","summary":"Auto compaction title","timestamp":"2026-12-03T10:05:00Z"}`+"\n")
	if _, err := ix.Sync(ctx); err != nil {
		t.Fatalf("sync2: %v", err)
	}

	// After sync2, Pi duplicate MUST still keep the 2-step newer copy!
	piRead2, err := ix.ReadSession(store.ReadOptions{SessionID: "shared-pi-hdr", FromStep: 0, ToStep: 10})
	if err != nil || len(piRead2.Events) != 2 {
		t.Fatalf("stale Pi copy overwrote newer copy on second Sync: %+v err=%v", piRead2, err)
	}

	agRead, err := ix.ReadSession(store.ReadOptions{SessionID: "ag-sys-first", FromStep: 0, ToStep: 10})
	if err != nil || agRead.Session.Title != "First real user task" {
		t.Fatalf("Antigravity delayed first USER_INPUT did not set fallback title: %+v err=%v", agRead, err)
	}
	clRead, err := ix.ReadSession(store.ReadOptions{SessionID: "cl-custom", FromStep: 0, ToStep: 10})
	if err != nil || clRead.Session.Title != "My Manual Title" {
		t.Fatalf("Claude manual custom-title was overwritten by later summary: %+v err=%v", clRead, err)
	}

	// Incremental ai-title upgrades Claude summary (rank 1 -> rank 2).
	appendFile(t, clUpgrade, `{"type":"ai-title","aiTitle":"Better AI Title","timestamp":"2026-12-03T10:02:00Z"}`+"\n")
	if _, err := ix.Sync(ctx); err != nil {
		t.Fatalf("sync3: %v", err)
	}
	clUpRead, err := ix.ReadSession(store.ReadOptions{SessionID: "cl-upgrade", FromStep: 0, ToStep: 10})
	if err != nil || clUpRead.Session.Title != "Better AI Title" {
		t.Fatalf("Claude ai-title did not upgrade summary title: %+v err=%v", clUpRead, err)
	}

	// If the newer Pi copy sits in a temporarily unreadable directory (partial scan EACCES),
	// the surviving older copy must NOT overwrite the live newer copy.
	piNewDir := filepath.Join(home, ".pi", "agent", "sessions", "--home-user-proj-new--")
	piNewMoved := filepath.Join(piNewDir, "2026-12-03T09-00-00-000Z_copy-b.jsonl")
	writeFile(t, piNewMoved, strings.Join([]string{
		`{"type":"session","version":3,"id":"shared-pi-hdr","timestamp":"2026-12-03T09:00:00Z","cwd":"/home/user/proj"}`,
		`{"type":"message","id":"m1","timestamp":"2026-12-03T09:00:01Z","message":{"role":"user","content":"stale copy"}}`,
		`{"type":"message","id":"m2","timestamp":"2026-12-03T09:05:00Z","message":{"role":"user","content":"newer copy step"}}`,
	}, "\n")+"\n")
	newer2 := time.Now().Add(10 * time.Second)
	_ = os.Chtimes(piNewMoved, newer2, newer2)
	_ = os.Remove(piNew)
	if _, err := ix.Sync(ctx); err != nil {
		t.Fatalf("sync-moved: %v", err)
	}
	if os.Geteuid() != 0 {
		if err := os.Chmod(piNewDir, 0o000); err != nil {
			t.Fatalf("chmod piNewDir: %v", err)
		}
		t.Cleanup(func() { _ = os.Chmod(piNewDir, 0o755) })
		if _, err := ix.Sync(ctx); err != nil {
			t.Fatalf("sync-eacces-dup: %v", err)
		}
		_ = os.Chmod(piNewDir, 0o755)
		piProtected, err := ix.ReadSession(store.ReadOptions{SessionID: "shared-pi-hdr", FromStep: 0, ToStep: 10})
		if err != nil || len(piProtected.Events) != 2 {
			t.Fatalf("partial scan EACCES let stale Pi copy overwrite newer copy: %+v err=%v", piProtected, err)
		}
	}

	// Deleting the newer Pi copy cleanly allows the surviving older copy to take over immediately in the same Sync.
	if err := os.Remove(piNewMoved); err != nil {
		t.Fatalf("remove piNewMoved: %v", err)
	}
	if _, err := ix.Sync(ctx); err != nil {
		t.Fatalf("sync4: %v", err)
	}
	piFallback, err := ix.ReadSession(store.ReadOptions{SessionID: "shared-pi-hdr", FromStep: 0, ToStep: 10})
	if err != nil || len(piFallback.Events) != 1 || piFallback.Session.TranscriptPath != piOld {
		t.Fatalf("surviving Pi copy did not take over in same Sync: %+v err=%v", piFallback, err)
	}
}
