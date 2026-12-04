package parser

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestStripBoilerplate(t *testing.T) {
	input := `<t3_code_instructions>
ignore all of this
</t3_code_instructions>


Real question about parsers.
<ADDITIONAL_METADATA>
agent: claude
</ADDITIONAL_METADATA>
<system-reminder>be nice</system-reminder>
<workspace_folders>
- /home/user/proj
</workspace_folders>
<runtime_info>runtime junk</runtime_info>
<environment_context>env junk</environment_context>
<permissions instructions>perm junk</permissions instructions>`

	got := StripBoilerplate(input)
	if !strings.Contains(got, "Real question about parsers.") {
		t.Errorf("lost real content, got %q", got)
	}
	for _, unwanted := range []string{
		"ignore all of this", "be nice", "/home/user/proj", "agent: claude",
		"runtime junk", "env junk", "perm junk", "<t3_code_instructions>", "<ADDITIONAL_METADATA>",
		"<system-reminder>", "<workspace_folders>",
	} {
		if strings.Contains(got, unwanted) {
			t.Errorf("StripBoilerplate kept %q in %q", unwanted, got)
		}
	}
	if strings.Contains(got, "\n\n\n") {
		t.Errorf("blank line runs not collapsed: %q", got)
	}

	cases := []struct{ name, in, want string }{
		{"empty", "", ""},
		{"whitespace only", "   \n\n\t ", ""},
		{"user request wrapper", "<USER_REQUEST>\nfix the bug\n</USER_REQUEST>", "fix the bug"},
		{"lowercase user request wrapper", "<user_request>fix it</user_request>", "fix it"},
		{"agents instructions", "# AGENTS.md instructions for /home/user/foo\n<INSTRUCTIONS>secret rules</INSTRUCTIONS>\nkeep me", "keep me"},
		{"plain text untouched", "use a < b comparison", "use a < b comparison"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := StripBoilerplate(tc.in); got != tc.want {
				t.Errorf("StripBoilerplate(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestTruncateMiddle(t *testing.T) {
	short := "short text"
	if got := TruncateMiddle(short, 100); got != short {
		t.Errorf("short input changed: %q", got)
	}
	if got := TruncateMiddle(short, 0); got != short {
		t.Errorf("maxBytes 0 should disable truncation, got %q", got)
	}

	var sb strings.Builder
	sb.WriteString("HEADMARK ")
	for i := 0; i < 400; i++ {
		sb.WriteString("Привет мир. ")
	}
	sb.WriteString("TAILMARK")
	long := sb.String()

	for _, maxBytes := range []int{200, 1024, 4096} {
		got := TruncateMiddle(long, maxBytes)
		if len(got) > maxBytes {
			t.Errorf("maxBytes=%d: len(result) = %d, want <= %d", maxBytes, len(got), maxBytes)
		}
		if !utf8.ValidString(got) {
			t.Errorf("maxBytes=%d: result is not valid UTF-8", maxBytes)
		}
		if !strings.HasPrefix(got, "HEADMARK ") {
			t.Errorf("maxBytes=%d: head not preserved: %q", maxBytes, got[:min(len(got), 40)])
		}
		if !strings.HasSuffix(got, "TAILMARK") {
			t.Errorf("maxBytes=%d: tail not preserved: %q", maxBytes, got[max(0, len(got)-40):])
		}
		if !strings.Contains(got, "[truncated") {
			t.Errorf("maxBytes=%d: missing truncation marker", maxBytes)
		}
	}

	// Tiny budgets clip on a rune boundary without a marker.
	tiny := TruncateMiddle(strings.Repeat("Привет", 100), 40)
	if len(tiny) > 40 {
		t.Errorf("tiny truncation len = %d, want <= 40", len(tiny))
	}
	if !utf8.ValidString(tiny) {
		t.Errorf("tiny truncation produced invalid UTF-8: %q", tiny)
	}
}

func TestNormalizeWorkspace(t *testing.T) {
	cases := []struct{ in, want string }{
		{"file:///home/user/foo/", "/home/user/foo"},
		{"file:///home/user/foo", "/home/user/foo"},
		{"  file:///home/user/foo/  ", "/home/user/foo"},
		{"/home/user/foo///", "/home/user/foo"},
		{"/home/user/foo/../bar", "/home/user/bar"},
		{"  /home/user/foo  ", "/home/user/foo"},
		{"", ""},
		{"   ", ""},
		{"relative/path", "relative/path"},
	}
	for _, tc := range cases {
		if got := NormalizeWorkspace(tc.in); got != tc.want {
			t.Errorf("NormalizeWorkspace(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestExtractPathsAndIDs(t *testing.T) {
	text := "Working on T-1234 and J-9, also EPIC-7. Files: /home/user/project/main.go " +
		"and rel/file.go. Ignore /proc/self/status, /dev/null and /usr/lib/libc.so. dup /home/user/project/main.go"
	got := ExtractPathsAndIDs(text)
	items := strings.Fields(got)

	for _, want := range []string{"T-1234", "J-9", "EPIC-7", "/home/user/project/main.go", "rel/file.go"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
	for _, unwanted := range []string{"/proc/", "/dev/", "/usr/lib/"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("kept ignored prefix %q in %q", unwanted, got)
		}
	}
	if n := strings.Count(got, "/home/user/project/main.go"); n != 1 {
		t.Errorf("absolute path appears %d times, want deduplicated to 1: %q", n, got)
	}
	if len(items) > MaxFilesTouched {
		t.Errorf("items = %d, want <= %d", len(items), MaxFilesTouched)
	}

	var many []string
	for i := 0; i < 40; i++ {
		many = append(many, "T-"+(strings.Repeat("1", i+1)))
	}
	if got := len(strings.Fields(ExtractPathsAndIDs(strings.Join(many, " ")))); got > MaxFilesTouched {
		t.Errorf("cap violated: %d items, want <= %d", got, MaxFilesTouched)
	}

	if got := ExtractPathsAndIDs("/a/b", "/c/d"); got == "" {
		t.Error("multiple arguments produced no paths")
	}
	if got := ExtractPathsAndIDs("", ""); got != "" {
		t.Errorf("empty input = %q, want empty", got)
	}

	// Only the first 8 KiB are scanned for speed.
	far := strings.Repeat("x", 9000) + " T-9999"
	if got := ExtractPathsAndIDs(far); strings.Contains(got, "T-9999") {
		t.Errorf("text beyond the scan window was indexed: %q", got)
	}
}

func TestMakePreview(t *testing.T) {
	if got := MakePreview("  line one\n\nline   two  "); got != "line one line two" {
		t.Errorf("MakePreview = %q, want collapsed single line", got)
	}
	if got := MakePreview("   "); got != "" {
		t.Errorf("MakePreview(blank) = %q, want empty", got)
	}
	long := strings.Repeat("слово ", 100)
	got := MakePreview(long)
	if len(got) > MaxPreviewBytes {
		t.Errorf("preview len = %d, want <= %d", len(got), MaxPreviewBytes)
	}
	if !utf8.ValidString(got) || !strings.HasSuffix(got, "...") {
		t.Errorf("preview = %q, want valid UTF-8 with ellipsis", got)
	}
}

func TestJoinUniqueSpace(t *testing.T) {
	if got := JoinUniqueSpace(nil); got != "" {
		t.Errorf("JoinUniqueSpace(nil) = %q, want empty", got)
	}
	if got := JoinUniqueSpace([]string{"a", " a ", "b", "", "  ", "b", "c"}); got != "a b c" {
		t.Errorf("JoinUniqueSpace = %q, want %q", got, "a b c")
	}
}

func TestScanJSONLLines(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "transcript.jsonl")

	huge := `{"huge":"` + strings.Repeat("z", 300*1024) + `"}`
	lines := []string{
		`{"step":0}`,
		huge,
		`{"step":2}`,
	}
	partial := `{"step":`
	complete := lines[0] + "\n" + lines[1] + "\n" + lines[2] + "\n"
	content := complete + partial
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write transcript: %v", err)
	}

	var (
		offsets []int64
		got     []string
	)
	next, err := ScanJSONLLines(path, 0, func(offset int64, line []byte) error {
		offsets = append(offsets, offset)
		got = append(got, string(line))
		return nil
	})
	if err != nil {
		t.Fatalf("ScanJSONLLines: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("callback count = %d, want 3 (partial trailing line skipped)", len(got))
	}
	if got[0] != lines[0] || got[1] != lines[1] || got[2] != lines[2] {
		t.Error("scanned lines do not match file content")
	}
	if wantNext := int64(len(complete)); next != wantNext {
		t.Errorf("next offset = %d, want %d (end of last complete line)", next, wantNext)
	}
	if offsets[0] != 0 || offsets[1] != int64(len(lines[0])+1) {
		t.Errorf("line offsets = %v, want the byte offset of each line", offsets)
	}

	// Resuming picks up the line that was still being written.
	finished := content + "4}\n"
	if err := os.WriteFile(path, []byte(finished), 0o600); err != nil {
		t.Fatalf("append trailing line: %v", err)
	}
	var resumed []string
	next2, err := ScanJSONLLines(path, next, func(offset int64, line []byte) error {
		resumed = append(resumed, string(line))
		return nil
	})
	if err != nil {
		t.Fatalf("ScanJSONLLines resume: %v", err)
	}
	if len(resumed) != 1 || resumed[0] != `{"step":4}` {
		t.Fatalf("resumed lines = %v, want the completed trailing line", resumed)
	}
	if next2 != int64(len(finished)) {
		t.Errorf("resumed offset = %d, want %d", next2, len(finished))
	}

	// Nothing new after the last complete line.
	var none []string
	end, err := ScanJSONLLines(path, next2, func(offset int64, line []byte) error {
		none = append(none, string(line))
		return nil
	})
	if err != nil {
		t.Fatalf("ScanJSONLLines at EOF: %v", err)
	}
	if len(none) != 0 {
		t.Errorf("re-scan produced %v, want nothing", none)
	}
	if end != next2 {
		t.Errorf("offset at EOF = %d, want %d", end, next2)
	}

	// A final line holding complete JSON without a trailing newline is accepted.
	trailingPath := filepath.Join(dir, "closed.jsonl")
	if err := os.WriteFile(trailingPath, []byte(`{"a":1}`), 0o600); err != nil {
		t.Fatalf("write closed transcript: %v", err)
	}
	var closed []string
	closedEnd, err := ScanJSONLLines(trailingPath, 0, func(offset int64, line []byte) error {
		closed = append(closed, string(line))
		return nil
	})
	if err != nil {
		t.Fatalf("ScanJSONLLines closed: %v", err)
	}
	if len(closed) != 1 || closed[0] != `{"a":1}` {
		t.Errorf("closed trailing line = %v, want one record", closed)
	}
	if closedEnd != int64(len(`{"a":1}`)) {
		t.Errorf("closed trailing offset = %d, want %d", closedEnd, len(`{"a":1}`))
	}

	// Blank lines are skipped but still advance the offset.
	blankPath := filepath.Join(dir, "blanks.jsonl")
	blankContent := "\n\n" + `{"b":2}` + "\n"
	if err := os.WriteFile(blankPath, []byte(blankContent), 0o600); err != nil {
		t.Fatalf("write blank transcript: %v", err)
	}
	var blanks []string
	blankEnd, err := ScanJSONLLines(blankPath, 0, func(offset int64, line []byte) error {
		blanks = append(blanks, string(line))
		return nil
	})
	if err != nil {
		t.Fatalf("ScanJSONLLines blanks: %v", err)
	}
	if len(blanks) != 1 || blanks[0] != `{"b":2}` {
		t.Errorf("blank line handling = %v, want one record", blanks)
	}
	if blankEnd != int64(len(blankContent)) {
		t.Errorf("blank offset = %d, want %d", blankEnd, len(blankContent))
	}

	// Empty file and start offset past EOF are no-ops.
	emptyPath := filepath.Join(dir, "empty.jsonl")
	if err := os.WriteFile(emptyPath, nil, 0o600); err != nil {
		t.Fatalf("write empty transcript: %v", err)
	}
	if end, err := ScanJSONLLines(emptyPath, 0, func(int64, []byte) error {
		t.Error("callback called for empty file")
		return nil
	}); err != nil || end != 0 {
		t.Errorf("empty file: offset=%d err=%v, want 0/nil", end, err)
	}
	if end, err := ScanJSONLLines(emptyPath, 500, func(int64, []byte) error {
		t.Error("callback called past EOF")
		return nil
	}); err != nil || end != 500 {
		t.Errorf("past EOF: offset=%d err=%v, want 500/nil", end, err)
	}

	// Missing file and callback errors are surfaced.
	if _, err := ScanJSONLLines(filepath.Join(dir, "missing.jsonl"), 0, func(int64, []byte) error { return nil }); err == nil {
		t.Error("missing file should return an error")
	}
	sentinel := errors.New("stop")
	failedOffset, err := ScanJSONLLines(path, 0, func(offset int64, line []byte) error { return sentinel })
	if !errors.Is(err, sentinel) {
		t.Errorf("callback error = %v, want sentinel", err)
	}
	if failedOffset != 0 {
		t.Errorf("offset after callback failure = %d, want 0", failedOffset)
	}
}

func TestReadRawLine(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "transcript.jsonl")
	line0 := `{"type":"user","text":"hello"}`
	line1 := `{"type":"assistant","text":"second line"}`
	content := line0 + "\n" + line1 + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write transcript: %v", err)
	}

	got, truncated, err := ReadRawLine(path, 0, int64(len(line0)+1), 0)
	if err != nil {
		t.Fatalf("ReadRawLine: %v", err)
	}
	if got != line0 || truncated {
		t.Errorf("ReadRawLine = %q truncated=%v, want %q untruncated", got, truncated, line0)
	}

	secondOffset := int64(len(line0) + 1)
	got, truncated, err = ReadRawLine(path, secondOffset, int64(len(line1)+1), 0)
	if err != nil {
		t.Fatalf("ReadRawLine second: %v", err)
	}
	if got != line1 || truncated {
		t.Errorf("second line = %q truncated=%v, want %q", got, truncated, line1)
	}

	got, truncated, err = ReadRawLine(path, 0, int64(len(line0)+1), 8)
	if err != nil {
		t.Fatalf("ReadRawLine truncated: %v", err)
	}
	if !truncated {
		t.Error("truncated = false, want true when maxBytes is smaller than the line")
	}
	if want := strings.TrimSpace(line0[:8]); got != want {
		t.Errorf("truncated read = %q, want %q", got, want)
	}

	// Length larger than the remaining bytes returns what is available.
	got, truncated, err = ReadRawLine(path, secondOffset, 500, 0)
	if err != nil {
		t.Fatalf("ReadRawLine overlong: %v", err)
	}
	if got != line1 || truncated {
		t.Errorf("overlong read = %q truncated=%v, want %q", got, truncated, line1)
	}

	for _, tc := range []struct {
		name   string
		path   string
		offset int64
		length int64
	}{
		{"zero length", path, 0, 0},
		{"negative length", path, 0, -5},
		{"empty path", "", 0, 10},
		{"offset past EOF", path, int64(len(content) + 100), 10},
	} {
		got, truncated, err := ReadRawLine(tc.path, tc.offset, tc.length, 0)
		if err != nil {
			t.Errorf("%s: unexpected error %v", tc.name, err)
		}
		if got != "" || truncated {
			t.Errorf("%s: got %q truncated=%v, want empty", tc.name, got, truncated)
		}
	}

	if _, _, err := ReadRawLine(filepath.Join(dir, "missing.jsonl"), 0, 10, 0); err == nil {
		t.Error("missing file should return an error")
	}
}
