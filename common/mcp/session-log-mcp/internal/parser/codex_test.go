package parser

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/daanqq/agent-config/common/mcp/session-log-mcp/internal/model"
)

const (
	codexGenASessionID = "019f7e96-f377-7941-b20b-162aa20d8b26"
	codexGenBSessionID = "01a1d573-f83d-7e10-ba8c-fb57879a20f5"
	codexParentID      = "01a1d48d-8ae7-7772-802e-a8da8c3a015a"
)

// codexWriteJSONL writes records as JSON lines and returns the file size.
func codexWriteJSONL(t *testing.T, path string, records []map[string]any) int64 {
	t.Helper()
	var buf strings.Builder
	for _, rec := range records {
		raw, err := json.Marshal(rec)
		if err != nil {
			t.Fatalf("marshal record: %v", err)
		}
		buf.Write(raw)
		buf.WriteByte('\n')
	}
	if err := os.WriteFile(path, []byte(buf.String()), 0o644); err != nil {
		t.Fatalf("write transcript: %v", err)
	}
	return int64(buf.Len())
}

func codexAppendJSONL(t *testing.T, path string, records []map[string]any) int64 {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open transcript: %v", err)
	}
	defer f.Close()
	for _, rec := range records {
		raw, err := json.Marshal(rec)
		if err != nil {
			t.Fatalf("marshal record: %v", err)
		}
		if _, err := f.Write(append(raw, '\n')); err != nil {
			t.Fatalf("append record: %v", err)
		}
	}
	info, err := f.Stat()
	if err != nil {
		t.Fatalf("stat transcript: %v", err)
	}
	return info.Size()
}

func codexRec(ts, typ string, payload any) map[string]any {
	return map[string]any{"timestamp": ts, "type": typ, "payload": payload}
}

func codexRecOrd(ts string, ordinal int, typ string, payload any) map[string]any {
	return map[string]any{"timestamp": ts, "ordinal": ordinal, "type": typ, "payload": payload}
}

func codexMsg(role string, parts ...string) map[string]any {
	content := make([]map[string]any, 0, len(parts))
	for _, p := range parts {
		content = append(content, map[string]any{"type": "input_text", "text": p})
	}
	return map[string]any{"type": "message", "role": role, "content": content}
}

func codexAssistantMsg(text string) map[string]any {
	return map[string]any{
		"type":    "message",
		"role":    "assistant",
		"content": []map[string]any{{"type": "output_text", "text": text}},
	}
}

func codexEventKeys(events []model.Event) []string {
	keys := make([]string, 0, len(events))
	for _, ev := range events {
		keys = append(keys, ev.Source+"/"+ev.EventType)
	}
	return keys
}

func TestCodexParserGenA(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rollout-2026-07-20T13-14-09-"+codexGenASessionID+".jsonl")

	records := []map[string]any{
		codexRec("2026-07-20T08:14:11.617Z", "session_meta", map[string]any{
			"session_id":  codexGenASessionID,
			"id":          codexGenASessionID,
			"cwd":         "/home/user/echat/tidy-client",
			"originator":  "pi-subagents",
			"cli_version": "0.144.5",
			"source":      "vscode",
		}),
		codexRec("2026-07-20T08:14:11.618Z", "event_msg", map[string]any{"type": "task_started"}),
		codexRec("2026-07-20T08:14:12.000Z", "response_item", codexMsg("developer", "You are Codex, an agent based on GPT-5.")),
		codexRec("2026-07-20T08:14:12.100Z", "response_item", codexMsg("user",
			"# AGENTS.md instructions for /home/user/echat\n\n<INSTRUCTIONS>\nProject rules\n</INSTRUCTIONS>")),
		codexRec("2026-07-20T08:14:12.200Z", "response_item", codexMsg("user", "Проверь парсер /home/user/echat/src/parser.go")),
		codexRec("2026-07-20T08:14:12.300Z", "world_state", map[string]any{
			"full":  true,
			"state": map[string]any{"agents_md": map[string]any{"text": "noise"}},
		}),
		codexRec("2026-07-20T08:14:12.400Z", "turn_context", map[string]any{
			"cwd":       "/home/user/echat/tidy-client",
			"model":     "gpt-5.6-sol",
			"effort":    "high",
			"workspace": []string{"/home/user/echat/tidy-client"},
		}),
		codexRec("2026-07-20T08:14:13.000Z", "response_item", codexAssistantMsg("Проверяю парсер и смежные вызовы.")),
		codexRec("2026-07-20T08:14:14.000Z", "response_item", map[string]any{
			"type":    "custom_tool_call",
			"id":      "ctc_1",
			"status":  "completed",
			"call_id": "call_1",
			"name":    "exec",
			"input":   "const r = await tools.exec_command({cmd:\"rtk rg parser /home/user/echat\",\"workdir\":\"/home/user/echat\"}); text(r.output);",
		}),
		codexRec("2026-07-20T08:14:14.500Z", "response_item", map[string]any{
			"type":    "custom_tool_call_output",
			"call_id": "call_1",
			"output": []map[string]any{
				{"type": "input_text", "text": "Script completed\nWall time 0.1 seconds\nOutput:\n"},
				{"type": "input_text", "text": "{\"exit_code\":0,\"output\":\"src/parser.go:1\"}"},
			},
		}),
		codexRec("2026-07-20T08:14:14.600Z", "event_msg", map[string]any{
			"type":    "user_message",
			"message": "Проверь парсер /home/user/echat/src/parser.go",
		}),
		codexRec("2026-07-20T08:14:15.000Z", "event_msg", map[string]any{
			"type": "token_count",
			"info": map[string]any{"total_token_usage": map[string]any{"total_tokens": 100}},
		}),
	}
	size := codexWriteJSONL(t, path, records)

	res, err := NewCodexParser().Parse(SourceFile{
		Agent:          "codex",
		SessionID:      "path-hint",
		TranscriptPath: path,
		WorkspaceHint:  "/home/user/echat",
		Size:           size,
	}, ParseOptions{})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}

	if res.Session.SessionID != codexGenASessionID {
		t.Fatalf("session id = %q", res.Session.SessionID)
	}
	if res.Session.Agent != "codex" {
		t.Fatalf("agent = %q", res.Session.Agent)
	}
	if res.Session.Workspace != "/home/user/echat/tidy-client" {
		t.Fatalf("workspace = %q", res.Session.Workspace)
	}
	wantPreview := "Проверь парсер /home/user/echat/src/parser.go"
	if res.Session.Preview != wantPreview {
		t.Fatalf("preview = %q, want %q", res.Session.Preview, wantPreview)
	}
	if res.Session.Title != wantPreview {
		t.Fatalf("title = %q, want preview fallback", res.Session.Title)
	}
	if res.Session.StartedAt != "2026-07-20T08:14:11.617Z" {
		t.Fatalf("started_at = %q", res.Session.StartedAt)
	}
	if res.Session.UpdatedAt != "2026-07-20T08:14:15.000Z" {
		t.Fatalf("updated_at = %q", res.Session.UpdatedAt)
	}
	if res.Session.HasCompaction {
		t.Fatal("unexpected compaction flag")
	}
	if res.NewOffset != size {
		t.Fatalf("new offset = %d, want %d", res.NewOffset, size)
	}
	if res.Session.StepCount != len(res.Events) {
		t.Fatalf("step count = %d, events = %d", res.Session.StepCount, len(res.Events))
	}

	got := codexEventKeys(res.Events)
	want := []string{
		"user/user_message",
		"assistant/assistant_message",
		"assistant/custom_tool_call",
		"tool/custom_tool_call_output",
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("events = %v, want %v", got, want)
	}

	call := res.Events[2]
	if call.ToolNames != "exec" {
		t.Fatalf("tool names = %q", call.ToolNames)
	}
	if call.Model != "gpt-5.6-sol" {
		t.Fatalf("tool call model = %q", call.Model)
	}
	if !strings.Contains(call.TextClean, "exec_command") {
		t.Fatalf("tool call text = %q", call.TextClean)
	}
	if !strings.Contains(call.FilesTouched, "/home/user/echat") {
		t.Fatalf("tool call files = %q", call.FilesTouched)
	}

	output := res.Events[3]
	if output.ToolNames != "exec" {
		t.Fatalf("output tool names = %q", output.ToolNames)
	}
	if !strings.Contains(output.TextClean, "src/parser.go") {
		t.Fatalf("output text = %q", output.TextClean)
	}
	if output.ErrorText != "" {
		t.Fatalf("unexpected output error = %q", output.ErrorText)
	}

	// Byte offsets must point at complete lines that can be re-read verbatim.
	for _, ev := range res.Events {
		raw, truncated, err := ReadRawLine(path, ev.ByteOffset, ev.ByteLen, 0)
		if err != nil || truncated {
			t.Fatalf("read raw line: %v truncated=%v", err, truncated)
		}
		if !strings.HasPrefix(raw, "{") {
			t.Fatalf("raw line at %d = %q", ev.ByteOffset, raw)
		}
	}
}

func TestCodexParserGenB(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rollout-2026-11-13T20-08-29-"+codexGenBSessionID+".jsonl")

	records := []map[string]any{
		codexRecOrd("2026-11-13T15:08:30.041Z", 0, "session_meta", map[string]any{
			"session_id":   codexGenBSessionID,
			"id":           codexGenBSessionID,
			"cwd":          "/home/user/echat",
			"originator":   "T3 Code",
			"cli_version":  "0.167.1",
			"source":       "vscode",
			"history_mode": "paginated",
		}),
		codexRecOrd("2026-11-13T15:08:30.100Z", 1, "event_msg", map[string]any{"type": "task_started"}),
		codexRecOrd("2026-11-13T15:08:30.200Z", 2, "response_item", map[string]any{
			"type": "additional_tools",
			"role": "developer",
			"tools": []map[string]any{
				{"type": "custom", "name": "exec", "description": strings.Repeat("tool catalog noise ", 200)},
			},
		}),
		codexRecOrd("2026-11-13T15:08:30.300Z", 3, "response_item", codexMsg("developer", "<t3_code_orchestration>noise</t3_code_orchestration>")),
		codexRecOrd("2026-11-13T15:08:30.400Z", 4, "response_item", codexMsg("user",
			"# AGENTS.md instructions for /home/user/echat\n\n<INSTRUCTIONS>\nProject rules\n</INSTRUCTIONS>")),
		codexRecOrd("2026-11-13T15:08:30.500Z", 5, "response_item", codexMsg("user", "<recommended_plugins>\n- Atlassian Rovo\n</recommended_plugins>")),
		codexRecOrd("2026-11-13T15:08:30.600Z", 6, "response_item", codexMsg("user", "<skill>\n<name>code-review</name>\n<path>/home/user/.agents/skills/code-review/SKILL.md</path>\n---\nbody\n</skill>")),
		codexRecOrd("2026-11-13T15:08:30.700Z", 7, "response_item", codexMsg("user",
			"[T3 Code: the agent in T3 thread \"mcp:test\" sent this message, not the user.]\n\nAct as the review sub-agent for this task.")),
		codexRecOrd("2026-11-13T15:08:31.000Z", 8, "turn_context", map[string]any{"model": "gpt-6.1-sol"}),
		codexRecOrd("2026-11-13T15:08:31.100Z", 9, "response_item", codexAssistantMsg("Начинаю ревью.")),
		codexRecOrd("2026-11-13T15:08:31.200Z", 10, "event_msg", map[string]any{
			"type": "item_completed",
			"item": map[string]any{
				"type":    "AgentMessage",
				"content": []map[string]any{{"type": "Text", "text": "Начинаю ревью."}},
			},
		}),
		codexRecOrd("2026-11-13T15:08:31.300Z", 11, "response_item", map[string]any{
			"type": "reasoning",
			"summary": []map[string]any{
				{"type": "summary_text", "text": "**Planning review**"},
			},
			"encrypted_content": strings.Repeat("gAAAAA", 100),
		}),
		codexRecOrd("2026-11-13T15:08:31.400Z", 12, "token_usage_record", map[string]any{
			"turn_token_usage": map[string]any{"input_tokens": 1},
		}),
		codexRecOrd("2026-11-13T15:08:32.000Z", 13, "response_item", map[string]any{
			"type":    "custom_tool_call",
			"call_id": "call_ok",
			"name":    "exec",
			"input":   "text(await tools.exec_command({cmd:\"rtk git status\",\"workdir\":\"/home/user/echat\"}));",
		}),
		codexRecOrd("2026-11-13T15:08:32.100Z", 14, "response_item", map[string]any{
			"type":    "custom_tool_call_output",
			"call_id": "call_ok",
			"output":  []map[string]any{{"type": "input_text", "text": "{\"exit_code\":0,\"output\":\" M src/a.ts\"}"}},
		}),
		codexRecOrd("2026-11-13T15:08:33.000Z", 15, "event_msg", map[string]any{
			"type":    "context_compacted",
			"message": "Conversation compacted into a summary.",
		}),
		codexRecOrd("2026-11-13T15:08:34.000Z", 16, "event_msg", map[string]any{
			"type": "task_complete",
			"error": map[string]any{
				"message":          "You've hit your usage limit.",
				"codex_error_info": "usage_limit_exceeded",
			},
		}),
		codexRecOrd("2026-11-13T15:08:35.000Z", 17, "event_msg", map[string]any{
			"type":   "turn_aborted",
			"reason": "interrupted",
		}),
		codexRecOrd("2026-11-13T15:08:36.000Z", 18, "response_item", map[string]any{
			"type":      "function_call",
			"name":      "exec_command",
			"call_id":   "call_fail",
			"arguments": "{\"cmd\":\"rtk npm run build\",\"workdir\":\"/home/user/echat\"}",
		}),
		codexRecOrd("2026-11-13T15:08:37.000Z", 19, "response_item", map[string]any{
			"type":    "function_call_output",
			"call_id": "call_fail",
			"output":  "Chunk ID: abc\nProcess exited with code 2\nOutput:\nsrc/broken.ts(3,1): error TS1005",
		}),
	}
	size := codexWriteJSONL(t, path, records)

	res, err := NewCodexParser().Parse(SourceFile{
		TranscriptPath: path,
		TitleHint:      "Объяснить тройной вызов useEffect",
		Size:           size,
	}, ParseOptions{})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}

	if res.Session.SessionID != codexGenBSessionID {
		t.Fatalf("session id = %q", res.Session.SessionID)
	}
	if res.Session.Title != "Объяснить тройной вызов useEffect" {
		t.Fatalf("title hint not respected: %q", res.Session.Title)
	}
	if res.Session.Preview != "Act as the review sub-agent for this task." {
		t.Fatalf("preview = %q", res.Session.Preview)
	}
	if !res.Session.HasCompaction {
		t.Fatal("compaction flag not set")
	}

	got := codexEventKeys(res.Events)
	want := []string{
		"user/user_message",
		"assistant/assistant_message",
		"assistant/custom_tool_call",
		"tool/custom_tool_call_output",
		"compaction/compacted",
		"error/task_complete",
		"error/turn_aborted",
		"assistant/function_call",
		"tool/function_call_output",
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("events = %v, want %v", got, want)
	}

	taskComplete := res.Events[5]
	if !strings.Contains(taskComplete.ErrorText, "usage limit") {
		t.Fatalf("task_complete error = %q", taskComplete.ErrorText)
	}
	if !strings.Contains(taskComplete.ErrorText, "usage_limit_exceeded") {
		t.Fatalf("task_complete error code missing: %q", taskComplete.ErrorText)
	}
	if res.Events[6].ErrorText != "interrupted" {
		t.Fatalf("turn_aborted error = %q", res.Events[6].ErrorText)
	}
	failed := res.Events[8]
	if failed.ToolNames != "exec_command" {
		t.Fatalf("function_call_output tool names = %q", failed.ToolNames)
	}
	if failed.ErrorText != "exit code 2" {
		t.Fatalf("function_call_output error = %q", failed.ErrorText)
	}
	if res.Events[7].ToolNames != "exec_command" {
		t.Fatalf("function_call tool names = %q", res.Events[7].ToolNames)
	}
	if !strings.Contains(res.Events[7].TextClean, "npm run build") {
		t.Fatalf("function_call text = %q", res.Events[7].TextClean)
	}
}

func TestCodexParserSubagentHistoryStart(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rollout-2026-11-13T15-57-18-"+codexGenASessionID+".jsonl")

	records := []map[string]any{
		codexRecOrd("2026-11-13T10:57:18.586Z", 0, "session_meta", map[string]any{
			"session_id":                     codexParentID,
			"id":                             codexGenASessionID,
			"forked_from_id":                 codexParentID,
			"parent_thread_id":               codexParentID,
			"cwd":                            "/home/user/echat",
			"source":                         map[string]any{"subagent": map[string]any{"thread_spawn": map[string]any{"parent_thread_id": codexParentID, "depth": 1, "agent_path": "/root/review"}}},
			"thread_source":                  "subagent",
			"subagent_history_start_ordinal": 3,
		}),
		// Copy of the parent meta and parent history below the boundary.
		codexRecOrd("2026-11-13T10:56:48.365Z", 1, "session_meta", map[string]any{
			"session_id": codexParentID,
			"id":         codexParentID,
			"cwd":        "/home/user/echat",
			"source":     "vscode",
		}),
		codexRecOrd("2026-11-13T10:56:50.000Z", 2, "response_item", codexMsg("user", "Родительская задача про парсер")),
		codexRecOrd("2026-11-13T10:57:19.000Z", 3, "response_item", codexMsg("user", "Собственная задача субагента")),
		codexRecOrd("2026-11-13T10:57:20.000Z", 4, "turn_context", map[string]any{"model": "gpt-6.1-sol"}),
	}
	size := codexWriteJSONL(t, path, records)

	res, err := NewCodexParser().Parse(SourceFile{TranscriptPath: path, Size: size}, ParseOptions{})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}

	if res.Session.SessionID != codexGenASessionID {
		t.Fatalf("session id = %q, want own payload.id", res.Session.SessionID)
	}
	if res.Session.ParentSessionID != codexParentID {
		t.Fatalf("parent id = %q", res.Session.ParentSessionID)
	}
	if res.Session.StartedAt != "2026-11-13T10:57:18.586Z" {
		t.Fatalf("started_at includes copied history: %q", res.Session.StartedAt)
	}
	if res.Session.Workspace != "/home/user/echat" {
		t.Fatalf("workspace = %q", res.Session.Workspace)
	}
	if len(res.Events) != 1 {
		t.Fatalf("events = %d, want 1 (copied parent prefix skipped)", len(res.Events))
	}
	if res.Events[0].TextClean != "Собственная задача субагента" {
		t.Fatalf("event text = %q", res.Events[0].TextClean)
	}
	if res.Events[0].ByteOffset == 0 {
		t.Fatal("byte offset not set")
	}
}

func TestCodexParserApplyPatchAndOutputs(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rollout-2026-11-14T10-00-00-"+codexGenASessionID+".jsonl")

	patch := "*** Begin Patch\n" +
		"*** Update File: /home/user/echat/src/parser/parser.go\n@@\n-old\n+new\n" +
		"*** Add File: /home/user/echat/src/parser/codex.go\n+package parser\n" +
		"*** Delete File: /home/user/echat/tmp/old.go\n" +
		"*** End Patch"

	records := []map[string]any{
		codexRec("2026-11-14T10:00:00.000Z", "session_meta", map[string]any{
			"id":  codexGenASessionID,
			"cwd": "file:///home/user/echat",
		}),
		codexRec("2026-11-14T10:00:01.000Z", "response_item", map[string]any{
			"type":    "custom_tool_call",
			"call_id": "call_patch",
			"name":    "apply_patch",
			"input":   patch,
		}),
		codexRec("2026-11-14T10:00:02.000Z", "response_item", map[string]any{
			"type":    "custom_tool_call_output",
			"call_id": "call_patch",
			"output":  "Success. Updated the following files:\nM /home/user/echat/src/parser/parser.go",
		}),
		codexRec("2026-11-14T10:00:03.000Z", "response_item", map[string]any{
			"type":    "function_call_output",
			"call_id": "call_unknown",
			"output":  map[string]any{"text": "object shaped output /home/user/echat/src/parser/codex.go"},
		}),
		codexRec("2026-11-14T10:00:04.000Z", "response_item", map[string]any{
			"type":    "custom_tool_call_output",
			"call_id": "call_second",
			"output":  []map[string]any{{"type": "input_text", "text": "{\"exit_code\":1,\"output\":\"boom\"}"}},
		}),
	}
	size := codexWriteJSONL(t, path, records)

	res, err := NewCodexParser().Parse(SourceFile{
		TranscriptPath: path,
		SessionID:      "fallback-hint",
		Size:           size,
	}, ParseOptions{})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}

	if res.Session.SessionID != codexGenASessionID {
		t.Fatalf("session id = %q", res.Session.SessionID)
	}
	if res.Session.Workspace != "/home/user/echat" {
		t.Fatalf("file:// workspace not normalized: %q", res.Session.Workspace)
	}
	if len(res.Events) != 4 {
		t.Fatalf("events = %d, want 4", len(res.Events))
	}

	call := res.Events[0]
	if call.ToolNames != "apply_patch" {
		t.Fatalf("tool names = %q", call.ToolNames)
	}
	for _, want := range []string{
		"/home/user/echat/src/parser/parser.go",
		"/home/user/echat/src/parser/codex.go",
		"/home/user/echat/tmp/old.go",
	} {
		if !strings.Contains(call.FilesTouched, want) {
			t.Fatalf("files touched = %q, missing %q", call.FilesTouched, want)
		}
	}

	if res.Events[2].TextClean != "object shaped output /home/user/echat/src/parser/codex.go" {
		t.Fatalf("object output text = %q", res.Events[2].TextClean)
	}
	if res.Events[3].ErrorText != "exit code 1" {
		t.Fatalf("exit code error = %q", res.Events[3].ErrorText)
	}
}

func TestCodexParserIncremental(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rollout-2026-11-14T11-00-00-"+codexGenBSessionID+".jsonl")

	first := []map[string]any{
		codexRecOrd("2026-11-14T11:00:00.000Z", 0, "session_meta", map[string]any{
			"id":     codexGenBSessionID,
			"cwd":    "/home/user/echat",
			"source": "vscode",
		}),
		codexRecOrd("2026-11-14T11:00:01.000Z", 1, "response_item", codexMsg("user", "Первое сообщение")),
	}
	size := codexWriteJSONL(t, path, first)

	parser := NewCodexParser()
	res, err := parser.Parse(SourceFile{TranscriptPath: path, Size: size}, ParseOptions{})
	if err != nil {
		t.Fatalf("first parse: %v", err)
	}
	if len(res.Events) != 1 || res.Events[0].StepIndex != 0 {
		t.Fatalf("first parse events = %+v", res.Events)
	}
	if res.NewOffset != size || res.Session.StepCount != 1 {
		t.Fatalf("first parse offset=%d step=%d", res.NewOffset, res.Session.StepCount)
	}

	appended := []map[string]any{
		codexRecOrd("2026-11-14T11:00:02.000Z", 2, "turn_context", map[string]any{"model": "gpt-6.1-sol"}),
		codexRecOrd("2026-11-14T11:00:03.000Z", 3, "response_item", codexAssistantMsg("Второе сообщение")),
	}
	finalSize := codexAppendJSONL(t, path, appended)

	res2, err := parser.Parse(SourceFile{TranscriptPath: path, Size: finalSize}, ParseOptions{
		StartOffset: res.NewOffset,
		StartStep:   res.Session.StepCount,
	})
	if err != nil {
		t.Fatalf("second parse: %v", err)
	}
	if len(res2.Events) != 1 {
		t.Fatalf("second parse events = %d, want 1", len(res2.Events))
	}
	ev := res2.Events[0]
	if ev.StepIndex != 1 || ev.EventType != "assistant_message" {
		t.Fatalf("second parse event = %+v", ev)
	}
	if ev.Model != "gpt-6.1-sol" {
		t.Fatalf("second parse model = %q", ev.Model)
	}
	if ev.ByteOffset < res.NewOffset {
		t.Fatalf("second parse offset = %d, want >= %d", ev.ByteOffset, res.NewOffset)
	}
	if res2.NewOffset != finalSize || res2.Session.StepCount != 2 {
		t.Fatalf("second parse offset=%d step=%d", res2.NewOffset, res2.Session.StepCount)
	}
	if res2.Session.SessionID != codexGenBSessionID {
		t.Fatalf("second parse session id = %q", res2.Session.SessionID)
	}
}

func TestCodexParserMalformedAndHugeLines(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rollout-2026-11-14T12-00-00-"+codexGenBSessionID+".jsonl")

	huge := strings.Repeat("H", 7*1024*1024+1024)
	records := []map[string]any{
		codexRecOrd("2026-11-14T12:00:00.000Z", 0, "session_meta", map[string]any{
			"id":  codexGenBSessionID,
			"cwd": "/home/user/echat",
		}),
		codexRecOrd("2026-11-14T12:00:01.000Z", 1, "response_item", map[string]any{
			"type":    "custom_tool_call",
			"call_id": "call_huge",
			"name":    "exec",
			"input":   "text(await tools.exec_command({cmd:\"rtk cat huge.txt\"}));",
		}),
		codexRecOrd("2026-11-14T12:00:02.000Z", 2, "response_item", map[string]any{
			"type":    "custom_tool_call_output",
			"call_id": "call_huge",
			"output":  []map[string]any{{"type": "input_text", "text": huge}},
		}),
		codexRecOrd("2026-11-14T12:00:03.000Z", 3, "response_item", codexAssistantMsg("Готово.")),
	}

	var buf strings.Builder
	for _, rec := range records {
		raw, err := json.Marshal(rec)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		buf.Write(raw)
		buf.WriteByte('\n')
	}
	// A corrupted write must be skipped without losing the rest of the file.
	buf.WriteString("{not valid json\n")
	size := int64(buf.Len())
	if err := os.WriteFile(path, []byte(buf.String()), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	res, err := NewCodexParser().Parse(SourceFile{TranscriptPath: path, Size: size}, ParseOptions{})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(res.Events) != 3 {
		t.Fatalf("events = %d, want 3", len(res.Events))
	}
	hugeEvent := res.Events[1]
	if len(hugeEvent.TextClean) > MaxToolOutputBytes+200 {
		t.Fatalf("huge output not truncated: %d bytes", len(hugeEvent.TextClean))
	}
	if !strings.Contains(hugeEvent.TextClean, "truncated") {
		t.Fatalf("huge output has no truncation marker")
	}
	if res.NewOffset != size {
		t.Fatalf("offset = %d, want %d", res.NewOffset, size)
	}
}

func TestCodexParserSkipsOnlyBoilerplateUsers(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rollout-2026-11-14T13-00-00-"+codexGenASessionID+".jsonl")

	records := []map[string]any{
		codexRec("2026-11-14T13:00:00.000Z", "session_meta", map[string]any{
			"id":  codexGenASessionID,
			"cwd": "/home/user/echat",
		}),
		codexRec("2026-11-14T13:00:01.000Z", "response_item", codexMsg("user",
			"<environment_context>\n<current_date>2026-11-14</current_date>\n</environment_context>")),
		codexRec("2026-11-14T13:00:02.000Z", "response_item", codexMsg("user",
			"# AGENTS.md instructions for /home/user/echat\n\n<INSTRUCTIONS>\nrules\n</INSTRUCTIONS>")),
		codexRec("2026-11-14T13:00:03.000Z", "response_item", codexMsg("user",
			"<recommended_plugins>\n- Notion\n</recommended_plugins>")),
		codexRec("2026-11-14T13:00:04.000Z", "response_item", codexMsg("user",
			"<skill>\n<name>tdd</name>\n<path>/home/user/.agents/skills/tdd/SKILL.md</path>\n---\nbody\n</skill>")),
		// Gen A writes plugins, the AGENTS.md heading without a path and the
		// environment block into a single user message.
		codexRec("2026-11-14T13:00:05.000Z", "response_item", codexMsg("user",
			"<recommended_plugins>\n- Notion\n</recommended_plugins># AGENTS.md instructions\n\n<INSTRUCTIONS>\nrules\n</INSTRUCTIONS><environment_context>\n<cwd>/home/user/echat</cwd>\n</environment_context>")),
		codexRec("2026-11-14T13:00:06.000Z", "response_item", codexMsg("user",
			"[Historical user; user_message; thread=abc; status=completed]\nРеальная историческая реплика")),
	}
	size := codexWriteJSONL(t, path, records)

	res, err := NewCodexParser().Parse(SourceFile{TranscriptPath: path, Size: size}, ParseOptions{})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(res.Events) != 1 {
		t.Fatalf("events = %d, want only the historical user text: %+v", len(res.Events), codexEventKeys(res.Events))
	}
	if res.Events[0].TextClean != "Реальная историческая реплика" {
		t.Fatalf("historical text = %q", res.Events[0].TextClean)
	}
	if res.Session.Preview != "Реальная историческая реплика" {
		t.Fatalf("preview = %q", res.Session.Preview)
	}
}

func TestCodexParserCompactedTopLevel(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rollout-2026-11-14T14-00-00-"+codexGenASessionID+".jsonl")

	records := []map[string]any{
		codexRec("2026-11-14T14:00:00.000Z", "session_meta", map[string]any{
			"id":  codexGenASessionID,
			"cwd": "/home/user/echat",
		}),
		codexRec("2026-11-14T14:00:01.000Z", "compacted", map[string]any{
			"message": "Conversation summary of everything before.",
		}),
		codexRec("2026-11-14T14:00:02.000Z", "response_item", map[string]any{
			"type":    "message",
			"role":    "system",
			"content": []map[string]any{{"type": "text", "text": "system noise"}},
		}),
	}
	size := codexWriteJSONL(t, path, records)

	res, err := NewCodexParser().Parse(SourceFile{TranscriptPath: path, Size: size}, ParseOptions{})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if !res.Session.HasCompaction {
		t.Fatal("compaction flag not set")
	}
	if len(res.Events) != 1 || res.Events[0].Source != "compaction" || res.Events[0].EventType != "compacted" {
		t.Fatalf("events = %+v", res.Events)
	}
	if !strings.Contains(res.Events[0].TextClean, "Conversation summary") {
		t.Fatalf("compaction text = %q", res.Events[0].TextClean)
	}
}

func TestCodexLoadCodexTitles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session_index.jsonl")
	records := []map[string]any{
		{"id": codexGenASessionID, "thread_name": "Объяснить тройной вызов useEffect", "updated_at": "2026-03-06T05:19:32.247798Z"},
		{"id": codexGenBSessionID, "thread_name": "Разобраться с открытием чата", "updated_at": "2026-03-10T05:46:59.547723396Z"},
		{"id": "   ", "thread_name": "no id"},
		{"id": "no-name-id", "thread_name": ""},
	}
	codexWriteJSONL(t, path, records)
	if err := os.WriteFile(path, append(codexMustReadFile(t, path), []byte("{broken\n")...), 0o644); err != nil {
		t.Fatalf("append broken line: %v", err)
	}

	titles := LoadCodexTitles(path)
	if len(titles) != 2 {
		t.Fatalf("titles = %v", titles)
	}
	if titles[codexGenASessionID] != "Объяснить тройной вызов useEffect" {
		t.Fatalf("title = %q", titles[codexGenASessionID])
	}
	if titles[codexGenBSessionID] != "Разобраться с открытием чата" {
		t.Fatalf("title = %q", titles[codexGenBSessionID])
	}

	missing := LoadCodexTitles(filepath.Join(dir, "missing.jsonl"))
	if missing == nil || len(missing) != 0 {
		t.Fatalf("missing index = %v, want empty map", missing)
	}
}

func TestCodexParserSessionIDFromPathFallback(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rollout-2026-11-14T15-00-00-"+codexGenASessionID+".jsonl")
	size := codexWriteJSONL(t, path, []map[string]any{
		codexRec("2026-11-14T15:00:00.000Z", "response_item", codexMsg("user", "Без метаданных")),
	})

	res, err := NewCodexParser().Parse(SourceFile{TranscriptPath: path, Size: size}, ParseOptions{})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if res.Session.SessionID != codexGenASessionID {
		t.Fatalf("session id = %q", res.Session.SessionID)
	}
	if res.Session.Workspace != "" {
		t.Fatalf("workspace = %q, want empty", res.Session.Workspace)
	}
}

func codexMustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}
