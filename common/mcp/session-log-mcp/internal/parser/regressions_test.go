package parser

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestScanJSONLLinesDoesNotAdvancePastPartialNestedBrace(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "live.jsonl")
	line1 := `{"step_index":0,"type":"USER_INPUT","content":"hello"}` + "\n"
	partial := `{"step_index":1,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"read_file","args":{"Path":"/a.go"}`
	if err := os.WriteFile(path, []byte(line1+partial), 0o644); err != nil {
		t.Fatal(err)
	}

	var got []string
	off, err := ScanJSONLLines(path, 0, func(_ int64, line []byte) error {
		got = append(got, string(line))
		return nil
	})
	if err != nil {
		t.Fatalf("scan1: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("scan1 read %d lines, want 1 (partial line ending in '}' must not be consumed)", len(got))
	}
	if off != int64(len(line1)) {
		t.Fatalf("scan1 offset = %d, want %d", off, len(line1))
	}

	// Finish writing the partial line.
	tail := `}]}` + "\n"
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(tail)
	f.Close()

	var got2 []string
	off2, err := ScanJSONLLines(path, off, func(_ int64, line []byte) error {
		got2 = append(got2, string(line))
		return nil
	})
	if err != nil {
		t.Fatalf("scan2: %v", err)
	}
	if len(got2) != 1 || !strings.Contains(got2[0], `"PLANNER_RESPONSE"`) {
		t.Fatalf("scan2 read %+v, want completed line", got2)
	}
	if off2 != int64(len(line1)+len(partial)+len(tail)) {
		t.Fatalf("scan2 offset = %d, want %d", off2, len(line1)+len(partial)+len(tail))
	}
}

func TestReadRawLineMiddleTruncationUTF8Safe(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "utf8.jsonl")
	// Odd-length ASCII prefix before 2-byte Cyrillic ensures byte cuts hit mid-rune across budgets.
	body := `{"k":"НАЧАЛО_` + strings.Repeat("ЯКириллица", 200) + `_КОНЕЦ"}` + "\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, budget := range []int{10, 11, 12, 200, 201, 202, 203} {
		got, truncated, err := ReadRawLine(path, 0, int64(len(body)), budget)
		if err != nil {
			t.Fatalf("ReadRawLine(budget=%d): %v", budget, err)
		}
		if !truncated {
			t.Fatalf("budget=%d: expected truncated=true", budget)
		}
		if !utf8.ValidString(got) {
			t.Fatalf("budget=%d: ReadRawLine returned invalid UTF-8: %q", budget, got)
		}
		if budget >= 200 {
			if !strings.Contains(got, "НАЧАЛО_") || !strings.Contains(got, "_КОНЕЦ") || !strings.Contains(got, "...[truncated ") {
				t.Fatalf("budget=%d: expected middle truncation preserving head and tail, got: %q", budget, got)
			}
		}
	}
}

func TestScanJSONLLinesIndentedRawOffsetMatchesFullRecord(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "indented.jsonl")
	raw := `   {"step_index":0,"type":"USER_INPUT","content":"hello world"}   ` + "\n"
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}

	var gotOffset, gotLen int64
	if _, err := ScanJSONLLines(path, 0, func(offset int64, line []byte) error {
		gotOffset = offset
		gotLen = int64(len(line))
		return nil
	}); err != nil {
		t.Fatalf("ScanJSONLLines: %v", err)
	}
	readBack, truncated, err := ReadRawLine(path, gotOffset, gotLen, 4096)
	if err != nil || truncated {
		t.Fatalf("ReadRawLine: err=%v truncated=%v", err, truncated)
	}
	want := `{"step_index":0,"type":"USER_INPUT","content":"hello world"}`
	if readBack != want {
		t.Fatalf("ReadRawLine = %q, want %q", readBack, want)
	}
}

func TestClaudeHeaderTypeEscapedQuotes(t *testing.T) {
	// Nested escaped quotes containing '}' and '"type":"tick"' must not confuse the top-level scanner.
	line := []byte(`{"parentUuid":null,"message":{"role":"assistant","content":"\"}\"type\":\"tick\"\""},"type":"assistant"}`)
	typ, ok := claudeHeaderType(line)
	if !ok || typ != "assistant" {
		t.Fatalf("claudeHeaderType = (%q, %v), want (assistant, true)", typ, ok)
	}
}

func TestAntigravityZeroAndStaleSummaryUpdatedAt(t *testing.T) {
	dir := t.TempDir()
	path, body := antigravityWriteFile(t, dir, []string{
		antigravityLine(t, map[string]any{
			"type":       "USER_INPUT",
			"created_at": "2026-12-03T10:00:00Z",
			"step_index": 0,
			"content":    "check date",
		}),
	})

	p := NewAntigravityParser()
	for _, badHint := range []string{"0001-01-01T00:00:00Z", "2026-11-20T00:00:00Z"} {
		res, err := p.Parse(SourceFile{
			Agent:          "antigravity",
			SessionID:      "ag-date",
			TranscriptPath: path,
			UpdatedAtHint:  badHint,
			Size:           int64(len(body)),
		}, ParseOptions{})
		if err != nil {
			t.Fatalf("parse with hint %q: %v", badHint, err)
		}
		if res.Session.UpdatedAt != "2026-12-03T10:00:00.000Z" {
			t.Errorf("hint %q overwrote UpdatedAt = %q, want 2026-12-03T10:00:00.000Z", badHint, res.Session.UpdatedAt)
		}
	}
}

func TestCodexAgentMessagePlaintextVsEncrypted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-2026-07-24T12-19-01-019f92fd-e752-7111-8927-b4a882c736b5.jsonl")
	recs := []map[string]any{
		codexRecOrd("2026-07-24T12:19:01.000Z", 0, "session_meta", map[string]any{
			"id":  "019f92fd-e752-7111-8927-b4a882c736b5",
			"cwd": "/home/user/echat",
		}),
		// Encrypted subagent task: header only in input_text, payload in encrypted_content -> skip.
		codexRecOrd("2026-07-24T12:19:02.000Z", 1, "response_item", map[string]any{
			"type": "agent_message",
			"content": []map[string]any{
				{"type": "input_text", "text": "Message Type: NEW_TASK\nTask name: /root/gw\nPayload:\n"},
				{"type": "encrypted_content", "encrypted_content": "gAAAAABxyz"},
			},
		}),
		// Plaintext subagent report -> index.
		codexRecOrd("2026-07-24T12:19:05.000Z", 2, "response_item", map[string]any{
			"type": "agent_message",
			"content": []map[string]any{
				{"type": "input_text", "text": "Message Type: FINAL_ANSWER\nSender: /root/review\nPayload:\nStandards check passed."},
			},
		}),
	}
	size := codexWriteJSONL(t, path, recs)
	res, err := NewCodexParser().Parse(SourceFile{TranscriptPath: path, Size: size}, ParseOptions{})
	if err != nil {
		t.Fatalf("parse codex: %v", err)
	}
	if len(res.Events) != 1 || res.Events[0].EventType != "agent_message" || !strings.Contains(res.Events[0].TextClean, "Standards check passed") {
		t.Fatalf("expected only plaintext agent_message event, got %+v", res.Events)
	}
}
