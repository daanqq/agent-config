package parser

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/daanqq/agent-config/common/mcp/session-log-mcp/internal/model"
)

const (
	// MaxToolOutputBytes bounds indexed tool output size (keeping head and tail).
	MaxToolOutputBytes = 4096
	// MaxEventTextBytes bounds indexed text size for a single event.
	MaxEventTextBytes = 16384
	// MaxFilesTouched caps the number of extracted paths/IDs per event.
	MaxFilesTouched = 24
	// MaxPreviewBytes bounds session preview length.
	MaxPreviewBytes = 240
	// MaxRawLineBytes is the hard server ceiling for one raw JSONL line in sessions_read.
	MaxRawLineBytes = 256 * 1024
)

// SourceFile describes a discovered transcript file and optional external metadata hints.
type SourceFile struct {
	Agent          string
	Profile        string
	SessionID      string
	TranscriptPath string
	WorkspaceHint  string
	TitleHint      string
	PreviewHint    string
	ParentHint     string
	UpdatedAtHint  string
	ArtifactPaths  []string
	MtimeNs        int64
	Size           int64
}

// ParseOptions configures full or incremental parsing from a known byte offset.
type ParseOptions struct {
	StartOffset int64
	StartStep   int
}

// ProviderParser parses session transcripts for a specific agent provider.
type ProviderParser interface {
	Agent() string
	Parse(src SourceFile, opts ParseOptions) (*model.ParseResult, error)
}

var (
	reT3Instructions   = regexp.MustCompile(`(?s)<t3_code_instructions>.*?</t3_code_instructions>`)
	reAdditionalMeta   = regexp.MustCompile(`(?s)<ADDITIONAL_METADATA>.*?</ADDITIONAL_METADATA>`)
	reRuntimeInfo      = regexp.MustCompile(`(?s)<runtime_info>.*?</runtime_info>`)
	reWorkspaceFolders = regexp.MustCompile(`(?s)<workspace_folders>.*?</workspace_folders>`)
	reSystemReminder   = regexp.MustCompile(`(?s)<system-reminder>.*?</system-reminder>`)
	reEnvironmentCtx   = regexp.MustCompile(`(?s)<environment_context>.*?</environment_context>`)
	rePermissionsInstr = regexp.MustCompile(`(?s)<permissions instructions>.*?</permissions instructions>`)
	reAgentsInstr      = regexp.MustCompile(`(?s)# AGENTS\.md instructions for [^\n]+\n<INSTRUCTIONS>.*?</INSTRUCTIONS>`)
	reUserReqOpen      = regexp.MustCompile(`(?i)</?USER_REQUEST>`)
	reMultiBlank       = regexp.MustCompile(`\n{3,}`)

	reTaskID   = regexp.MustCompile(`\b(?:T|J|EPIC|PROJECT|EUTP)-\d+\b`)
	reAbsPath  = regexp.MustCompile(`(?:/[A-Za-z0-9._@+-]+){2,}`)
	reRelFile  = regexp.MustCompile(`\b(?:[A-Za-z0-9._-]+/)+[A-Za-z0-9._-]+\.(?:go|ts|tsx|js|jsx|mjs|cjs|py|md|json|yaml|yml|toml|sql|sh|css|html|rs|java|kt)\b`)
)

// StripBoilerplate removes high-volume harness wrapper tags so FTS5 indexes real user intent.
func StripBoilerplate(s string) string {
	if s == "" {
		return ""
	}
	out := s
	out = reT3Instructions.ReplaceAllString(out, "")
	out = reAdditionalMeta.ReplaceAllString(out, "")
	out = reRuntimeInfo.ReplaceAllString(out, "")
	out = reWorkspaceFolders.ReplaceAllString(out, "")
	out = reSystemReminder.ReplaceAllString(out, "")
	out = reEnvironmentCtx.ReplaceAllString(out, "")
	out = rePermissionsInstr.ReplaceAllString(out, "")
	out = reAgentsInstr.ReplaceAllString(out, "")
	out = reUserReqOpen.ReplaceAllString(out, "")
	out = strings.TrimSpace(out)
	out = reMultiBlank.ReplaceAllString(out, "\n\n")
	return out
}

// TruncateMiddle caps s to maxBytes while preserving both start and end (useful for tool outputs).
func TruncateMiddle(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	if maxBytes < 128 {
		return clipUTF8(s, maxBytes)
	}
	headLen := maxBytes / 2
	tailLen := maxBytes - headLen - 40
	if tailLen < 32 {
		return clipUTF8(s, maxBytes)
	}
	head := clipUTF8(s, headLen)
	tail := clipUTF8Tail(s, tailLen)
	omitted := len(s) - len(head) - len(tail)
	if omitted <= 0 {
		return s
	}
	return fmt.Sprintf("%s\n...[truncated %d bytes]...\n%s", head, omitted, tail)
}

func clipUTF8(s string, maxBytes int) string {
	if len(s) > maxBytes {
		s = s[:maxBytes]
	}
	return trimIncompleteUTF8End(s)
}

func clipUTF8Tail(s string, maxBytes int) string {
	if len(s) > maxBytes {
		s = s[len(s)-maxBytes:]
	}
	return trimIncompleteUTF8Start(s)
}

// trimIncompleteUTF8End drops a trailing partial multi-byte UTF-8 sequence created by raw byte slicing.
func trimIncompleteUTF8End(s string) string {
	for len(s) > 0 {
		r, size := utf8.DecodeLastRuneInString(s)
		if r == utf8.RuneError && size == 1 {
			// Check if the trailing byte is part of a truncated multi-byte rune (up to 3 bytes back).
			if !utf8.ValidString(s[max(0, len(s)-utf8.UTFMax):]) {
				s = s[:len(s)-1]
				continue
			}
		}
		break
	}
	return s
}

// trimIncompleteUTF8Start drops leading UTF-8 continuation bytes left over after slicing from the middle.
func trimIncompleteUTF8Start(s string) string {
	i := 0
	for i < len(s) && !utf8.RuneStart(s[i]) {
		i++
	}
	return s[i:]
}

// MakePreview returns a compact single-line preview suitable for sessions_list.
func MakePreview(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= MaxPreviewBytes {
		return s
	}
	return clipUTF8(s, MaxPreviewBytes-3) + "..."
}

// NormalizeTimestamp parses common ISO-8601 / SQLite timestamps into a fixed-width
// UTC string ("2006-01-02T15:04:05.000Z") so lexicographical SQLite comparisons are exact.
// Zero-year timestamps ("0001-...") and unparseable values return "".
func NormalizeTimestamp(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || strings.HasPrefix(s, "0001-") {
		return ""
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05-07:00",
		"2006-01-02 15:04:05",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			if t.Year() <= 1 {
				return ""
			}
			return t.UTC().Format("2006-01-02T15:04:05.000Z")
		}
	}
	return ""
}

// NormalizeWorkspace cleans file:// URIs and trailing slashes into a canonical filesystem path.
func NormalizeWorkspace(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "file://") {
		if u, err := url.Parse(s); err == nil && u.Path != "" {
			s = u.Path
		} else {
			s = strings.TrimPrefix(s, "file://")
		}
	}
	if strings.HasPrefix(s, "/") {
		s = filepath.Clean(s)
	}
	return s
}

// ExtractPathsAndIDs extracts unique file paths and issue/task IDs for high information scent.
func ExtractPathsAndIDs(texts ...string) string {
	seen := make(map[string]struct{})
	out := make([]string, 0, 8)
	add := func(v string) {
		if len(out) >= MaxFilesTouched || v == "" {
			return
		}
		if _, ok := seen[v]; ok {
			return
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	for _, text := range texts {
		if text == "" {
			continue
		}
		// Limit regex scan on massive strings to keep indexing fast.
		if len(text) > 8192 {
			text = text[:8192]
		}
		for _, id := range reTaskID.FindAllString(text, 12) {
			add(id)
		}
		for _, p := range reAbsPath.FindAllString(text, 16) {
			if strings.HasPrefix(p, "/dev/") || strings.HasPrefix(p, "/proc/") || strings.HasPrefix(p, "/usr/lib/") {
				continue
			}
			if len(p) > 200 {
				continue
			}
			add(p)
		}
		for _, p := range reRelFile.FindAllString(text, 16) {
			add(p)
		}
	}
	return strings.Join(out, " ")
}

// JoinUniqueSpace deduplicates non-empty strings while preserving order.
func JoinUniqueSpace(items []string) string {
	if len(items) == 0 {
		return ""
	}
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, it := range items {
		it = strings.TrimSpace(it)
		if it == "" {
			continue
		}
		if _, ok := seen[it]; ok {
			continue
		}
		seen[it] = struct{}{}
		out = append(out, it)
	}
	return strings.Join(out, " ")
}

// ScanJSONLLines streams complete newline-terminated JSONL lines starting at startOffset.
// Unlike bufio.Scanner, it handles arbitrarily large lines without a fixed token buffer cap.
// If the file ends with an unterminated line (e.g. mid-write), it stops before that line
// and returns the offset of the last complete newline so incremental indexing picks it up later.
func ScanJSONLLines(path string, startOffset int64, fn func(offset int64, line []byte) error) (int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return startOffset, err
	}
	defer f.Close()

	if startOffset > 0 {
		if _, err := f.Seek(startOffset, io.SeekStart); err != nil {
			return startOffset, err
		}
	}

	reader := bufio.NewReaderSize(f, 64*1024)
	offset := startOffset
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			if errors.Is(err, io.EOF) && line[len(line)-1] != '\n' {
				// Only consume an unterminated final line if it is complete valid JSON;
				// partial flushes ending in a nested '}' must stay unread until finalized.
				leadTrim := len(line) - len(bytes.TrimLeftFunc(line, unicode.IsSpace))
				trimmed := bytes.TrimSpace(line)
				if len(trimmed) > 0 && trimmed[0] == '{' && json.Valid(trimmed) {
					if cbErr := fn(offset+int64(leadTrim), trimmed); cbErr != nil {
						return offset, cbErr
					}
					offset += int64(len(line))
				}
				break
			}
			leadTrim := len(line) - len(bytes.TrimLeftFunc(line, unicode.IsSpace))
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 {
				if cbErr := fn(offset+int64(leadTrim), trimmed); cbErr != nil {
					return offset, cbErr
				}
			}
			offset += int64(len(line))
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return offset, err
		}
	}
	return offset, nil
}

// ReadRawLine reads a verbatim line from a JSONL transcript by byte offset and length.
// Lines longer than maxBytes are truncated in the middle on UTF-8 rune boundaries.
func ReadRawLine(path string, offset, length int64, maxBytes int) (string, bool, error) {
	if path == "" || length <= 0 {
		return "", false, nil
	}
	if maxBytes <= 0 {
		maxBytes = 32768
	}
	if maxBytes > MaxRawLineBytes {
		maxBytes = MaxRawLineBytes
	}

	f, err := os.Open(path)
	if err != nil {
		return "", false, err
	}
	defer f.Close()

	if length <= int64(maxBytes) {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return "", false, err
		}
		buf := make([]byte, length)
		n, err := io.ReadFull(f, buf)
		if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			return "", false, err
		}
		return string(bytes.TrimSpace(buf[:n])), false, nil
	}

	if maxBytes < 128 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return "", false, err
		}
		buf := make([]byte, maxBytes)
		n, err := io.ReadFull(f, buf)
		if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			return "", false, err
		}
		return clipUTF8(string(bytes.TrimSpace(buf[:n])), maxBytes), true, nil
	}

	headBudget := maxBytes / 2
	tailBudget := maxBytes - headBudget - 40
	if tailBudget < 32 {
		tailBudget = 32
	}

	headBuf := make([]byte, headBudget)
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return "", false, err
	}
	hn, err := io.ReadFull(f, headBuf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return "", false, err
	}

	tailStart := offset + length - int64(tailBudget)
	if tailStart < offset+int64(hn) {
		tailStart = offset + int64(hn)
	}
	tailRead := int((offset + length) - tailStart)
	tailBuf := make([]byte, tailRead)
	if _, err := f.Seek(tailStart, io.SeekStart); err != nil {
		return "", false, err
	}
	tn, err := io.ReadFull(f, tailBuf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return "", false, err
	}

	head := clipUTF8(string(bytes.TrimLeft(headBuf[:hn], " \t\r\n")), headBudget)
	tail := clipUTF8Tail(string(bytes.TrimRight(tailBuf[:tn], " \t\r\n")), tailBudget)
	omitted := length - int64(len(head)) - int64(len(tail))
	if omitted <= 0 {
		return head + tail, false, nil
	}
	return fmt.Sprintf("%s\n...[truncated %d bytes]...\n%s", head, omitted, tail), true, nil
}
