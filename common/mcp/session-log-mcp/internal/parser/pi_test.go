package parser

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/daanqq/agent-config/common/mcp/session-log-mcp/internal/model"
)

const (
	piTestHeader = `{"type":"session","version":3,"id":"019ffa76-96e5-76bd-868f-fcefd18e3c0f","timestamp":"2026-08-13T09:31:43.717Z","cwd":"/home/user/agent-config","parentSession":"/home/user/.pi/agent/sessions/--home-user--/2026-08-13T09-00-00-000Z_018aaaaa-1111-7222-8333-944444444444.jsonl"}`

	piTestUser1 = `{"type":"message","id":"4e040fbf","parentId":"67162920","timestamp":"2026-08-13T09:32:11.107Z","message":{"role":"user","content":[{"type":"text","text":"  Посмотри T-1234 в /home/user/echat/tidy-client/src/app.tsx  "},{"type":"image","data":"iVBORw0KGgoAAAANSUhEUg==","mimeType":"image/png"}],"timestamp":1786613531104}}`

	piTestAssistant = `{"type":"message","id":"950b4a3f","parentId":"4e040fbf","timestamp":"2026-08-13T09:32:21.620Z","message":{"role":"assistant","content":[{"type":"thinking","thinking":"**Assessing**","thinkingSignature":"{\"id\":\"rs_1\",\"encrypted_content\":\"gAAA\"}"},{"type":"text","text":"Проверяю файл."},{"type":"toolCall","id":"call_abc","name":"read","arguments":{"path":"/home/user/echat/tidy-client/src/app.tsx","offset":1,"limit":10}}],"api":"openai-completions","provider":"openrouter","model":"z-ai/glm-5.3-flash","stopReason":"toolUse","usage":{"input":100,"output":10},"timestamp":1786613541620}}`

	piTestToolResult = `{"type":"message","id":"b318c98f","parentId":"950b4a3f","timestamp":"2026-08-13T09:32:22.000Z","message":{"role":"toolResult","toolCallId":"call_abc","toolName":"ffgrep","content":[{"type":"text","text":"app.tsx:12: no match for pattern in /home/user/echat/tidy-client/src/app.tsx"}],"isError":false,"timestamp":1786613542000,"durationMs":12}}`

	piTestToolError = `{"type":"message","id":"c318c98f","parentId":"b318c98f","timestamp":"2026-08-13T09:32:23.000Z","message":{"role":"toolResult","toolCallId":"call_def","toolName":"bash","content":[{"type":"text","text":"ENOENT: no such file or directory, access '/home/user/missing/file.go'\nsecond line"}],"isError":true,"timestamp":1786613543000}}`

	piTestCompaction = `{"type":"compaction","id":"6e6a3a4c","parentId":"d318c98f","timestamp":"2026-08-13T09:32:40.000Z","summary":"Compacted summary of the early conversation.","firstKeptEntryId":"ff31af4d","tokensBefore":230136,"fromHook":false,"systemMessage":{"role":"system","content":"huge prompt snapshot"}}`

	piTestUser2 = `{"type":"message","id":"e318c98f","parentId":"6e6a3a4c","timestamp":"2026-08-13T09:33:00.000Z","message":{"role":"user","content":[{"type":"text","text":"<system-reminder>ignore me</system-reminder>\n\nreal request"}],"timestamp":1786613580000}}`
)

// piWriteTranscript writes JSONL lines into a temp file named like a real Pi
// transcript (<timestamp>_<session id>.jsonl) and returns its path.
func piWriteTranscript(t *testing.T, lines ...string) string {
	t.Helper()
	return piWriteTranscriptNamed(t, "2026-08-13T09-31-43-717Z_019ffa76-96e5-76bd-868f-fcefd18e3c0f.jsonl", lines...)
}

func piWriteTranscriptNamed(t *testing.T, name string, lines ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	content := strings.Join(lines, "\n")
	if content != "" {
		content += "\n"
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write transcript: %v", err)
	}
	return path
}

func piAppend(t *testing.T, path string, lines ...string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open transcript for append: %v", err)
	}
	defer f.Close()
	if _, err := f.WriteString(strings.Join(lines, "\n") + "\n"); err != nil {
		t.Fatalf("append transcript: %v", err)
	}
}

func piSource(t *testing.T, path string) SourceFile {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat transcript: %v", err)
	}
	return SourceFile{
		Agent:          "pi",
		TranscriptPath: path,
		MtimeNs:        info.ModTime().UnixNano(),
		Size:           info.Size(),
	}
}

func piParse(t *testing.T, src SourceFile, opts ParseOptions) *model.ParseResult {
	t.Helper()
	res, err := NewPiParser().Parse(src, opts)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if res == nil {
		t.Fatal("parse returned nil result")
	}
	return res
}

func piEventKeys(events []model.Event) []string {
	out := make([]string, 0, len(events))
	for _, ev := range events {
		out = append(out, ev.Source+":"+ev.EventType)
	}
	return out
}

func TestPiParserIdentity(t *testing.T) {
	var p ProviderParser = NewPiParser()
	if p.Agent() != "pi" {
		t.Fatalf("Agent() = %q, want %q", p.Agent(), "pi")
	}
}

func TestPiParseFull(t *testing.T) {
	path := piWriteTranscript(t,
		piTestHeader,
		`{"type":"model_change","id":"78ef15bc","parentId":null,"timestamp":"2026-08-13T09:31:44.154Z","provider":"cliproxy","modelId":"gpt-5.6-sol"}`,
		`{"type":"thinking_level_change","id":"21917a88","parentId":"78ef15bc","timestamp":"2026-08-13T09:31:44.154Z","thinkingLevel":"high"}`,
		`{"type":"custom","customType":"plannotator","data":{"phase":"idle"},"id":"95bda673","parentId":"21917a88","timestamp":"2026-08-13T09:31:44.561Z"}`,
		`{"type":"session_info","id":"67162920","parentId":"95bda673","timestamp":"2026-08-13T09:31:44.600Z","name":"First title"}`,
		piTestUser1,
		piTestAssistant,
		piTestToolResult,
		piTestToolError,
		`{"type":"session_info","id":"d318c98f","parentId":"c318c98f","timestamp":"2026-08-13T09:32:30.000Z","name":"Renamed title"}`,
		piTestCompaction,
		piTestUser2,
	)
	src := piSource(t, path)
	src.SessionID = "stale-hint-id"
	res := piParse(t, src, ParseOptions{})

	sess := res.Session
	if sess.SessionID != "019ffa76-96e5-76bd-868f-fcefd18e3c0f" {
		t.Errorf("SessionID = %q, want header id", sess.SessionID)
	}
	if sess.Agent != "pi" {
		t.Errorf("Agent = %q, want pi", sess.Agent)
	}
	if sess.Workspace != "/home/user/agent-config" {
		t.Errorf("Workspace = %q", sess.Workspace)
	}
	if sess.ParentSessionID != "018aaaaa-1111-7222-8333-944444444444" {
		t.Errorf("ParentSessionID = %q", sess.ParentSessionID)
	}
	if sess.Title != "Renamed title" {
		t.Errorf("Title = %q, want latest session_info name", sess.Title)
	}
	wantPreview := "Посмотри T-1234 в /home/user/echat/tidy-client/src/app.tsx"
	if sess.Preview != wantPreview {
		t.Errorf("Preview = %q, want %q", sess.Preview, wantPreview)
	}
	if sess.StartedAt != "2026-08-13T09:31:43.717Z" {
		t.Errorf("StartedAt = %q", sess.StartedAt)
	}
	if sess.UpdatedAt != "2026-08-13T09:33:00.000Z" {
		t.Errorf("UpdatedAt = %q", sess.UpdatedAt)
	}
	if !sess.HasCompaction {
		t.Error("HasCompaction = false, want true")
	}
	if sess.TranscriptPath != path {
		t.Errorf("TranscriptPath = %q", sess.TranscriptPath)
	}
	if sess.FileSize != src.Size || sess.FileMtimeNs != src.MtimeNs {
		t.Errorf("file metadata not copied: size=%d/%d mtime=%d/%d", sess.FileSize, src.Size, sess.FileMtimeNs, src.MtimeNs)
	}
	if res.NewOffset != src.Size {
		t.Errorf("NewOffset = %d, want %d", res.NewOffset, src.Size)
	}

	wantKeys := []string{
		"user:user",
		"assistant:assistant",
		"tool:tool_result",
		"tool:tool_result",
		"compaction:compaction",
		"user:user",
	}
	if got := piEventKeys(res.Events); !slices.Equal(got, wantKeys) {
		t.Fatalf("event keys = %v, want %v", got, wantKeys)
	}
	if sess.StepCount != len(res.Events) {
		t.Errorf("StepCount = %d, want %d", sess.StepCount, len(res.Events))
	}

	for i, ev := range res.Events {
		if ev.StepIndex != i {
			t.Errorf("event %d StepIndex = %d", i, ev.StepIndex)
		}
		if ev.SessionID != sess.SessionID {
			t.Errorf("event %d SessionID = %q", i, ev.SessionID)
		}
		if ev.ByteLen <= 0 || ev.ByteOffset < 0 {
			t.Errorf("event %d offsets = (%d,%d)", i, ev.ByteOffset, ev.ByteLen)
		}
		if i > 0 && ev.ByteOffset <= res.Events[i-1].ByteOffset {
			t.Errorf("event %d ByteOffset %d not after %d", i, ev.ByteOffset, res.Events[i-1].ByteOffset)
		}
	}

	user1 := res.Events[0]
	if user1.CreatedAt != "2026-08-13T09:32:11.107Z" {
		t.Errorf("user CreatedAt = %q", user1.CreatedAt)
	}
	if strings.Contains(user1.TextClean, "iVBOR") {
		t.Error("base64 image leaked into TextClean")
	}
	if !strings.HasPrefix(user1.TextClean, "Посмотри T-1234") {
		t.Errorf("user TextClean = %q", user1.TextClean)
	}
	if !strings.Contains(user1.FilesTouched, "T-1234") {
		t.Errorf("user FilesTouched = %q, want T-1234", user1.FilesTouched)
	}
	if !strings.Contains(user1.FilesTouched, "/home/user/echat/tidy-client/src/app.tsx") {
		t.Errorf("user FilesTouched = %q, want abs path", user1.FilesTouched)
	}

	assistant := res.Events[1]
	if assistant.Model != "z-ai/glm-5.3-flash" {
		t.Errorf("assistant Model = %q", assistant.Model)
	}
	if assistant.ToolNames != "read" {
		t.Errorf("assistant ToolNames = %q, want read", assistant.ToolNames)
	}
	if strings.Contains(assistant.TextClean, "Assessing") || strings.Contains(assistant.TextClean, "gAAA") {
		t.Errorf("thinking/signature leaked into assistant TextClean: %q", assistant.TextClean)
	}
	if !strings.Contains(assistant.FilesTouched, "/home/user/echat/tidy-client/src/app.tsx") {
		t.Errorf("assistant FilesTouched = %q", assistant.FilesTouched)
	}
	if raw, _, err := ReadRawLine(path, assistant.ByteOffset, assistant.ByteLen, 0); err != nil || !strings.Contains(raw, `"role":"assistant"`) {
		t.Errorf("raw line at offset = %q, err = %v", raw, err)
	}

	toolOK := res.Events[2]
	if toolOK.ToolNames != "ffgrep" {
		t.Errorf("tool result ToolNames = %q", toolOK.ToolNames)
	}
	if toolOK.ErrorText != "" {
		t.Errorf("tool result ErrorText = %q, want empty", toolOK.ErrorText)
	}
	if !strings.Contains(toolOK.FilesTouched, "/home/user/echat/tidy-client/src/app.tsx") {
		t.Errorf("tool result FilesTouched = %q", toolOK.FilesTouched)
	}

	toolErr := res.Events[3]
	if !strings.HasPrefix(toolErr.ErrorText, "ENOENT: no such file or directory") {
		t.Errorf("tool error ErrorText = %q", toolErr.ErrorText)
	}
	if strings.Contains(toolErr.ErrorText, "second line") {
		t.Errorf("ErrorText should be a single line, got %q", toolErr.ErrorText)
	}

	comp := res.Events[4]
	if !strings.Contains(comp.TextClean, "Compacted summary") {
		t.Errorf("compaction TextClean = %q", comp.TextClean)
	}
	if strings.Contains(comp.TextClean, "huge prompt snapshot") {
		t.Error("compaction systemMessage leaked into TextClean")
	}

	user2 := res.Events[5]
	if user2.TextClean != "real request" {
		t.Errorf("boilerplate not stripped: %q", user2.TextClean)
	}
	if sess.Preview == user2.TextClean {
		t.Error("preview must come from the first user message")
	}
}

func TestPiParseIncremental(t *testing.T) {
	path := piWriteTranscript(t, piTestHeader, piTestUser1, piTestAssistant)
	src := piSource(t, path)
	first := piParse(t, src, ParseOptions{})

	if len(first.Events) != 2 {
		t.Fatalf("first parse events = %d, want 2", len(first.Events))
	}
	if first.NewOffset != src.Size {
		t.Fatalf("first NewOffset = %d, want %d", first.NewOffset, src.Size)
	}

	piAppend(t, path,
		`{"type":"message","id":"f318c98f","parentId":"950b4a3f","timestamp":"2026-08-13T09:34:00.000Z","message":{"role":"toolResult","toolCallId":"call_ghi","toolName":"read","content":[{"type":"text","text":"file body of /home/user/echat/tidy-client/src/app.tsx"}],"isError":false}}`,
		`{"type":"message","id":"a318c98f","parentId":"f318c98f","timestamp":"2026-08-13T09:35:00.000Z","message":{"role":"user","content":"следующий шаг"}}`,
	)

	nextSrc := piSource(t, path)
	nextSrc.SessionID = first.Session.SessionID
	second := piParse(t, nextSrc, ParseOptions{StartOffset: first.NewOffset, StartStep: first.Session.StepCount})

	if second.NewOffset != nextSrc.Size {
		t.Errorf("second NewOffset = %d, want %d", second.NewOffset, nextSrc.Size)
	}
	if got := piEventKeys(second.Events); !slices.Equal(got, []string{"tool:tool_result", "user:user"}) {
		t.Fatalf("second event keys = %v", got)
	}
	if second.Events[0].StepIndex != 2 || second.Events[1].StepIndex != 3 {
		t.Errorf("step numbering did not continue: %d, %d", second.Events[0].StepIndex, second.Events[1].StepIndex)
	}
	if second.Events[0].ByteOffset <= first.Events[1].ByteOffset {
		t.Errorf("incremental offset %d not after first parse offsets", second.Events[0].ByteOffset)
	}
	if second.Session.SessionID != first.Session.SessionID {
		t.Errorf("SessionID = %q, want %q", second.Session.SessionID, first.Session.SessionID)
	}
	if second.Session.StepCount != 4 {
		t.Errorf("StepCount = %d, want 4", second.Session.StepCount)
	}
	if second.Session.UpdatedAt != "2026-08-13T09:35:00.000Z" {
		t.Errorf("UpdatedAt = %q", second.Session.UpdatedAt)
	}
	if second.Session.Workspace != "" {
		t.Errorf("Workspace = %q, want empty without header", second.Session.Workspace)
	}
	if second.Session.Title != "" {
		t.Errorf("Title = %q, want empty without session_info", second.Session.Title)
	}
	if len(second.Events[1].TextClean) == 0 || second.Events[1].TextClean != "следующий шаг" {
		t.Errorf("string content not indexed: %q", second.Events[1].TextClean)
	}
}

func TestPiParseSkipsCorruptedLines(t *testing.T) {
	path := piWriteTranscript(t,
		piTestHeader,
		piTestUser1,
		strings.Repeat("\x00", 1002),
		`{"type":"message","id":"cut","message":{"role":"user","content":[{"type":"text","text":"truncated`,
		`not json at all`,
		`{"type":"message","id":"nul","message":{"role":"user","content":[{"type":"text","text":"nul\x00inside"}]}}`,
		piTestUser2,
	)
	src := piSource(t, path)
	res := piParse(t, src, ParseOptions{})

	if got := piEventKeys(res.Events); !slices.Equal(got, []string{"user:user", "user:user"}) {
		t.Fatalf("event keys = %v, want two user events", got)
	}
	if res.Events[1].StepIndex != 1 {
		t.Errorf("StepIndex = %d, want 1", res.Events[1].StepIndex)
	}
	if res.NewOffset != src.Size {
		t.Errorf("NewOffset = %d, want %d (corrupted lines must still advance)", res.NewOffset, src.Size)
	}
	if res.Session.StepCount != 2 {
		t.Errorf("StepCount = %d, want 2", res.Session.StepCount)
	}
}

func TestPiParseSkipsSystemAndNoise(t *testing.T) {
	hugeSystem := strings.Repeat("system prompt text ", 40000)
	path := piWriteTranscript(t,
		piTestHeader,
		`{"type":"message","id":"sys1","parentId":null,"timestamp":"2026-08-13T09:31:44.000Z","message":{"role":"system","content":"`+hugeSystem+`","sections":{"preamble":"x","rules":"y"}}}`,
		`{"type":"thinking_level_change","id":"t1","timestamp":"2026-08-13T09:31:45.000Z","thinkingLevel":"high"}`,
		`{"type":"context_edit","id":"t2","timestamp":"2026-08-13T09:31:46.000Z","targetId":"abc","replacement":null}`,
		`{"type":"label","id":"t3","timestamp":"2026-08-13T09:31:47.000Z","targetId":"abc","label":"x"}`,
		`{"type":"custom","customType":"plannotator","data":{"phase":"idle"},"id":"t4","timestamp":"2026-08-13T09:31:48.000Z"}`,
		`{"type":"usage","id":"t5","kind":"cache_warm","model":"gpt-5.6-sol","usage":{"input":1},"timestamp":"2026-08-13T09:31:49.000Z"}`,
		`{"type":"model_change","id":"t6","timestamp":"2026-08-13T09:31:50.000Z","provider":"cliproxy","modelId":"gpt-5.6-sol"}`,
	)
	src := piSource(t, path)
	res := piParse(t, src, ParseOptions{})

	if len(res.Events) != 0 {
		t.Fatalf("noise indexed as events: %v", piEventKeys(res.Events))
	}
	if res.Session.StepCount != 0 {
		t.Errorf("StepCount = %d, want 0", res.Session.StepCount)
	}
	if res.Session.Preview != "" {
		t.Errorf("Preview = %q, want empty", res.Session.Preview)
	}
	if res.NewOffset != src.Size {
		t.Errorf("NewOffset = %d, want %d", res.NewOffset, src.Size)
	}
}

func TestPiParseAssistantModelFallbackAndErrors(t *testing.T) {
	path := piWriteTranscript(t,
		piTestHeader,
		`{"type":"model_change","id":"mc1","timestamp":"2026-08-13T09:31:45.000Z","provider":"cliproxy","modelId":"gpt-5.6-sol"}`,
		`{"type":"message","id":"a1","parentId":"mc1","timestamp":"2026-08-13T09:32:00.000Z","message":{"role":"assistant","content":[{"type":"text","text":"answer"}],"stopReason":"stop"}}`,
		`{"type":"message","id":"a2","parentId":"a1","timestamp":"2026-08-13T09:33:00.000Z","message":{"role":"assistant","content":[],"stopReason":"error"}}`,
		`{"type":"message","id":"a3","parentId":"a2","timestamp":"2026-08-13T09:34:00.000Z","message":{"role":"assistant","content":[],"stopReason":"error","errorMessage":"provider transport failure: connection reset"}}`,
		`{"type":"message","id":"a4","parentId":"a3","timestamp":"2026-08-13T09:35:00.000Z","message":{"role":"assistant","content":[],"stopReason":"pending"}}`,
	)
	src := piSource(t, path)
	res := piParse(t, src, ParseOptions{})

	if len(res.Events) != 3 {
		t.Fatalf("events = %d (%v), want 3", len(res.Events), piEventKeys(res.Events))
	}
	if res.Events[0].Model != "gpt-5.6-sol" {
		t.Errorf("model fallback = %q, want model_change modelId", res.Events[0].Model)
	}
	if res.Events[1].ErrorText != "error" {
		t.Errorf("stopReason error without message = %q", res.Events[1].ErrorText)
	}
	if !strings.Contains(res.Events[2].ErrorText, "connection reset") {
		t.Errorf("errorMessage not captured: %q", res.Events[2].ErrorText)
	}
}

func TestPiParseToolCallsAndNestedResults(t *testing.T) {
	path := piWriteTranscript(t,
		piTestHeader,
		`{"type":"message","id":"a1","parentId":null,"timestamp":"2026-08-13T09:32:00.000Z","message":{"role":"assistant","content":[{"type":"toolCall","id":"c1","name":"read","arguments":{"path":"/home/user/ws/main.go"}},{"type":"toolCall","id":"c2","name":"bash","arguments":{"command":"go test ./..."}},{"type":"toolCall","id":"c3","name":"read","arguments":{"path":"/home/user/ws/other.go"}}],"model":"gpt-5.6-sol","stopReason":"toolUse"}}`,
		`{"type":"message","id":"r1","parentId":"a1","timestamp":"2026-08-13T09:32:05.000Z","message":{"role":"toolResult","toolCallId":"c2","toolName":"codemode","content":[{"type":"text","text":"codemode finished"}],"nestedCalls":{"calls":[{"id":"n1","name":"bash","status":"ok","arguments":{"command":"ls /home/user/ws/nested.txt"}},{"id":"n2","name":"ffgrep","status":"ok","argumentsBytes":10}],"complete":true},"isError":false}}`,
		`{"type":"message","id":"r2","parentId":"r1","timestamp":"2026-08-13T09:32:06.000Z","message":{"role":"tool","toolCallId":"c1","toolName":"read","content":"plain string tool output without paths","isError":false}}`,
	)
	src := piSource(t, path)
	res := piParse(t, src, ParseOptions{})

	if len(res.Events) != 3 {
		t.Fatalf("events = %d", len(res.Events))
	}
	assistant := res.Events[0]
	if assistant.ToolNames != "read bash" {
		t.Errorf("ToolNames = %q, want deduplicated order-preserving list", assistant.ToolNames)
	}
	if !strings.Contains(assistant.TextClean, "[tool calls]") {
		t.Errorf("pure tool call turn TextClean = %q", assistant.TextClean)
	}
	if !strings.Contains(assistant.FilesTouched, "/home/user/ws/main.go") || !strings.Contains(assistant.FilesTouched, "/home/user/ws/other.go") {
		t.Errorf("FilesTouched = %q", assistant.FilesTouched)
	}

	nested := res.Events[1]
	if nested.ToolNames != "codemode bash ffgrep" {
		t.Errorf("nested ToolNames = %q", nested.ToolNames)
	}
	if !strings.Contains(nested.FilesTouched, "/home/user/ws/nested.txt") {
		t.Errorf("nested FilesTouched = %q", nested.FilesTouched)
	}

	plain := res.Events[2]
	if plain.Source != "tool" || plain.EventType != "tool_result" {
		t.Errorf("role tool alias = %s:%s", plain.Source, plain.EventType)
	}
	if plain.TextClean != "plain string tool output without paths" {
		t.Errorf("string tool content = %q", plain.TextClean)
	}
	if plain.ToolNames != "read" {
		t.Errorf("ToolNames = %q", plain.ToolNames)
	}
}

func TestPiParseCompactionAndBranchSummary(t *testing.T) {
	path := piWriteTranscript(t,
		`{"type":"session","version":3,"id":"019ffa76-96e5-76bd-868f-fcefd18e3c0f","timestamp":"2026-08-13T09:31:43.717Z","cwd":"/home/user","parentSession":"018aaaaa-1111-7222-8333-944444444444"}`,
		piTestCompaction,
		`{"type":"branch_summary","id":"b13c3e43","parentId":"6e6a3a4c","timestamp":"2026-08-13T09:32:50.000Z","fromId":"e127960c","summary":"The user explored a different conversation branch.","fromHook":true}`,
		`{"type":"compaction","id":"6e6a3a4d","parentId":"b13c3e43","timestamp":"2026-08-13T09:32:55.000Z","summary":"","tokensBefore":10}`,
	)
	src := piSource(t, path)
	res := piParse(t, src, ParseOptions{})

	if !res.Session.HasCompaction {
		t.Error("HasCompaction = false")
	}
	if res.Session.ParentSessionID != "018aaaaa-1111-7222-8333-944444444444" {
		t.Errorf("bare parentSession mangled: %q", res.Session.ParentSessionID)
	}
	if got := piEventKeys(res.Events); !slices.Equal(got, []string{"compaction:compaction", "compaction:branch_summary"}) {
		t.Fatalf("event keys = %v", got)
	}
	if !strings.Contains(res.Events[1].TextClean, "different conversation branch") {
		t.Errorf("branch summary TextClean = %q", res.Events[1].TextClean)
	}
}

func TestPiParseBashExecutionAndCustomMessage(t *testing.T) {
	path := piWriteTranscript(t,
		piTestHeader,
		`{"type":"message","id":"b1","parentId":null,"timestamp":"2026-08-13T09:32:00.000Z","message":{"role":"bashExecution","command":"go test ./internal/parser/...","output":"ok  \tgithub.com/daanqq/agent-config/common/mcp/session-log-mcp/internal/parser","exitCode":0,"cancelled":false,"excludeFromContext":false}}`,
		`{"type":"message","id":"b2","parentId":"b1","timestamp":"2026-08-13T09:32:10.000Z","message":{"role":"bashExecution","command":"cat /home/user/missing.txt","output":"cat: /home/user/missing.txt: No such file or directory","exitCode":1}}`,
		`{"type":"custom_message","id":"c1","parentId":"b2","customType":"background-terminal-result","display":true,"content":"Background terminal bt-32 exited (exit 0) after 10s.","details":{"id":"bt-32","status":"done"},"timestamp":"2026-08-13T09:32:20.000Z"}`,
		`{"type":"custom_message","id":"c2","parentId":"c1","customType":"mr-echat-generation","display":false,"content":[{"type":"text","text":"Generated MR text for /home/user/echat"}],"timestamp":"2026-08-13T09:32:30.000Z"}`,
		`{"type":"custom_message","id":"c3","parentId":"c2","customType":"noise","display":true,"content":"","timestamp":"2026-08-13T09:32:40.000Z"}`,
	)
	src := piSource(t, path)
	res := piParse(t, src, ParseOptions{})

	wantKeys := []string{"user:bash_execution", "user:bash_execution", "system:custom_message", "system:custom_message"}
	if got := piEventKeys(res.Events); !slices.Equal(got, wantKeys) {
		t.Fatalf("event keys = %v, want %v", got, wantKeys)
	}
	if res.Events[0].ErrorText != "" {
		t.Errorf("exit 0 ErrorText = %q", res.Events[0].ErrorText)
	}
	if !strings.Contains(res.Events[0].TextClean, "$ go test") {
		t.Errorf("bash TextClean = %q", res.Events[0].TextClean)
	}
	if res.Events[1].ErrorText != "exit code 1" {
		t.Errorf("exit 1 ErrorText = %q", res.Events[1].ErrorText)
	}
	if !strings.Contains(res.Events[1].FilesTouched, "/home/user/missing.txt") {
		t.Errorf("bash FilesTouched = %q", res.Events[1].FilesTouched)
	}
	if !strings.Contains(res.Events[2].TextClean, "Background terminal bt-32") {
		t.Errorf("custom message TextClean = %q", res.Events[2].TextClean)
	}
	if !strings.Contains(res.Events[3].TextClean, "Generated MR text") || !strings.Contains(res.Events[3].FilesTouched, "/home/user/echat") {
		t.Errorf("block custom message = %q / %q", res.Events[3].TextClean, res.Events[3].FilesTouched)
	}
	if res.Session.Title != "" {
		t.Errorf("Title = %q, want empty without session_info", res.Session.Title)
	}
}

func TestPiParseFallsBackToHintsAndFilename(t *testing.T) {
	path := piWriteTranscriptNamed(t, "2026-01-02T03-04-05-006Z_019faaaa-bbbb-7ccc-8ddd-eeeeeeeeeeee.jsonl",
		piTestUser1,
	)
	src := piSource(t, path)
	src.SessionID = ""
	src.WorkspaceHint = "file:///home/user/workspace/"
	src.TitleHint = "Hint title"
	src.ParentHint = "/home/user/.pi/agent/sessions/--x--/2026-01-01T00-00-00-000Z_018fffff-2222-7333-8444-955555555555.jsonl"
	res := piParse(t, src, ParseOptions{})

	if res.Session.SessionID != "019faaaa-bbbb-7ccc-8ddd-eeeeeeeeeeee" {
		t.Errorf("SessionID = %q, want filename suffix", res.Session.SessionID)
	}
	if res.Session.Workspace != "/home/user/workspace" {
		t.Errorf("Workspace = %q", res.Session.Workspace)
	}
	if res.Session.Title != "Hint title" {
		t.Errorf("Title = %q", res.Session.Title)
	}
	if res.Session.ParentSessionID != "018fffff-2222-7333-8444-955555555555" {
		t.Errorf("ParentSessionID = %q", res.Session.ParentSessionID)
	}
	if len(res.Events) != 1 || res.Events[0].SessionID != "019faaaa-bbbb-7ccc-8ddd-eeeeeeeeeeee" {
		t.Errorf("events = %v, SessionID = %q", piEventKeys(res.Events), res.Events[0].SessionID)
	}
}

func TestPiParseLargeLine(t *testing.T) {
	bigSignature := strings.Repeat("A", 5<<20)
	assistant := `{"type":"message","id":"big","parentId":"u1","timestamp":"2026-08-13T09:32:00.000Z","message":{"role":"assistant","content":[{"type":"thinking","thinking":"hmm","thinkingSignature":"` + bigSignature + `"},{"type":"text","text":"done"}],"model":"gpt-5.6-sol","stopReason":"stop"}}`
	path := piWriteTranscript(t, piTestHeader, piTestUser1, assistant, piTestUser2)
	src := piSource(t, path)
	res := piParse(t, src, ParseOptions{})

	if src.Size < 5<<20 {
		t.Fatalf("fixture size = %d, want > 5MB", src.Size)
	}
	if got := piEventKeys(res.Events); !slices.Equal(got, []string{"user:user", "assistant:assistant", "user:user"}) {
		t.Fatalf("event keys = %v", got)
	}
	if res.Events[1].TextClean != "done" {
		t.Errorf("large assistant TextClean = %q", res.Events[1].TextClean)
	}
	if res.NewOffset != src.Size {
		t.Errorf("NewOffset = %d, want %d", res.NewOffset, src.Size)
	}
}

func TestPiParseTruncatesOversizedText(t *testing.T) {
	longUser := strings.Repeat("user line of text\n", 4000)
	longTool := strings.Repeat("tool output line\n", 40000)
	path := piWriteTranscript(t,
		piTestHeader,
		`{"type":"message","id":"u1","parentId":null,"timestamp":"2026-08-13T09:32:00.000Z","message":{"role":"user","content":[{"type":"text","text":"`+strings.ReplaceAll(longUser, "\n", `\n`)+`"}]}}`,
		`{"type":"message","id":"r1","parentId":"u1","timestamp":"2026-08-13T09:32:05.000Z","message":{"role":"toolResult","toolCallId":"c1","toolName":"bash","content":[{"type":"text","text":"`+strings.ReplaceAll(longTool, "\n", `\n`)+`"}],"isError":false}}`,
	)
	src := piSource(t, path)
	res := piParse(t, src, ParseOptions{})

	if len(res.Events) != 2 {
		t.Fatalf("events = %d", len(res.Events))
	}
	userText := res.Events[0].TextClean
	if len(userText) > MaxEventTextBytes+64 {
		t.Errorf("user TextClean = %d bytes, want <= %d", len(userText), MaxEventTextBytes+64)
	}
	if !strings.Contains(userText, "truncated") {
		t.Errorf("user TextClean was not truncated: %d bytes", len(userText))
	}
	toolText := res.Events[1].TextClean
	if len(toolText) > MaxToolOutputBytes+64 {
		t.Errorf("tool TextClean = %d bytes, want <= %d", len(toolText), MaxToolOutputBytes+64)
	}
	if !strings.Contains(toolText, "truncated") {
		t.Errorf("tool TextClean was not truncated: %d bytes", len(toolText))
	}
}

func TestPiSessionIDFromPath(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"/home/user/.pi/agent/sessions/--home-user--/2026-08-13T09-31-43-717Z_019ffa76-96e5-76bd-868f-fcefd18e3c0f.jsonl", "019ffa76-96e5-76bd-868f-fcefd18e3c0f"},
		{"/home/user/.pi/agent/subagent-sessions/2026-08-13T09-31-43-717Z_019ffa76-96e5-76bd-868f-fcefd18e3c0f.jsonl", "019ffa76-96e5-76bd-868f-fcefd18e3c0f"},
		{"018aaaaa-1111-7222-8333-944444444444", "018aaaaa-1111-7222-8333-944444444444"},
		{"/tmp/session.jsonl", "session"},
	}
	for _, c := range cases {
		if got := piSessionIDFromPath(c.in); got != c.want {
			t.Errorf("piSessionIDFromPath(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
