package parser

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/daanqq/agent-config/common/mcp/session-log-mcp/internal/model"
)

// antigravityLine marshals one transcript record.
func antigravityLine(t *testing.T, fields map[string]any) string {
	t.Helper()
	b, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("marshal record: %v", err)
	}
	return string(b)
}

// antigravityWriteFile writes a transcript and returns its path and raw body.
func antigravityWriteFile(t *testing.T, dir string, lines []string) (string, string) {
	t.Helper()
	body := strings.Join(lines, "\n")
	if len(lines) > 0 {
		body += "\n"
	}
	path := filepath.Join(dir, "transcript_full.jsonl")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write transcript: %v", err)
	}
	return path, body
}

// antigravitySteps lists the step indexes of parsed events.
func antigravitySteps(events []model.Event) []int {
	out := make([]int, 0, len(events))
	for _, ev := range events {
		out = append(out, ev.StepIndex)
	}
	return out
}

// antigravityFindEvent returns the event with the given type, failing when absent.
func antigravityFindEvent(t *testing.T, events []model.Event, eventType string) model.Event {
	t.Helper()
	for _, ev := range events {
		if ev.EventType == eventType {
			return ev
		}
	}
	t.Fatalf("no %s event in %d parsed events", eventType, len(events))
	return model.Event{}
}

const antigravityUserContent = `<USER_REQUEST>
<t3_code_instructions>
## T3 Code interaction mode: Default
Use <cmd> for shell and <app> for apps.
</t3_code_instructions>

<user_request>
Please fix the parser bug in /home/user/proj/main.go
</user_request><runtime_info>In case you're asked: you are gemini-4-neon</runtime_info><workspace_folders>
- Your working directory: /home/user/proj
- proj (Git repository): /home/user/proj
</workspace_folders>
</USER_REQUEST>
<ADDITIONAL_METADATA>
The current local time is: 2026-11-30T10:52:14+05:00.
</ADDITIONAL_METADATA>
<USER_SETTINGS_CHANGE>
The user changed setting "Model Selection" from None to Gemini 4 Neon (High).
</USER_SETTINGS_CHANGE>`

func TestAntigravityParseUserInput(t *testing.T) {
	dir := t.TempDir()
	path, body := antigravityWriteFile(t, dir, []string{
		antigravityLine(t, map[string]any{
			"type":       "USER_INPUT",
			"created_at": "2026-11-30T05:52:14Z",
			"source":     "USER_EXPLICIT",
			"status":     "DONE",
			"step_index": 0,
			"content":    antigravityUserContent,
		}),
	})

	res, err := NewAntigravityParser().Parse(SourceFile{SessionID: "conv-1", TranscriptPath: path}, ParseOptions{})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(res.Events) != 1 {
		t.Fatalf("events = %d, want 1", len(res.Events))
	}
	ev := res.Events[0]
	if ev.Source != "user" || ev.EventType != "USER_INPUT" {
		t.Errorf("type = %s/%s, want user/USER_INPUT", ev.Source, ev.EventType)
	}
	wantText := "Please fix the parser bug in /home/user/proj/main.go"
	if ev.TextClean != wantText {
		t.Errorf("clean text = %q, want %q", ev.TextClean, wantText)
	}
	for _, unwanted := range []string{
		"T3 Code interaction mode", "runtime_info", "gemini-4-neon",
		"ADDITIONAL_METADATA", "USER_SETTINGS_CHANGE", "workspace_folders", "<user_request>",
	} {
		if strings.Contains(ev.TextClean, unwanted) {
			t.Errorf("clean text kept boilerplate %q: %q", unwanted, ev.TextClean)
		}
	}
	if !strings.Contains(ev.FilesTouched, "/home/user/proj/main.go") {
		t.Errorf("files touched = %q, want the edited file", ev.FilesTouched)
	}

	if res.Session.Agent != "antigravity" {
		t.Errorf("agent = %q", res.Session.Agent)
	}
	if res.Session.Workspace != "/home/user/proj" {
		t.Errorf("workspace = %q, want /home/user/proj (from workspace_folders)", res.Session.Workspace)
	}
	if res.Session.Preview != wantText {
		t.Errorf("preview = %q, want %q", res.Session.Preview, wantText)
	}
	if res.Session.Title != wantText {
		t.Errorf("fallback title = %q, want %q", res.Session.Title, wantText)
	}
	if res.Session.StartedAt != "2026-11-30T05:52:14.000Z" || res.Session.UpdatedAt != "2026-11-30T05:52:14.000Z" {
		t.Errorf("timestamps = %q / %q", res.Session.StartedAt, res.Session.UpdatedAt)
	}
	if res.Session.StepCount != 1 {
		t.Errorf("step count = %d, want 1", res.Session.StepCount)
	}
	if res.NewOffset != int64(len(body)) {
		t.Errorf("new offset = %d, want %d", res.NewOffset, len(body))
	}
}

func TestAntigravityParseEventTypes(t *testing.T) {
	dir := t.TempDir()
	path, _ := antigravityWriteFile(t, dir, []string{
		antigravityLine(t, map[string]any{
			"type":       "USER_INPUT",
			"created_at": "2026-11-30T05:52:14Z",
			"step_index": 0,
			"content":    antigravityUserContent,
		}),
		antigravityLine(t, map[string]any{
			"type":       "PLANNER_RESPONSE",
			"created_at": "2026-11-30T05:52:20Z",
			"step_index": 1,
			"model":      "gemini-4-neon-high",
			"thinking":   "THINKING_SECRET_MARKER",
			"content":    "I will read the file.",
			"tool_calls": []any{
				map[string]any{"name": "read_file", "args": map[string]any{"Path": "/home/user/proj/main.go", "StartLine": 1}},
				map[string]any{"name": "write_file", "args": map[string]any{
					"Path": "/home/user/proj/main.go", "Content": "FILE_BODY_MARKER " + strings.Repeat("x", 6000), "Overwrite": true,
				}},
				map[string]any{"name": "run_command", "args": map[string]any{"CommandLine": "go test ./...", "WaitMsBeforeAsync": 1000}},
				map[string]any{"name": "search_web", "args": map[string]any{"query": "sqlite busy_timeout"}},
			},
		}),
		antigravityLine(t, map[string]any{
			"type":       "GENERIC",
			"created_at": "2026-11-30T05:52:22Z",
			"status":     "DONE",
			"step_index": 2,
			"content":    "Created At: 2026-11-30T10:52:22+05:00\nCompleted At: 2026-11-30T10:52:22+05:00\nCommand exited with code 0.\n\nCommand output:\nok /home/user/proj 0.5s",
		}),
		antigravityLine(t, map[string]any{
			"type":       "GENERIC",
			"created_at": "2026-11-30T05:52:25Z",
			"status":     "DONE",
			"step_index": 3,
			"content":    "Created At: 2026-11-30T10:52:25+05:00\nCommand exited with code 2.\n\nCommand output:\nFAIL /home/user/proj/main.go",
		}),
		antigravityLine(t, map[string]any{
			"type":       "GENERIC",
			"created_at": "2026-11-30T05:52:26Z",
			"status":     "ERROR",
			"step_index": 4,
			"error":      "tool call denied by pre-tool hook: policy",
		}),
		antigravityLine(t, map[string]any{
			"type":       "CHECKPOINT",
			"created_at": "2026-11-30T05:53:00Z",
			"step_index": 5,
			"content":    "# Resuming from a compaction\nThis summary was generated at 2026-11-30T05:53:00Z.",
		}),
		antigravityLine(t, map[string]any{
			"type":       "ERROR_MESSAGE",
			"created_at": "2026-11-30T05:53:10Z",
			"status":     "DONE",
			"step_index": 6,
			"error":      "API error (attempt 1): transport error (Unavailable, HTTP 503)",
		}),
		antigravityLine(t, map[string]any{
			"type":       "SYSTEM_MESSAGE",
			"created_at": "2026-11-30T05:53:20Z",
			"step_index": 7,
			"content":    "<SYSTEM_MESSAGE>\n[Message] sender=parent content=Task id finished with result: Command exited with code 0.\n</SYSTEM_MESSAGE>",
		}),
		antigravityLine(t, map[string]any{
			"type":       "SYSTEM_MESSAGE",
			"created_at": "2026-11-30T05:53:21Z",
			"step_index": 8,
			"content":    "   \n\n  ",
		}),
	})

	res, err := NewAntigravityParser().Parse(SourceFile{
		SessionID:      "conv-2",
		Profile:        "antigravity-acp",
		TranscriptPath: path,
	}, ParseOptions{})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if got, want := len(res.Events), 8; got != want {
		t.Fatalf("events = %d, want %d: %+v", got, want, antigravitySteps(res.Events))
	}
	if got, want := antigravitySteps(res.Events), []int{0, 1, 2, 3, 4, 5, 6, 7}; !antigravityEqualInts(got, want) {
		t.Errorf("steps = %v, want %v", got, want)
	}

	planner := antigravityFindEvent(t, res.Events, "PLANNER_RESPONSE")
	if planner.Source != "assistant" {
		t.Errorf("planner source = %q", planner.Source)
	}
	if planner.Model != "gemini-4-neon-high" {
		t.Errorf("planner model = %q", planner.Model)
	}
	for _, want := range []string{
		"I will read the file.",
		"read_file /home/user/proj/main.go",
		"write_file /home/user/proj/main.go",
		"run_command go test ./...",
		"search_web sqlite busy_timeout",
	} {
		if !strings.Contains(planner.TextClean, want) {
			t.Errorf("planner text missing %q: %q", want, planner.TextClean)
		}
	}
	for _, unwanted := range []string{"THINKING_SECRET_MARKER", "FILE_BODY_MARKER", strings.Repeat("x", 100)} {
		if strings.Contains(planner.TextClean, unwanted) {
			t.Errorf("planner text dumped %q", clipUTF8(unwanted, 40))
		}
	}
	if planner.ToolNames != "read_file write_file run_command search_web" {
		t.Errorf("tool names = %q", planner.ToolNames)
	}
	if !strings.Contains(planner.FilesTouched, "/home/user/proj/main.go") {
		t.Errorf("planner files touched = %q", planner.FilesTouched)
	}

	tool := res.Events[2]
	if tool.Source != "tool" || tool.EventType != "GENERIC" {
		t.Errorf("tool event = %s/%s", tool.Source, tool.EventType)
	}
	if tool.ErrorText != "" {
		t.Errorf("clean command reported an error: %q", tool.ErrorText)
	}
	failed := res.Events[3]
	if !strings.Contains(failed.ErrorText, "Command exited with code 2") {
		t.Errorf("failing command error = %q", failed.ErrorText)
	}
	denied := res.Events[4]
	if denied.ErrorText != "tool call denied by pre-tool hook: policy" {
		t.Errorf("hook denial error = %q", denied.ErrorText)
	}

	checkpoint := res.Events[5]
	if checkpoint.Source != "compaction" || checkpoint.EventType != "CHECKPOINT" {
		t.Errorf("checkpoint = %s/%s", checkpoint.Source, checkpoint.EventType)
	}
	if !strings.Contains(checkpoint.TextClean, "# Resuming from a compaction") {
		t.Errorf("checkpoint text = %q", checkpoint.TextClean)
	}
	if !res.Session.HasCompaction {
		t.Error("HasCompaction not set by CHECKPOINT")
	}

	apiErr := res.Events[6]
	if apiErr.Source != "error" || apiErr.EventType != "ERROR_MESSAGE" {
		t.Errorf("error event = %s/%s", apiErr.Source, apiErr.EventType)
	}
	if !strings.Contains(apiErr.ErrorText, "HTTP 503") || !strings.Contains(apiErr.TextClean, "HTTP 503") {
		t.Errorf("error text = %q, clean = %q", apiErr.ErrorText, apiErr.TextClean)
	}

	system := res.Events[7]
	if system.Source != "system" || system.EventType != "SYSTEM_MESSAGE" {
		t.Errorf("system event = %s/%s", system.Source, system.EventType)
	}
	if !strings.Contains(system.TextClean, "Task id finished with result") {
		t.Errorf("system text = %q", system.TextClean)
	}

	if res.Session.StepCount != 9 {
		t.Errorf("step count = %d, want 9", res.Session.StepCount)
	}
	if res.Session.UpdatedAt != "2026-11-30T05:53:21.000Z" {
		t.Errorf("updated at = %q", res.Session.UpdatedAt)
	}
	if res.Session.Profile != "antigravity-acp" {
		t.Errorf("profile = %q", res.Session.Profile)
	}
}

func TestAntigravityStepIndexFallback(t *testing.T) {
	dir := t.TempDir()
	path, _ := antigravityWriteFile(t, dir, []string{
		antigravityLine(t, map[string]any{"type": "USER_INPUT", "content": "first"}),
		antigravityLine(t, map[string]any{"type": "USER_INPUT", "step_index": 5, "content": "second"}),
		antigravityLine(t, map[string]any{"type": "USER_INPUT", "step_index": -1, "content": "third"}),
		antigravityLine(t, map[string]any{"type": "USER_INPUT", "step_index": 3, "content": "fourth"}),
	})

	res, err := NewAntigravityParser().Parse(SourceFile{SessionID: "conv-3", TranscriptPath: path}, ParseOptions{})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if got, want := antigravitySteps(res.Events), []int{0, 5, 6, 3}; !antigravityEqualInts(got, want) {
		t.Errorf("steps = %v, want %v", got, want)
	}
	if res.Session.StepCount != 7 {
		t.Errorf("step count = %d, want 7", res.Session.StepCount)
	}
}

func TestAntigravityIncrementalParse(t *testing.T) {
	dir := t.TempDir()
	parser := NewAntigravityParser()

	path, body := antigravityWriteFile(t, dir, []string{
		antigravityLine(t, map[string]any{"type": "USER_INPUT", "step_index": 0, "content": "first turn"}),
		antigravityLine(t, map[string]any{"type": "PLANNER_RESPONSE", "step_index": 1, "content": "first reply"}),
	})
	first, err := parser.Parse(SourceFile{SessionID: "conv-4", TranscriptPath: path}, ParseOptions{})
	if err != nil {
		t.Fatalf("first parse: %v", err)
	}
	if len(first.Events) != 2 {
		t.Fatalf("first events = %d", len(first.Events))
	}
	firstOffset := first.NewOffset
	if firstOffset != int64(len(body)) {
		t.Fatalf("first offset = %d, want %d", firstOffset, len(body))
	}
	if first.Session.StepCount != 2 {
		t.Fatalf("first count = %d", first.Session.StepCount)
	}

	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open transcript: %v", err)
	}
	appended := antigravityLine(t, map[string]any{"type": "GENERIC", "step_index": 2, "content": "Created At: x\nCommand exited with code 0."}) + "\n" +
		antigravityLine(t, map[string]any{"type": "PLANNER_RESPONSE", "step_index": 3, "content": "second reply"}) + "\n"
	if _, err := f.WriteString(appended); err != nil {
		f.Close()
		t.Fatalf("append transcript: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close transcript: %v", err)
	}

	second, err := parser.Parse(SourceFile{SessionID: "conv-4", TranscriptPath: path}, ParseOptions{
		StartOffset: first.NewOffset,
		StartStep:   first.Session.StepCount,
	})
	if err != nil {
		t.Fatalf("incremental parse: %v", err)
	}
	if got, want := len(second.Events), 2; got != want {
		t.Fatalf("incremental events = %d, want %d", got, want)
	}
	if got, want := antigravitySteps(second.Events), []int{2, 3}; !antigravityEqualInts(got, want) {
		t.Errorf("incremental steps = %v, want %v", got, want)
	}
	if second.Events[0].ByteOffset < firstOffset {
		t.Errorf("incremental offset = %d, want >= %d", second.Events[0].ByteOffset, firstOffset)
	}
	if second.Session.StepCount != 4 {
		t.Errorf("cumulative count = %d, want 4", second.Session.StepCount)
	}
	if second.NewOffset != int64(len(body)+len(appended)) {
		t.Errorf("new offset = %d, want %d", second.NewOffset, len(body)+len(appended))
	}
}

func TestAntigravityMalformedLines(t *testing.T) {
	dir := t.TempDir()
	path, _ := antigravityWriteFile(t, dir, []string{
		antigravityLine(t, map[string]any{"type": "USER_INPUT", "step_index": 0, "content": "before the break"}),
		`{"type": "PLANNER_RESPONSE", "content": "cut off mid`,
		`not json at all`,
		antigravityLine(t, map[string]any{"type": "USER_INPUT", "step_index": 3, "content": "after the break"}),
	})

	res, err := NewAntigravityParser().Parse(SourceFile{SessionID: "conv-5", TranscriptPath: path}, ParseOptions{})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if got, want := len(res.Events), 2; got != want {
		t.Fatalf("events = %d, want %d", got, want)
	}
	if got, want := antigravitySteps(res.Events), []int{0, 3}; !antigravityEqualInts(got, want) {
		t.Errorf("steps = %v, want %v", got, want)
	}
	if res.Session.StepCount != 4 {
		t.Errorf("step count = %d, want 4", res.Session.StepCount)
	}
}

func TestAntigravityUserRequestProseSafety(t *testing.T) {
	dir := t.TempDir()
	path, _ := antigravityWriteFile(t, dir, []string{
		antigravityLine(t, map[string]any{
			"type":       "USER_INPUT",
			"step_index": 0,
			"content":    "<USER_REQUEST>\nThe docs mention the <USER_REQUEST> tag and <t3_code_instructions> inline.\n</USER_REQUEST>",
		}),
	})

	res, err := NewAntigravityParser().Parse(SourceFile{SessionID: "conv-6", TranscriptPath: path}, ParseOptions{})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(res.Events) != 1 {
		t.Fatalf("events = %d, want 1", len(res.Events))
	}
	text := res.Events[0].TextClean
	for _, want := range []string{"The docs mention the", "tag and", "inline."} {
		if !strings.Contains(text, want) {
			t.Errorf("prose lost %q: %q", want, text)
		}
	}
	if strings.Contains(text, "<USER_REQUEST>") {
		t.Errorf("wrapper tag kept in text: %q", text)
	}
}

func TestAntigravityArtifacts(t *testing.T) {
	dir := t.TempDir()
	report := filepath.Join(dir, "report.md")
	if err := os.WriteFile(report, []byte("# Report\n\nAntigravity findings."), 0o644); err != nil {
		t.Fatalf("write report: %v", err)
	}
	big := filepath.Join(dir, "big.md")
	if err := os.WriteFile(big, []byte(strings.Repeat("A", 80*1024)), 0o644); err != nil {
		t.Fatalf("write big report: %v", err)
	}
	notes := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(notes, []byte("not markdown"), 0o644); err != nil {
		t.Fatalf("write notes: %v", err)
	}
	transcript, _ := antigravityWriteFile(t, dir, []string{
		antigravityLine(t, map[string]any{"type": "USER_INPUT", "step_index": 0, "content": "produce a report"}),
	})

	res, err := NewAntigravityParser().Parse(SourceFile{
		SessionID:      "conv-7",
		TranscriptPath: transcript,
		ArtifactPaths:  []string{report, notes, filepath.Join(dir, "missing.md"), big},
	}, ParseOptions{})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if got, want := len(res.Artifacts), 2; got != want {
		t.Fatalf("artifacts = %d, want %d", got, want)
	}
	art := res.Artifacts[0]
	if art.SessionID != "conv-7" {
		t.Errorf("artifact session = %q", art.SessionID)
	}
	if art.Name != "report.md" || art.ArtifactPath != report {
		t.Errorf("artifact name/path = %q/%q", art.Name, art.ArtifactPath)
	}
	if !strings.Contains(art.Content, "Antigravity findings.") {
		t.Errorf("artifact content = %q", art.Content)
	}
	if art.FileSize != int64(len("# Report\n\nAntigravity findings.")) {
		t.Errorf("artifact size = %d", art.FileSize)
	}
	if art.FileMtimeNs <= 0 {
		t.Errorf("artifact mtime = %d", art.FileMtimeNs)
	}
	if _, err := time.Parse(time.RFC3339, art.UpdatedAt); err != nil {
		t.Errorf("artifact updated_at = %q: %v", art.UpdatedAt, err)
	}

	truncated := res.Artifacts[1]
	if truncated.FileSize != int64(80*1024) {
		t.Errorf("big artifact size = %d", truncated.FileSize)
	}
	if len(truncated.Content) >= 80*1024 || !strings.Contains(truncated.Content, "truncated") {
		t.Errorf("big artifact not capped: len = %d", len(truncated.Content))
	}
}

func TestAntigravityUserTextCleanup(t *testing.T) {
	dir := t.TempDir()
	path, _ := antigravityWriteFile(t, dir, []string{
		antigravityLine(t, map[string]any{
			"type":       "USER_INPUT",
			"step_index": 0,
			"content": `[Thread: Some title; ref=thread_abc]
Why does the session ask for authorization?
<t3_context version="1"><context kind="thread" id="thread_abc">earlier material</context></t3_context>
<assistant_citations>[{"citation":{"comment":"quoted"}}]</assistant_citations>
<USER_SETTINGS_CHANGE>The user changed setting Model Selection.</USER_SETTINGS_CHANGE>`,
		}),
	})

	res, err := NewAntigravityParser().Parse(SourceFile{SessionID: "conv-8", TranscriptPath: path}, ParseOptions{})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(res.Events) != 1 {
		t.Fatalf("events = %d, want 1", len(res.Events))
	}
	want := "Why does the session ask for authorization?"
	if got := res.Events[0].TextClean; got != want {
		t.Errorf("clean text = %q, want %q", got, want)
	}
	if res.Session.Title != want {
		t.Errorf("title = %q, want %q", res.Session.Title, want)
	}
	if res.Session.Preview != want {
		t.Errorf("preview = %q, want %q", res.Session.Preview, want)
	}
}

func TestAntigravitySessionIDFromPath(t *testing.T) {
	cases := []struct{ in, want string }{
		{"/home/user/.gemini/antigravity-cli/brain/07cdeada-febb-4cdb-832d-2cc91d2edce3/.system_generated/logs/transcript_full.jsonl", "07cdeada-febb-4cdb-832d-2cc91d2edce3"},
		{"/tmp/transcript_full.jsonl", ""},
		{"", ""},
	}
	for _, tc := range cases {
		if got := antigravitySessionIDFromPath(tc.in); got != tc.want {
			t.Errorf("antigravitySessionIDFromPath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestAntigravityLoadSummaries(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "conversation_summaries.db")

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE conversation_summaries(
		conversation_id TEXT PRIMARY KEY,
		title TEXT,
		preview TEXT,
		step_count INTEGER,
		last_modified_time DATETIME,
		workspace_uris TEXT,
		status TEXT,
		parent_conversation_id TEXT,
		nesting_depth INTEGER
	)`); err != nil {
		t.Fatalf("create table: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO conversation_summaries
		(conversation_id, title, preview, step_count, last_modified_time, workspace_uris, parent_conversation_id)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		"conv-a", "Spacehub Task Analysis", "Analyze T-6072", 42,
		"2026-11-20 16:45:30.165931664+00:00", `["file:///home/user/echat","file:///home/user/other"]`, ""); err != nil {
		t.Fatalf("insert parent row: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO conversation_summaries
		(conversation_id, title, preview, last_modified_time, workspace_uris, parent_conversation_id)
		VALUES (?, ?, ?, ?, ?, ?)`,
		"conv-b", "Child run", "", "2026-11-21T08:00:00Z", "[]", "conv-a"); err != nil {
		t.Fatalf("insert child row: %v", err)
	}

	summaries := LoadAntigravitySummaries(dbPath)
	if len(summaries) != 2 {
		t.Fatalf("summaries = %d, want 2", len(summaries))
	}
	parent, ok := summaries["conv-a"]
	if !ok {
		t.Fatalf("missing conv-a in %+v", summaries)
	}
	if parent.Title != "Spacehub Task Analysis" || parent.Preview != "Analyze T-6072" {
		t.Errorf("title/preview = %q/%q", parent.Title, parent.Preview)
	}
	if parent.Workspace != "/home/user/echat" {
		t.Errorf("workspace = %q, want /home/user/echat", parent.Workspace)
	}
	if parent.ParentConversationID != "" {
		t.Errorf("parent = %q, want empty", parent.ParentConversationID)
	}
	if parent.UpdatedAt != "2026-11-20T16:45:30.165Z" {
		t.Errorf("updated at = %q", parent.UpdatedAt)
	}
	child := summaries["conv-b"]
	if child.ParentConversationID != "conv-a" {
		t.Errorf("child parent = %q", child.ParentConversationID)
	}
	if child.Workspace != "" {
		t.Errorf("child workspace = %q, want empty", child.Workspace)
	}
	if child.UpdatedAt != "2026-11-21T08:00:00.000Z" {
		t.Errorf("child updated at = %q", child.UpdatedAt)
	}

	if got := LoadAntigravitySummaries(filepath.Join(dir, "missing.db")); len(got) != 0 {
		t.Errorf("missing db returned %d summaries", len(got))
	}
	if got := LoadAntigravitySummaries(""); len(got) != 0 {
		t.Errorf("empty path returned %d summaries", len(got))
	}
}

func TestAntigravityParserInterface(t *testing.T) {
	var p ProviderParser = NewAntigravityParser()
	if p.Agent() != "antigravity" {
		t.Errorf("agent = %q", p.Agent())
	}
}

func antigravityEqualInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
