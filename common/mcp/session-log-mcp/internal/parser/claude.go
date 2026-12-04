package parser

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"

	"github.com/daanqq/agent-config/common/mcp/session-log-mcp/internal/model"
)

// claudeHeaderWindow bounds the prefix scanned to learn a record type. Assistant records
// carry "message" before their top-level "type", so a line with a large message body falls
// back to a header decode, which still skips nested payloads.
const claudeHeaderWindow = 4096

// claudeSkipTypes lists high-volume telemetry record types that never yield events. They are
// dropped right after the header scan, before the line is unmarshaled into a record.
// api-request* alone is 216 MB and attachment 73 MB on a typical machine.
var claudeSkipTypes = map[string]struct{}{
	"api-request-shape":     {},
	"api-request-blob":      {},
	"api-request":           {},
	"progress":              {},
	"file-history-snapshot": {},
	"attachment":            {},
	"mode":                  {},
	"permission-mode":       {},
	"atis-latch":            {},
	"cost-state":            {},
	"queue-operation":       {},
	"last-prompt":           {},
	"tools-used":            {},
	"agent-name":            {},
	"pr-link":               {},
	"stop_hook_summary":     {},
	"tick":                  {},
}

// ClaudeParser parses Claude Code transcripts under ~/.claude/projects/<slug>/.
type ClaudeParser struct{}

// NewClaudeParser returns a parser for Claude Code JSONL transcripts.
func NewClaudeParser() *ClaudeParser { return &ClaudeParser{} }

// Agent identifies this parser's provider key.
func (p *ClaudeParser) Agent() string { return "claude" }

var _ ProviderParser = (*ClaudeParser)(nil)

// claudeRecord holds the top-level fields the indexer needs. Nested payloads stay as raw
// bytes so multi-megabyte base64 blocks never become Go values.
type claudeRecord struct {
	Subtype           string          `json:"subtype"`
	Timestamp         string          `json:"timestamp"`
	Cwd               string          `json:"cwd"`
	ParentSessionID   string          `json:"parentSessionId"`
	ForkedFrom        *claudeForkRef  `json:"forkedFrom"`
	CustomTitle       string          `json:"customTitle"`
	AITitle           string          `json:"aiTitle"`
	Summary           string          `json:"summary"`
	Level             string          `json:"level"`
	Content           json.RawMessage `json:"content"`
	Message           *claudeMessage  `json:"message"`
	Error             *claudeError    `json:"error"`
	IsMeta            bool            `json:"isMeta"`
	IsCompactSummary  bool            `json:"isCompactSummary"`
	IsAPIErrorMessage bool            `json:"isApiErrorMessage"`
}

type claudeForkRef struct {
	SessionID string `json:"sessionId"`
}

type claudeMessage struct {
	Model   string          `json:"model"`
	Content json.RawMessage `json:"content"`
}

type claudeError struct {
	Message   string `json:"message"`
	Formatted string `json:"formatted"`
}

// UnmarshalJSON accepts both the object form used by system records and the plain string
// form used by assistant error records such as "error":"unknown".
func (e *claudeError) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	if trimmed[0] == '"' {
		return json.Unmarshal(trimmed, &e.Message)
	}
	var plain struct {
		Message   string `json:"message"`
		Formatted string `json:"formatted"`
	}
	if err := json.Unmarshal(trimmed, &plain); err != nil {
		return err
	}
	e.Message = plain.Message
	e.Formatted = plain.Formatted
	return nil
}

type claudeBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Name      string          `json:"name"`
	ToolName  string          `json:"tool_name"`
	Input     json.RawMessage `json:"input"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
	ToolUseID string          `json:"tool_use_id"`
}

// Parse normalizes Claude Code records into session metadata and events.
func (p *ClaudeParser) Parse(src SourceFile, opts ParseOptions) (*model.ParseResult, error) {
	res := &model.ParseResult{
		Session: model.Session{
			SessionID:       claudeSessionID(src),
			Agent:           "claude",
			Profile:         src.Profile,
			ParentSessionID: src.ParentHint,
			TranscriptPath:  src.TranscriptPath,
			FileMtimeNs:     src.MtimeNs,
			FileSize:        src.Size,
		},
		NewOffset: opts.StartOffset,
	}

	step := opts.StartStep
	var customTitle, aiTitle, summaryTitle string

	emit := func(offset int64, line []byte, ev model.Event) {
		ev.SessionID = res.Session.SessionID
		ev.StepIndex = step
		step++
		ev.ByteOffset = offset
		ev.ByteLen = int64(len(line))
		res.Events = append(res.Events, ev)
	}

	newOffset, err := ScanJSONLLines(src.TranscriptPath, opts.StartOffset, func(offset int64, line []byte) error {
		typ, ok := claudeHeaderType(line)
		if !ok {
			return nil
		}
		if _, skip := claudeSkipTypes[typ]; skip {
			return nil
		}
		switch typ {
		case "user", "assistant", "system", "summary", "custom-title", "ai-title", "fork-context-ref":
		default:
			return nil
		}

		var rec claudeRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			// A truncated tail must not abort indexing of the lines that did parse.
			return nil
		}
		rec.Timestamp = NormalizeTimestamp(rec.Timestamp)
		claudeApplyCommon(&res.Session, &rec)

		switch typ {
		case "custom-title":
			if rec.CustomTitle != "" {
				customTitle = rec.CustomTitle
			}
		case "ai-title":
			if rec.AITitle != "" {
				aiTitle = rec.AITitle
			}
		case "summary":
			res.Session.HasCompaction = true
			if rec.Summary != "" {
				summaryTitle = rec.Summary
			}
			emit(offset, line, model.Event{
				CreatedAt: rec.Timestamp,
				Source:    "compaction",
				EventType: "summary",
				TextClean: TruncateMiddle(rec.Summary, MaxEventTextBytes),
			})
		case "system":
			switch {
			case claudeIsCompactionSubtype(rec.Subtype):
				res.Session.HasCompaction = true
				emit(offset, line, model.Event{
					CreatedAt: rec.Timestamp,
					Source:    "compaction",
					EventType: rec.Subtype,
					TextClean: TruncateMiddle(claudeStringContent(rec.Content), MaxEventTextBytes),
				})
			case claudeIsError(&rec):
				evType := rec.Subtype
				if evType == "" {
					evType = "system"
				}
				emit(offset, line, model.Event{
					CreatedAt: rec.Timestamp,
					Source:    "error",
					EventType: evType,
					ErrorText: TruncateMiddle(claudeSystemErrorText(&rec), MaxEventTextBytes),
				})
			}
		case "user":
			if rec.Message == nil {
				return nil
			}
			if rec.IsCompactSummary {
				// The post-compaction replay holds the full compaction summary (compact_boundary is only a stub).
				res.Session.HasCompaction = true
				text, blocks := claudeContent(rec.Message.Content)
				var parts []string
				if text != "" {
					parts = append(parts, text)
				}
				for _, b := range blocks {
					if b.Type == "text" && b.Text != "" {
						parts = append(parts, b.Text)
					}
				}
				clean := StripBoilerplate(strings.Join(parts, "\n"))
				if clean != "" {
					emit(offset, line, model.Event{
						CreatedAt:    rec.Timestamp,
						Source:       "compaction",
						EventType:    "compact_summary",
						TextClean:    TruncateMiddle(clean, MaxEventTextBytes),
						FilesTouched: ExtractPathsAndIDs(clean),
					})
				}
				return nil
			}
			text, blocks := claudeContent(rec.Message.Content)
			var texts, bodies, ids, errs, refs []string
			if text != "" {
				texts = append(texts, text)
			}
			for _, b := range blocks {
				switch b.Type {
				case "text":
					if b.Text != "" {
						texts = append(texts, b.Text)
					}
				case "tool_result":
					body := claudeToolResultText(b.Content)
					if body != "" {
						bodies = append(bodies, TruncateMiddle(body, MaxToolOutputBytes))
						if b.IsError {
							errs = append(errs, TruncateMiddle(body, MaxEventTextBytes))
						}
					}
					if b.ToolUseID != "" {
						ids = append(ids, b.ToolUseID)
					}
					refs = append(refs, claudeToolReferenceNames(b.Content)...)
				}
			}
			toolRefs := JoinUniqueSpace(refs)
			if len(bodies) > 0 || toolRefs != "" {
				joined := strings.Join(bodies, "\n")
				emit(offset, line, model.Event{
					CreatedAt:    rec.Timestamp,
					Source:       "tool",
					EventType:    "tool_result",
					TextClean:    TruncateMiddle(joined, MaxToolOutputBytes),
					ToolNames:    toolRefs,
					FilesTouched: ExtractPathsAndIDs(append([]string{joined}, ids...)...),
					ErrorText:    TruncateMiddle(strings.Join(errs, "\n"), MaxEventTextBytes),
				})
			}
			if rec.IsMeta {
				// Injections such as "[Image: source: ...]" are harness noise, not prompts.
				return nil
			}
			clean := StripBoilerplate(strings.Join(texts, "\n"))
			if clean == "" {
				return nil
			}
			if res.Session.Preview == "" {
				res.Session.Preview = MakePreview(clean)
			}
			emit(offset, line, model.Event{
				CreatedAt:    rec.Timestamp,
				Source:       "user",
				EventType:    "user",
				TextClean:    TruncateMiddle(clean, MaxEventTextBytes),
				FilesTouched: ExtractPathsAndIDs(clean),
			})
		case "assistant":
			if rec.Message == nil {
				return nil
			}
			text, blocks := claudeContent(rec.Message.Content)
			var texts, tools, toolInputs []string
			for _, b := range blocks {
				switch b.Type {
				case "text":
					if b.Text != "" {
						texts = append(texts, b.Text)
					}
				case "tool_use":
					if b.Name != "" {
						tools = append(tools, b.Name)
					}
					if in := claudeToolInputText(b.Input); in != "" {
						toolInputs = append(toolInputs, in)
					}
				}
			}
			body := strings.TrimSpace(strings.Join(texts, "\n"))
			if body == "" {
				body = strings.TrimSpace(text)
			}
			toolNames := JoinUniqueSpace(tools)
			ev := model.Event{
				CreatedAt:    rec.Timestamp,
				Source:       "assistant",
				EventType:    "assistant",
				Model:        claudeModelName(rec.Message.Model),
				TextClean:    TruncateMiddle(body, MaxEventTextBytes),
				ToolNames:    toolNames,
				FilesTouched: ExtractPathsAndIDs(append([]string{body}, toolInputs...)...),
			}
			if rec.IsAPIErrorMessage {
				ev.Source = "error"
				ev.EventType = "api_error"
				ev.ErrorText = TruncateMiddle(body, MaxEventTextBytes)
			} else if body == "" && toolNames == "" {
				return nil
			}
			emit(offset, line, ev)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	res.NewOffset = newOffset
	res.Session.StepCount = step
	if res.Session.Workspace == "" {
		res.Session.Workspace = NormalizeWorkspace(src.WorkspaceHint)
	}
	switch {
	case customTitle != "":
		res.Session.Title = customTitle
		res.Session.TitleRank = 3
	case aiTitle != "":
		res.Session.Title = aiTitle
		res.Session.TitleRank = 2
	case summaryTitle != "":
		res.Session.Title = summaryTitle
		res.Session.TitleRank = 1
	case strings.TrimSpace(src.TitleHint) != "":
		res.Session.Title = strings.TrimSpace(src.TitleHint)
		res.Session.TitleRank = 3
	}
	if res.Session.Preview == "" {
		res.Session.Preview = MakePreview(src.PreviewHint)
	}
	return res, nil
}

// claudeSessionID prefers the discovery-provided id. Subagent files store the parent session
// id in their own sessionId field, so the file basename is the only authoritative source.
func claudeSessionID(src SourceFile) string {
	if src.SessionID != "" {
		return src.SessionID
	}
	base := filepath.Base(src.TranscriptPath)
	return strings.TrimSuffix(base, filepath.Ext(base))
}

func claudeApplyCommon(sess *model.Session, rec *claudeRecord) {
	// cwd changes mid-session (cd in Bash, per-call cwd), so the first value wins.
	if sess.Workspace == "" && rec.Cwd != "" {
		sess.Workspace = NormalizeWorkspace(rec.Cwd)
	}
	if ts := rec.Timestamp; ts != "" {
		// Claude timestamps are fixed-width ISO-8601 UTC, which orders correctly as strings.
		if sess.StartedAt == "" || ts < sess.StartedAt {
			sess.StartedAt = ts
		}
		if ts > sess.UpdatedAt {
			sess.UpdatedAt = ts
		}
	}
	if sess.ParentSessionID == "" {
		parent := rec.ParentSessionID
		if parent == "" && rec.ForkedFrom != nil {
			parent = rec.ForkedFrom.SessionID
		}
		if parent != "" && parent != sess.SessionID {
			sess.ParentSessionID = parent
		}
	}
}

func claudeIsCompactionSubtype(subtype string) bool {
	return subtype == "compact_boundary" || subtype == "microcompact_boundary"
}

func claudeIsError(rec *claudeRecord) bool {
	return rec.Level == "error" || rec.Level == "warning" || rec.Subtype == "api_error" ||
		rec.Error != nil || rec.IsAPIErrorMessage
}

func claudeSystemErrorText(rec *claudeRecord) string {
	if rec.Error != nil {
		if rec.Error.Message != "" {
			return rec.Error.Message
		}
		if rec.Error.Formatted != "" {
			return rec.Error.Formatted
		}
	}
	return claudeStringContent(rec.Content)
}

func claudeModelName(model string) string {
	if strings.HasPrefix(model, "<") {
		// "<synthetic>" marks locally generated error records, not a real model response.
		return ""
	}
	return model
}

// claudeHeaderType reports the record type. It scans a short prefix instead of decoding the
// line, so a multi-megabyte telemetry line costs almost nothing. Only top-level keys count:
// real assistant records carry "message" (with its own nested "type":"message") first.
func claudeHeaderType(line []byte) (string, bool) {
	window := line
	if len(window) > claudeHeaderWindow {
		window = window[:claudeHeaderWindow]
	}
	typ, ok := claudeScanTopLevelString(window, "type")
	if ok {
		return typ, true
	}
	var h struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(line, &h); err != nil || h.Type == "" {
		return "", false
	}
	return h.Type, true
}

// claudeScanTopLevelString returns the string value of key at brace depth 1. It gives up
// when the window ends before the key, which sends the caller to full JSON decoding.
func claudeScanTopLevelString(window []byte, key string) (string, bool) {
	depth := 0
	for p := 0; p < len(window); {
		switch window[p] {
		case '"':
			start := p + 1
			end := start
			escaped := false
			for end < len(window) && window[end] != '"' {
				if window[end] == '\\' {
					if end+1 >= len(window) {
						return "", false
					}
					escaped = true
					end += 2
					continue
				}
				end++
			}
			if end >= len(window) {
				return "", false
			}
			colon := claudeSkipSpace(window, end+1)
			isKey := colon < len(window) && window[colon] == ':'
			if isKey && depth == 1 && !escaped && string(window[start:end]) == key {
				return claudeScanStringValue(window, colon+1)
			}
			p = end + 1
			continue
		case '{', '[':
			depth++
		case '}', ']':
			depth--
			if depth <= 0 {
				return "", false
			}
		}
		p++
	}
	return "", false
}

func claudeScanStringValue(window []byte, p int) (string, bool) {
	p = claudeSkipSpace(window, p)
	if p >= len(window) || window[p] != '"' {
		return "", false
	}
	start := p + 1
	for p = start; p < len(window) && window[p] != '"'; p++ {
		if window[p] == '\\' {
			return "", false
		}
	}
	if p >= len(window) {
		return "", false
	}
	return string(window[start:p]), true
}

func claudeSkipSpace(b []byte, p int) int {
	for p < len(b) && (b[p] == ' ' || b[p] == '\t' || b[p] == '\n' || b[p] == '\r') {
		p++
	}
	return p
}

// claudeContent splits a value that is either a plain string or an array of blocks.
func claudeContent(raw json.RawMessage) (string, []claudeBlock) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return "", nil
	}
	switch trimmed[0] {
	case '"':
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return "", nil
		}
		return s, nil
	case '[':
		var blocks []claudeBlock
		if err := json.Unmarshal(trimmed, &blocks); err != nil {
			return "", nil
		}
		return "", blocks
	}
	return "", nil
}

// claudeStringContent decodes a top-level content field that is a plain string.
func claudeStringContent(raw json.RawMessage) string {
	s, _ := claudeContent(raw)
	return s
}

// claudeToolResultText keeps the text of a tool result and drops images and references.
func claudeToolResultText(raw json.RawMessage) string {
	text, blocks := claudeContent(raw)
	if text != "" {
		return text
	}
	if len(blocks) == 0 {
		return ""
	}
	parts := make([]string, 0, len(blocks))
	for _, b := range blocks {
		if b.Type == "text" && b.Text != "" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// claudeToolReferenceNames lists tools named by tool_reference results (ToolSearch answers),
// which carry no text body at all.
func claudeToolReferenceNames(raw json.RawMessage) []string {
	_, blocks := claudeContent(raw)
	var names []string
	for _, b := range blocks {
		if b.Type == "tool_reference" && b.ToolName != "" {
			names = append(names, b.ToolName)
		}
	}
	return names
}

// claudeToolInputText returns the locator fields of a tool_use input. Only known keys are
// decoded, so large bodies (Write/Edit content) never become Go strings.
func claudeToolInputText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var in struct {
		FilePath     string `json:"file_path"`
		Path         string `json:"path"`
		NotebookPath string `json:"notebook_path"`
		Command      string `json:"command"`
		Pattern      string `json:"pattern"`
		Query        string `json:"query"`
		URL          string `json:"url"`
		Prompt       string `json:"prompt"`
		Description  string `json:"description"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return ""
	}
	return strings.Join([]string{
		in.FilePath, in.Path, in.NotebookPath, in.Command, in.Pattern,
		in.Query, in.URL, in.Prompt, in.Description,
	}, " ")
}
