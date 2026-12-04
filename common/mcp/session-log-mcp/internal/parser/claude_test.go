package parser

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/daanqq/agent-config/common/mcp/session-log-mcp/internal/model"
)

type claudeFixture struct {
	path    string
	lines   []string
	offsets []int64
	size    int64
}

// newClaudeFixture writes lines into a temp transcript and records the byte offset of each.
func newClaudeFixture(t *testing.T, lines ...string) *claudeFixture {
	t.Helper()
	dir := t.TempDir()
	f := &claudeFixture{path: filepath.Join(dir, "sess-1.jsonl"), lines: lines}
	var b strings.Builder
	for _, l := range lines {
		f.offsets = append(f.offsets, int64(b.Len()))
		b.WriteString(l)
		b.WriteByte('\n')
	}
	data := []byte(b.String())
	if err := os.WriteFile(f.path, data, 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	f.size = int64(len(data))
	return f
}

func (f *claudeFixture) source(override func(*SourceFile)) SourceFile {
	src := SourceFile{
		Agent:          "claude",
		SessionID:      "sess-1",
		TranscriptPath: f.path,
		MtimeNs:        1700000000000000000,
		Size:           f.size,
	}
	if override != nil {
		override(&src)
	}
	return src
}

func (f *claudeFixture) assertEventLine(t *testing.T, ev model.Event, lineIdx int) {
	t.Helper()
	if ev.ByteOffset != f.offsets[lineIdx] {
		t.Errorf("event %d byte offset = %d, want %d (line %d)", ev.StepIndex, ev.ByteOffset, f.offsets[lineIdx], lineIdx)
	}
	if ev.ByteLen != int64(len(f.lines[lineIdx])) {
		t.Errorf("event %d byte len = %d, want %d (line %d)", ev.StepIndex, ev.ByteLen, len(f.lines[lineIdx]), lineIdx)
	}
}

func parseClaude(t *testing.T, src SourceFile, opts ParseOptions) *model.ParseResult {
	t.Helper()
	res, err := NewClaudeParser().Parse(src, opts)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return res
}

func TestClaudeParserIdentity(t *testing.T) {
	var p ProviderParser = NewClaudeParser()
	if got := p.Agent(); got != "claude" {
		t.Fatalf("Agent() = %q, want %q", got, "claude")
	}
	missing := filepath.Join(t.TempDir(), "missing.jsonl")
	if _, err := p.Parse(SourceFile{TranscriptPath: missing}, ParseOptions{}); err == nil {
		t.Fatal("expected an error for a missing transcript")
	}
}

func TestClaudeParseFullSession(t *testing.T) {
	// A blob above the largest real line (2.6 MB) must not break the scan.
	hugeBlob := strings.Repeat("QUJD", 700000)
	f := newClaudeFixture(t,
		`{"type":"mode","mode":"default"}`,
		`{"type":"api-request-blob","blob":"`+hugeBlob+`"}`,
		`{"type":"progress","data":{"stage":"streaming"}}`,
		`{"type":"user","timestamp":"2026-11-10T09:31:42.130Z","cwd":"/home/user/echat","sessionId":"sess-1","message":{"role":"user","content":"<system-reminder>noise</system-reminder>\nFix build T-123 in internal/parser/parser.go"}}`,
		`{"type":"assistant","timestamp":"2026-11-10T09:31:43.000Z","cwd":"/home/user/echat","message":{"model":"claude-opus-5-5","content":[{"type":"thinking","thinking":"hmm"},{"type":"text","text":"Reading parser.go"},{"type":"tool_use","id":"toolu_1","name":"Read","input":{"file_path":"/home/user/echat/internal/a.go"}}]}}`,
		`{"type":"user","timestamp":"2026-11-10T09:31:44.000Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"boom: cannot open internal/a.go","is_error":true}]}}`,
		`{"type":"assistant","timestamp":"2026-11-10T09:31:45.000Z","message":{"model":"claude-opus-5-5","content":[{"type":"thinking","thinking":"only thinking"}]}}`,
		`{"type":"summary","summary":"Legacy session summary","leafUuid":"leaf-1"}`,
		`{"type":"system","subtype":"compact_boundary","content":"Conversation compacted","level":"info","timestamp":"2026-11-10T10:00:00.000Z","cwd":"/tmp/elsewhere"}`,
		`{"type":"custom-title","customTitle":"UI chats review","sessionId":"sess-1"}`,
		`{"type":"user","timestamp":"2026-11-10T10:01:00.000Z","cwd":"/tmp/elsewhere","message":{"role":"user","content":"second prompt"}}`,
		`{"type":"system","subtype":"api_error","level":"error","timestamp":"2026-11-10T10:05:00.000Z","error":{"message":"Connection error.","formatted":"Connection error. (ENOTFOUND)"}}`,
	)

	res := parseClaude(t, f.source(func(src *SourceFile) {
		src.WorkspaceHint = "/home/user/fallback"
		src.TitleHint = "hint title"
	}), ParseOptions{})

	sess := res.Session
	if sess.SessionID != "sess-1" || sess.Agent != "claude" {
		t.Errorf("session id/agent = %q/%q", sess.SessionID, sess.Agent)
	}
	if sess.Workspace != "/home/user/echat" {
		t.Errorf("workspace = %q, want first cwd", sess.Workspace)
	}
	if sess.Title != "UI chats review" {
		t.Errorf("title = %q, want custom-title value", sess.Title)
	}
	if sess.Preview != "Fix build T-123 in internal/parser/parser.go" {
		t.Errorf("preview = %q", sess.Preview)
	}
	if sess.StartedAt != "2026-11-10T09:31:42.130Z" {
		t.Errorf("started_at = %q", sess.StartedAt)
	}
	if sess.UpdatedAt != "2026-11-10T10:05:00.000Z" {
		t.Errorf("updated_at = %q", sess.UpdatedAt)
	}
	if !sess.HasCompaction {
		t.Error("has_compaction = false, want true")
	}
	if sess.TranscriptPath != f.path || sess.FileMtimeNs != 1700000000000000000 || sess.FileSize != f.size {
		t.Errorf("file metadata not propagated: %+v", sess)
	}
	if res.NewOffset != f.size {
		t.Errorf("new offset = %d, want %d", res.NewOffset, f.size)
	}
	if sess.StepCount != 7 {
		t.Errorf("step count = %d, want 7", sess.StepCount)
	}

	want := []struct {
		line      int
		source    string
		eventType string
		text      string
	}{
		{3, "user", "user", "Fix build T-123 in internal/parser/parser.go"},
		{4, "assistant", "assistant", "Reading parser.go"},
		{5, "tool", "tool_result", "boom: cannot open internal/a.go"},
		{7, "compaction", "summary", "Legacy session summary"},
		{8, "compaction", "compact_boundary", "Conversation compacted"},
		{10, "user", "user", "second prompt"},
		{11, "error", "api_error", ""},
	}
	if len(res.Events) != len(want) {
		t.Fatalf("events = %d, want %d: %+v", len(res.Events), len(want), res.Events)
	}
	for i, exp := range want {
		ev := res.Events[i]
		if ev.StepIndex != i {
			t.Errorf("event %d step index = %d", i, ev.StepIndex)
		}
		if ev.SessionID != "sess-1" {
			t.Errorf("event %d session id = %q", i, ev.SessionID)
		}
		if ev.Source != exp.source || ev.EventType != exp.eventType {
			t.Errorf("event %d = %s/%s, want %s/%s", i, ev.Source, ev.EventType, exp.source, exp.eventType)
		}
		if exp.text != "" && !strings.Contains(ev.TextClean, exp.text) {
			t.Errorf("event %d text = %q, want %q", i, ev.TextClean, exp.text)
		}
		f.assertEventLine(t, ev, exp.line)
	}

	if !strings.Contains(res.Events[0].FilesTouched, "T-123") ||
		!strings.Contains(res.Events[0].FilesTouched, "internal/parser/parser.go") {
		t.Errorf("user files touched = %q", res.Events[0].FilesTouched)
	}
	if got := res.Events[1].ToolNames; got != "Read" {
		t.Errorf("assistant tool names = %q, want Read", got)
	}
	if got := res.Events[1].Model; got != "claude-opus-5-5" {
		t.Errorf("assistant model = %q", got)
	}
	if !strings.Contains(res.Events[1].FilesTouched, "/home/user/echat/internal/a.go") {
		t.Errorf("assistant files touched = %q", res.Events[1].FilesTouched)
	}
	if !strings.Contains(res.Events[2].ErrorText, "boom") {
		t.Errorf("tool result error = %q", res.Events[2].ErrorText)
	}
	if !strings.Contains(res.Events[2].FilesTouched, "internal/a.go") {
		t.Errorf("tool result files touched = %q", res.Events[2].FilesTouched)
	}
	if !strings.Contains(res.Events[6].ErrorText, "Connection error.") {
		t.Errorf("system error text = %q", res.Events[6].ErrorText)
	}

	raw, truncated, err := ReadRawLine(f.path, res.Events[5].ByteOffset, res.Events[5].ByteLen, 4096)
	if err != nil || truncated {
		t.Fatalf("ReadRawLine: err=%v truncated=%v", err, truncated)
	}
	if !strings.Contains(raw, "second prompt") {
		t.Errorf("raw line at event offset = %q", raw)
	}
}

func TestClaudeSkipsTelemetry(t *testing.T) {
	hugeBlob := strings.Repeat("A", 2700000)
	f := newClaudeFixture(t,
		`{"type":"api-request-shape","shape":{"fields":["a"]}}`,
		`{"type":"api-request-blob","blob":"`+hugeBlob+`"}`,
		`{"type":"api-request","request":{"body":"x"}}`,
		`{"type":"progress","progress":{"step":"x"}}`,
		`{"type":"file-history-snapshot","snapshot":{}}`,
		`{"type":"attachment","attachment":{"type":"file","filename":"a.go"}}`,
		`{"type":"mode","mode":"default"}`,
		`{"type":"permission-mode","permissionMode":"bypassPermissions"}`,
		`{"type":"atis-latch","value":1}`,
		`{"type":"cost-state","totalCost":1.5}`,
		`{"type":"queue-operation","op":"push"}`,
		`{"type":"last-prompt","prompt":"hi"}`,
		`{"type":"tools-used","tools":["Bash"]}`,
		`{"type":"agent-name","agentName":"x"}`,
		`{"type":"future-telemetry","x":1}`,
		`{"type":"system","subtype":"turn_duration","durationMs":118876,"timestamp":"2026-11-10T09:00:00.000Z"}`,
	)

	res := parseClaude(t, f.source(nil), ParseOptions{})
	if len(res.Events) != 0 {
		t.Fatalf("events = %d, want 0: %+v", len(res.Events), res.Events)
	}
	if res.Session.StepCount != 0 {
		t.Errorf("step count = %d, want 0", res.Session.StepCount)
	}
	if res.NewOffset != f.size {
		t.Errorf("new offset = %d, want %d", res.NewOffset, f.size)
	}
	if res.Session.HasCompaction {
		t.Error("has_compaction = true, want false")
	}
}

func TestClaudeIncrementalParse(t *testing.T) {
	f := newClaudeFixture(t,
		`{"type":"user","timestamp":"2026-11-10T09:00:00.000Z","cwd":"/home/user/echat","message":{"role":"user","content":"first prompt"}}`,
		`{"type":"assistant","timestamp":"2026-11-10T09:00:01.000Z","message":{"model":"claude-opus-5-5","content":[{"type":"text","text":"first answer"}]}}`,
		`{"type":"user","timestamp":"2026-11-10T09:00:02.000Z","message":{"role":"user","content":"second prompt"}}`,
	)
	src := f.source(nil)

	full := parseClaude(t, src, ParseOptions{})
	if len(full.Events) != 3 {
		t.Fatalf("full parse events = %d, want 3", len(full.Events))
	}

	inc := parseClaude(t, src, ParseOptions{StartOffset: f.offsets[1], StartStep: 1})
	if len(inc.Events) != 2 {
		t.Fatalf("incremental events = %d, want 2: %+v", len(inc.Events), inc.Events)
	}
	for i, ev := range inc.Events {
		wantStep := i + 1
		if ev.StepIndex != wantStep {
			t.Errorf("incremental event %d step = %d, want %d", i, ev.StepIndex, wantStep)
		}
		fullEv := full.Events[wantStep]
		if ev.ByteOffset != fullEv.ByteOffset || ev.ByteLen != fullEv.ByteLen {
			t.Errorf("incremental event %d offsets = %d/%d, want %d/%d", i, ev.ByteOffset, ev.ByteLen, fullEv.ByteOffset, fullEv.ByteLen)
		}
		if ev.TextClean != fullEv.TextClean {
			t.Errorf("incremental event %d text = %q, want %q", i, ev.TextClean, fullEv.TextClean)
		}
	}
	f.assertEventLine(t, inc.Events[0], 1)
	f.assertEventLine(t, inc.Events[1], 2)
	if inc.NewOffset != f.size {
		t.Errorf("new offset = %d, want %d", inc.NewOffset, f.size)
	}
	if inc.Session.StepCount != 3 {
		t.Errorf("step count = %d, want 3", inc.Session.StepCount)
	}
}

func TestClaudeSubagentSessionIdentity(t *testing.T) {
	lines := []string{
		`{"type":"user","timestamp":"2026-11-10T09:00:00.000Z","cwd":"/home/user/echat","sessionId":"parent-session","message":{"role":"user","content":"delegated work"}}`,
		`{"type":"fork-context-ref","agentId":"a5e3","parentSessionId":"parent-session","contextLength":13}`,
	}

	// Discovery-provided id wins over the parent id stored in every subagent record.
	sub := newClaudeFixture(t, lines...)
	res := parseClaude(t, sub.source(func(src *SourceFile) {
		src.SessionID = "agent-b7f1"
		src.ParentHint = "parent-session"
	}), ParseOptions{})
	if res.Session.SessionID != "agent-b7f1" {
		t.Errorf("session id = %q, want agent-b7f1", res.Session.SessionID)
	}
	if res.Session.ParentSessionID != "parent-session" {
		t.Errorf("parent session id = %q, want parent-session", res.Session.ParentSessionID)
	}
	if len(res.Events) != 1 || res.Events[0].SessionID != "agent-b7f1" {
		t.Errorf("events = %+v", res.Events)
	}

	// Without a discovery hint the basename is used and the parent comes from the record.
	dir := t.TempDir()
	other := filepath.Join(dir, "8f2c.jsonl")
	if err := os.WriteFile(other, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	info, err := os.Stat(other)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	plain := parseClaude(t, SourceFile{TranscriptPath: other, Size: info.Size()}, ParseOptions{})
	if plain.Session.SessionID != "8f2c" {
		t.Errorf("session id = %q, want basename 8f2c", plain.Session.SessionID)
	}
	if plain.Session.ParentSessionID != "parent-session" {
		t.Errorf("parent session id = %q, want parent-session", plain.Session.ParentSessionID)
	}

	// A record that names its own session as parent must not produce a self parent.
	self := newClaudeFixture(t, `{"type":"fork-context-ref","parentSessionId":"self-id"}`)
	selfRes := parseClaude(t, self.source(func(src *SourceFile) { src.SessionID = "self-id" }), ParseOptions{})
	if selfRes.Session.ParentSessionID != "" {
		t.Errorf("parent session id = %q, want empty", selfRes.Session.ParentSessionID)
	}

	// forkedFrom on regular records is the last resort for the parent link.
	forked := newClaudeFixture(t, `{"type":"user","forkedFrom":{"sessionId":"origin-session","messageUuid":"u1"},"message":{"role":"user","content":"copied history"}}`)
	forkedRes := parseClaude(t, forked.source(nil), ParseOptions{})
	if forkedRes.Session.ParentSessionID != "origin-session" {
		t.Errorf("parent session id = %q, want origin-session", forkedRes.Session.ParentSessionID)
	}
}

func TestClaudeCompactionMarkers(t *testing.T) {
	f := newClaudeFixture(t,
		`{"type":"system","subtype":"compact_boundary","content":"Conversation compacted","level":"info","timestamp":"2026-11-10T09:00:00.000Z"}`,
		`{"type":"system","subtype":"microcompact_boundary","content":"Microcompacted","level":"info","timestamp":"2026-11-10T09:10:00.000Z"}`,
		`{"type":"summary","summary":"Older format summary"}`,
		`{"type":"user","isCompactSummary":true,"timestamp":"2026-11-10T09:20:00.000Z","message":{"role":"user","content":"This session is being continued from a previous conversation that ran out of context."}}`,
	)
	res := parseClaude(t, f.source(nil), ParseOptions{})
	if !res.Session.HasCompaction {
		t.Fatal("has_compaction = false, want true")
	}
	if len(res.Events) != 4 {
		t.Fatalf("events = %d, want 4: %+v", len(res.Events), res.Events)
	}
	wantTypes := []string{"compact_boundary", "microcompact_boundary", "summary", "compact_summary"}
	for i, want := range wantTypes {
		ev := res.Events[i]
		if ev.Source != "compaction" || ev.EventType != want {
			t.Errorf("event %d = %s/%s, want compaction/%s", i, ev.Source, ev.EventType, want)
		}
	}
	if !strings.Contains(res.Events[3].TextClean, "ran out of context") {
		t.Errorf("compact_summary text = %q", res.Events[3].TextClean)
	}
	if res.Session.Title != "Older format summary" {
		t.Errorf("title = %q, want legacy summary fallback", res.Session.Title)
	}
	if res.Session.Preview != "" {
		t.Errorf("preview = %q, want empty for a compact summary replay", res.Session.Preview)
	}
}

func TestClaudeUserContentForms(t *testing.T) {
	image := strings.Repeat("iVBORw0KGgo", 1000)
	f := newClaudeFixture(t,
		`{"type":"user","timestamp":"2026-11-10T09:00:00.000Z","cwd":"/home/user/proj","message":{"role":"user","content":"plain string prompt"}}`,
		`{"type":"user","timestamp":"2026-11-10T09:00:01.000Z","message":{"role":"user","content":[{"type":"text","text":"first block"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"`+image+`"}},{"type":"text","text":"second block"}]}}`,
		`{"type":"user","timestamp":"2026-11-10T09:00:02.000Z","message":{"role":"user","content":[{"type":"text","text":"<system-reminder>only noise</system-reminder>"}]}}`,
		`{"type":"user","timestamp":"2026-11-10T09:00:03.000Z","message":{"role":"user","content":null}}`,
		`{"type":"user","timestamp":"2026-11-10T09:00:04.000Z"}`,
	)
	res := parseClaude(t, f.source(nil), ParseOptions{})
	if len(res.Events) != 2 {
		t.Fatalf("events = %d, want 2: %+v", len(res.Events), res.Events)
	}
	if res.Events[0].TextClean != "plain string prompt" {
		t.Errorf("string content text = %q", res.Events[0].TextClean)
	}
	if res.Events[1].TextClean != "first block\nsecond block" {
		t.Errorf("array content text = %q", res.Events[1].TextClean)
	}
	if res.Session.Preview != "plain string prompt" {
		t.Errorf("preview = %q, want first clean prompt", res.Session.Preview)
	}
	f.assertEventLine(t, res.Events[0], 0)
	f.assertEventLine(t, res.Events[1], 1)
}

func TestClaudeToolResultTruncation(t *testing.T) {
	body := strings.Repeat("x", 20000)
	f := newClaudeFixture(t,
		`{"type":"user","timestamp":"2026-11-10T09:00:00.000Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_big","content":"`+body+`","is_error":true}]}}`,
	)
	res := parseClaude(t, f.source(nil), ParseOptions{})
	if len(res.Events) != 1 {
		t.Fatalf("events = %d, want 1", len(res.Events))
	}
	ev := res.Events[0]
	if len(ev.TextClean) > MaxToolOutputBytes+64 {
		t.Errorf("tool text len = %d, cap = %d", len(ev.TextClean), MaxToolOutputBytes)
	}
	if !strings.Contains(ev.TextClean, "[truncated") {
		t.Error("tool text is not middle-truncated")
	}
	if len(ev.ErrorText) > MaxEventTextBytes+64 {
		t.Errorf("error text len = %d, cap = %d", len(ev.ErrorText), MaxEventTextBytes)
	}
	if ev.ErrorText == "" {
		t.Error("error text is empty for an is_error tool result")
	}
}

func TestClaudeToolResultBlockForms(t *testing.T) {
	f := newClaudeFixture(t,
		`{"type":"user","timestamp":"2026-11-10T09:00:00.000Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":[{"type":"text","text":"block text body"},{"type":"image","source":{"type":"base64","data":"AAAA"}},{"type":"tool_reference","tool_name":"Read"}]}]}}`,
	)
	res := parseClaude(t, f.source(nil), ParseOptions{})
	if len(res.Events) != 1 {
		t.Fatalf("events = %d, want 1", len(res.Events))
	}
	if res.Events[0].Source != "tool" || res.Events[0].EventType != "tool_result" {
		t.Errorf("event = %s/%s", res.Events[0].Source, res.Events[0].EventType)
	}
	if res.Events[0].TextClean != "block text body" {
		t.Errorf("tool text = %q", res.Events[0].TextClean)
	}
	if res.Events[0].ErrorText != "" {
		t.Errorf("error text = %q, want empty", res.Events[0].ErrorText)
	}
}

func TestClaudeToolResultWithoutTextBody(t *testing.T) {
	f := newClaudeFixture(t,
		// ToolSearch answers carry only tool references, and screenshots carry only images.
		`{"type":"user","timestamp":"2026-11-10T09:00:00.000Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":[{"type":"tool_reference","tool_name":"WebFetch"},{"type":"tool_reference","tool_name":"WebSearch"}]}]}}`,
		`{"type":"user","timestamp":"2026-11-10T09:00:01.000Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_2","content":[{"type":"image","source":{"type":"base64","data":"AAAA"}}]}]}}`,
	)
	res := parseClaude(t, f.source(nil), ParseOptions{})
	if len(res.Events) != 1 {
		t.Fatalf("events = %d, want 1: %+v", len(res.Events), res.Events)
	}
	if got := res.Events[0].ToolNames; got != "WebFetch WebSearch" {
		t.Errorf("tool names = %q, want the referenced tools", got)
	}
	if res.Events[0].TextClean != "" {
		t.Errorf("text = %q, want empty", res.Events[0].TextClean)
	}
}

func TestClaudeUserAndToolTextInOneRecord(t *testing.T) {
	f := newClaudeFixture(t,
		`{"type":"user","timestamp":"2026-11-10T09:00:00.000Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"ok"},{"type":"text","text":"and now check internal/b.go"}]}}`,
	)
	res := parseClaude(t, f.source(nil), ParseOptions{})
	if len(res.Events) != 2 {
		t.Fatalf("events = %d, want 2: %+v", len(res.Events), res.Events)
	}
	if res.Events[0].Source != "tool" {
		t.Errorf("event 0 source = %q, want tool", res.Events[0].Source)
	}
	if res.Events[1].Source != "user" || !strings.Contains(res.Events[1].FilesTouched, "internal/b.go") {
		t.Errorf("event 1 = %+v", res.Events[1])
	}
}

func TestClaudeAssistantErrorRecord(t *testing.T) {
	f := newClaudeFixture(t,
		`{"type":"assistant","timestamp":"2026-11-10T09:00:00.000Z","isApiErrorMessage":true,"error":"unknown","apiErrorStatus":400,"message":{"model":"<synthetic>","content":[{"type":"text","text":"API Error: 400 invalid request"}]}}`,
		`{"type":"assistant","timestamp":"2026-11-10T09:00:01.000Z","message":{"model":"claude-opus-5-5","content":[{"type":"thinking","thinking":"nothing to say"}]}}`,
		`{"type":"assistant","timestamp":"2026-11-10T09:00:02.000Z","message":{"model":"claude-opus-5-5","content":[]}}`,
	)
	res := parseClaude(t, f.source(nil), ParseOptions{})
	if len(res.Events) != 1 {
		t.Fatalf("events = %d, want 1: %+v", len(res.Events), res.Events)
	}
	ev := res.Events[0]
	if ev.Source != "error" || ev.EventType != "api_error" {
		t.Errorf("event = %s/%s, want error/api_error", ev.Source, ev.EventType)
	}
	if ev.Model != "" {
		t.Errorf("model = %q, want empty for a synthetic record", ev.Model)
	}
	if !strings.Contains(ev.ErrorText, "API Error: 400") {
		t.Errorf("error text = %q", ev.ErrorText)
	}
}

func TestClaudeSkipsMetaAndKeepsHumanPrompt(t *testing.T) {
	f := newClaudeFixture(t,
		`{"type":"user","isMeta":true,"timestamp":"2026-11-10T09:00:00.000Z","message":{"role":"user","content":[{"type":"text","text":"[Image: source: /tmp/shot.png]"}]}}`,
		`{"type":"user","timestamp":"2026-11-10T09:00:01.000Z","message":{"role":"user","content":"real prompt about internal/parser/claude.go"}}`,
	)
	res := parseClaude(t, f.source(nil), ParseOptions{})
	if len(res.Events) != 1 {
		t.Fatalf("events = %d, want 1: %+v", len(res.Events), res.Events)
	}
	if res.Session.Preview != "real prompt about internal/parser/claude.go" {
		t.Errorf("preview = %q", res.Session.Preview)
	}
	if !strings.Contains(res.Events[0].FilesTouched, "internal/parser/claude.go") {
		t.Errorf("files touched = %q", res.Events[0].FilesTouched)
	}
}

func TestClaudeKeepsFirstCwd(t *testing.T) {
	f := newClaudeFixture(t,
		`{"type":"user","timestamp":"2026-11-10T09:00:00.000Z","cwd":"file:///home/user/proj/","message":{"role":"user","content":"first"}}`,
		`{"type":"user","timestamp":"2026-11-10T09:00:01.000Z","cwd":"/tmp/subdir","message":{"role":"user","content":"second"}}`,
		`{"type":"user","timestamp":"2026-11-10T09:00:02.000Z","message":{"role":"user","content":"third without cwd"}}`,
	)
	res := parseClaude(t, f.source(func(src *SourceFile) { src.WorkspaceHint = "/home/user/hint" }), ParseOptions{})
	if res.Session.Workspace != "/home/user/proj" {
		t.Errorf("workspace = %q, want normalized first cwd", res.Session.Workspace)
	}

	empty := newClaudeFixture(t, `{"type":"user","timestamp":"2026-11-10T09:00:00.000Z","message":{"role":"user","content":"no cwd at all"}}`)
	fallback := parseClaude(t, empty.source(func(src *SourceFile) { src.WorkspaceHint = "file:///home/user/hint/" }), ParseOptions{})
	if fallback.Session.Workspace != "/home/user/hint" {
		t.Errorf("workspace = %q, want normalized workspace hint", fallback.Session.Workspace)
	}
}

func TestClaudeTitlePrecedence(t *testing.T) {
	aiTitle := newClaudeFixture(t,
		`{"type":"ai-title","aiTitle":"Generated title"}`,
		`{"type":"ai-title","aiTitle":"Regenerated title"}`,
		`{"type":"custom-title","customTitle":"Human title"}`,
	)
	res := parseClaude(t, aiTitle.source(func(src *SourceFile) { src.TitleHint = "sidecar title" }), ParseOptions{})
	if res.Session.Title != "Human title" {
		t.Errorf("title = %q, want human custom title", res.Session.Title)
	}

	sidecar := newClaudeFixture(t, `{"type":"ai-title","aiTitle":"Generated title"}`)
	if got := parseClaude(t, sidecar.source(func(src *SourceFile) { src.TitleHint = "sidecar title" }), ParseOptions{}).Session.Title; got != "Generated title" {
		t.Errorf("title = %q, want ai-title over sidecar hint", got)
	}

	hintOnly := newClaudeFixture(t, `{"type":"mode","mode":"default"}`)
	if got := parseClaude(t, hintOnly.source(func(src *SourceFile) { src.TitleHint = "sidecar title" }), ParseOptions{}).Session.Title; got != "sidecar title" {
		t.Errorf("title = %q, want sidecar hint", got)
	}
}

func TestClaudeHeaderScanIgnoresNestedType(t *testing.T) {
	// 6000 bytes of text push the top-level "type" beyond the scanned prefix.
	bigText := strings.Repeat("y", 6000)
	f := newClaudeFixture(t,
		// Real assistant layout: "message" (with its own nested type) comes before "type".
		`{"parentUuid":null,"isSidechain":false,"message":{"model":"claude-opus-5-5","id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"assistant after message"}]},"type":"assistant","timestamp":"2026-11-10T09:00:00.000Z","cwd":"/home/user/echat"}`,
		`{"parentUuid":null,"message":{"model":"claude-opus-5-5","content":[{"type":"text","text":"`+bigText+`"}]},"type":"assistant","timestamp":"2026-11-10T09:00:01.000Z"}`,
		`{"payload":{"type":"text"},"blob":"`+strings.Repeat("Z", 3000)+`","type":"api-request-blob"}`,
		`{"type":"system","payload":"`+bigText+`","subtype":"api_error","level":"error","error":{"message":"late subtype error"},"timestamp":"2026-11-10T09:00:02.000Z"}`,
	)
	res := parseClaude(t, f.source(nil), ParseOptions{})
	if len(res.Events) != 3 {
		t.Fatalf("events = %d, want 3: %+v", len(res.Events), res.Events)
	}
	if res.Events[0].Source != "assistant" || res.Events[0].TextClean != "assistant after message" {
		t.Errorf("event 0 = %+v", res.Events[0])
	}
	if res.Events[1].Source != "assistant" || !strings.HasPrefix(res.Events[1].TextClean, "yyy") {
		t.Errorf("event 1 = %+v", res.Events[1])
	}
	if res.Events[2].Source != "error" || res.Events[2].EventType != "api_error" {
		t.Errorf("event 2 = %+v", res.Events[2])
	}
	if res.Session.Workspace != "/home/user/echat" {
		t.Errorf("workspace = %q", res.Session.Workspace)
	}
}

func TestClaudeSkipsUnparsableLine(t *testing.T) {
	f := newClaudeFixture(t,
		`{"type":"user","timestamp":"2026-11-10T09:00:00.000Z","message":{"role":"user","content":"before the broken line"}}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"truncated`,
		`{"type":"user","timestamp":"2026-11-10T09:00:02.000Z","message":{"role":"user","content":"after the broken line"}}`,
	)
	res := parseClaude(t, f.source(nil), ParseOptions{})
	if len(res.Events) != 2 {
		t.Fatalf("events = %d, want 2: %+v", len(res.Events), res.Events)
	}
	if res.Events[0].TextClean != "before the broken line" || res.Events[1].TextClean != "after the broken line" {
		t.Errorf("texts = %q / %q", res.Events[0].TextClean, res.Events[1].TextClean)
	}
	if res.NewOffset != f.size {
		t.Errorf("new offset = %d, want %d", res.NewOffset, f.size)
	}
}
