package parser

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/daanqq/agent-config/common/mcp/session-log-mcp/internal/model"
)

const (
	// codexMaxScanText bounds how much tool payload text is scanned for paths;
	// the body itself is indexed only as a bounded summary.
	codexMaxScanText = 16384
	// codexMaxErrorBytes bounds the error text stored per event.
	codexMaxErrorBytes = 1024
	// codexMaxOutputScan bounds how much output text is scanned for exit codes.
	codexMaxOutputScan = 16384
)

// Codex-specific injected user messages. Parser-level boilerplate stripping
// already covers environment and permission blocks; these wrappers are written
// by Codex and T3 Code harnesses around the real text and would otherwise be
// indexed as user intent.
var (
	reCodexAgentsInstr    = regexp.MustCompile(`(?s)# AGENTS\.md instructions(?: for [^\n]*)?\n+<INSTRUCTIONS>.*?</INSTRUCTIONS>`)
	reCodexAgentsHeading  = regexp.MustCompile(`(?m)^# AGENTS\.md instructions(?: for [^\n]*)?\s*$`)
	reCodexInstructions   = regexp.MustCompile(`(?s)<INSTRUCTIONS>.*?</INSTRUCTIONS>`)
	reCodexSkillBlock     = regexp.MustCompile(`(?s)<skill>\s*<name>.*?</skill>`)
	reCodexPluginsBlock   = regexp.MustCompile(`(?s)<recommended_plugins>.*?</recommended_plugins>`)
	reCodexT3Notice       = regexp.MustCompile(`(?m)^\[T3 Code: the agent in T3 thread [^\]]*sent this message, not the user\.\]\s*`)
	reCodexHistoricalUser = regexp.MustCompile(`(?m)^\[Historical user;[^\]]*\]\s*`)
	reCodexPatchPath      = regexp.MustCompile(`(?m)^\*\*\* (?:Update|Add|Delete) File: (.+)$`)
	reCodexProcessExit    = regexp.MustCompile(`Process exited with code (-?\d+)`)
	reCodexJSONExitCode   = regexp.MustCompile(`"exit_code"\s*:\s*(-?\d+)`)
	reCodexSuccessFalse   = regexp.MustCompile(`"success"\s*:\s*false`)
	reCodexSessionIDPath  = regexp.MustCompile(`([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})\.jsonl$`)
)

// CodexParser parses Codex rollout transcripts (JSONL under ~/.codex/sessions
// and ~/.codex/archived_sessions). Two format generations coexist on disk: the
// older one without `ordinal` and `item_completed` records, and the newer one
// with monotonic ordinals and duplicated item events. The parser keys off the
// records actually present rather than a version string.
type CodexParser struct{}

// NewCodexParser returns a parser for the "codex" agent provider.
func NewCodexParser() *CodexParser { return &CodexParser{} }

// Agent reports the provider id used by discovery and indexing.
func (p *CodexParser) Agent() string { return "codex" }

var _ ProviderParser = (*CodexParser)(nil)

// codexLine is the envelope shared by every rollout record. Payload stays raw
// so noise records can be dropped before their multi-megabyte bodies are
// decoded into structs.
type codexLine struct {
	Timestamp string          `json:"timestamp"`
	Ordinal   *int            `json:"ordinal"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

// codexHead is the cheap projection of a payload: scalar fields only, so
// content arrays and encrypted reasoning stay unallocated when skipped.
type codexHead struct {
	Type   string          `json:"type"`
	Role   string          `json:"role"`
	Status string          `json:"status"`
	Error  json.RawMessage `json:"error"`
}

// codexPayload is the full projection used for the record kinds that produce
// events. It is a union over messages, tool calls, tool results and event_msg.
type codexPayload struct {
	Type      string              `json:"type"`
	Role      string              `json:"role"`
	Name      string              `json:"name"`
	CallID    string              `json:"call_id"`
	Message   string              `json:"message"`
	Reason    string              `json:"reason"`
	Arguments json.RawMessage     `json:"arguments"`
	Input     json.RawMessage     `json:"input"`
	Output    json.RawMessage     `json:"output"`
	Content   []codexContentBlock `json:"content"`
}

// codexContentBlock covers both message content parts (input_text, output_text)
// and item_completed style parts (text, Text, image).
type codexContentBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// codexMeta is the session_meta payload. The session identity is `id`;
// `session_id` of a subagent points at the parent thread.
type codexMeta struct {
	ID                          string          `json:"id"`
	SessionID                   string          `json:"session_id"`
	Cwd                         string          `json:"cwd"`
	ParentThreadID              string          `json:"parent_thread_id"`
	ForkedFromID                string          `json:"forked_from_id"`
	Source                      json.RawMessage `json:"source"`
	SubagentHistoryStartOrdinal *int            `json:"subagent_history_start_ordinal"`
}

// Parse indexes a Codex rollout transcript from opts.StartOffset.
func (p *CodexParser) Parse(src SourceFile, opts ParseOptions) (*model.ParseResult, error) {
	res := &model.ParseResult{
		Session: model.Session{
			SessionID:      src.SessionID,
			Agent:          p.Agent(),
			Profile:        src.Profile,
			TranscriptPath: src.TranscriptPath,
			FileMtimeNs:    src.MtimeNs,
			FileSize:       src.Size,
		},
		NewOffset: opts.StartOffset,
	}
	sess := &res.Session
	step := opts.StartStep

	var (
		currentModel string
		titlePreview string
		startedAt    string
		updatedAt    string
		metaSeen     bool
		previewSeen  bool
		// minOrdinal hides the copied parent prefix of a subagent session; the
		// boundary comes from the first session_meta.
		minOrdinal int
	)
	callNames := make(map[string]string, 16)

	add := func(ev model.Event, offset int64, byteLen int) {
		ev.StepIndex = step
		step++
		ev.SessionID = sess.SessionID
		ev.ByteOffset = offset
		ev.ByteLen = int64(byteLen)
		res.Events = append(res.Events, ev)
	}

	handleResponseItem := func(payloadRaw json.RawMessage, createdAt string, offset int64, byteLen int) {
		var head codexHead
		if err := json.Unmarshal(payloadRaw, &head); err != nil {
			return
		}
		switch head.Type {
		case "additional_tools":
			return
		case "reasoning":
			// Encrypted reasoning is the largest single noise source; only an
			// explicit failure is worth an event.
			if errText := codexHeadError(head); errText != "" {
				add(model.Event{
					CreatedAt: createdAt,
					Source:    "error",
					EventType: "reasoning",
					ErrorText: errText,
					TextClean: errText,
				}, offset, byteLen)
			}
			return
		}

		var pl codexPayload
		if err := json.Unmarshal(payloadRaw, &pl); err != nil {
			return
		}
		switch pl.Type {
		case "message":
			switch pl.Role {
			case "user":
				text := codexCleanUserText(codexContentText(pl.Content))
				if text == "" {
					return
				}
				if !previewSeen {
					sess.Preview = MakePreview(text)
					titlePreview = sess.Preview
					previewSeen = true
				}
				add(model.Event{
					CreatedAt:    createdAt,
					Source:       "user",
					EventType:    "user_message",
					TextClean:    TruncateMiddle(text, MaxEventTextBytes),
					FilesTouched: ExtractPathsAndIDs(text),
				}, offset, byteLen)
			case "assistant":
				text := strings.TrimSpace(codexContentText(pl.Content))
				if text == "" {
					return
				}
				add(model.Event{
					CreatedAt:    createdAt,
					Source:       "assistant",
					EventType:    "assistant_message",
					Model:        currentModel,
					TextClean:    TruncateMiddle(text, MaxEventTextBytes),
					FilesTouched: ExtractPathsAndIDs(text),
				}, offset, byteLen)
			}
		case "agent_message":
			// Newer rollouts encrypt subagent IPC payloads (encrypted_content);
			// only index when plaintext payload content follows the envelope header.
			raw := strings.TrimSpace(codexContentText(pl.Content))
			if raw == "" {
				return
			}
			if idx := strings.Index(raw, "Payload:"); idx >= 0 {
				body := strings.TrimSpace(raw[idx+len("Payload:"):])
				if body == "" {
					return
				}
			}
			add(model.Event{
				CreatedAt:    createdAt,
				Source:       "assistant",
				EventType:    "agent_message",
				Model:        currentModel,
				TextClean:    TruncateMiddle(raw, MaxEventTextBytes),
				FilesTouched: codexFilesTouched(raw),
			}, offset, byteLen)
		case "function_call", "custom_tool_call":
			name := strings.TrimSpace(pl.Name)
			args := codexArgText(pl.Arguments)
			if args == "" {
				args = codexArgText(pl.Input)
			}
			if name == "" && args == "" {
				return
			}
			if pl.CallID != "" && name != "" {
				callNames[pl.CallID] = name
			}
			add(model.Event{
				CreatedAt:    createdAt,
				Source:       "assistant",
				EventType:    pl.Type,
				Model:        currentModel,
				ToolNames:    name,
				TextClean:    TruncateMiddle(args, MaxToolOutputBytes),
				FilesTouched: codexFilesTouched(args),
			}, offset, byteLen)
		case "function_call_output", "custom_tool_call_output":
			outText := codexOutputText(pl.Output)
			errText := codexHeadError(head)
			if errText == "" {
				errText = codexOutputError(outText, head.Status == "failed")
			}
			name := callNames[pl.CallID]
			if outText == "" && errText == "" && name == "" {
				return
			}
			add(model.Event{
				CreatedAt:    createdAt,
				Source:       "tool",
				EventType:    pl.Type,
				ToolNames:    name,
				TextClean:    TruncateMiddle(outText, MaxToolOutputBytes),
				FilesTouched: codexFilesTouched(outText),
				ErrorText:    errText,
			}, offset, byteLen)
		}
	}

	newOffset, err := ScanJSONLLines(src.TranscriptPath, opts.StartOffset, func(offset int64, line []byte) error {
		var rec codexLine
		if err := json.Unmarshal(line, &rec); err != nil {
			// Truncated or corrupted write: skip the record but keep advancing.
			return nil
		}
		if rec.Ordinal != nil && minOrdinal > 0 && *rec.Ordinal < minOrdinal {
			return nil
		}
		createdAt := NormalizeTimestamp(rec.Timestamp)
		if createdAt != "" {
			if startedAt == "" || createdAt < startedAt {
				startedAt = createdAt
			}
			if createdAt > updatedAt {
				updatedAt = createdAt
			}
		}

		switch rec.Type {
		case "world_state", "token_usage_record", "inter_agent_communication_metadata":
			return nil
		case "session_meta":
			if metaSeen {
				return nil
			}
			metaSeen = true
			var meta codexMeta
			if err := json.Unmarshal(rec.Payload, &meta); err != nil {
				return nil
			}
			if id := strings.TrimSpace(meta.ID); id != "" {
				sess.SessionID = id
			}
			if ws := NormalizeWorkspace(meta.Cwd); ws != "" {
				sess.Workspace = ws
			}
			parent := codexFirstNonEmpty(
				strings.TrimSpace(meta.ParentThreadID),
				strings.TrimSpace(meta.ForkedFromID),
				codexParentFromSource(meta.Source),
			)
			if parent != "" && parent != sess.SessionID {
				sess.ParentSessionID = parent
			}
			if meta.SubagentHistoryStartOrdinal != nil && *meta.SubagentHistoryStartOrdinal > 0 {
				minOrdinal = *meta.SubagentHistoryStartOrdinal
			}
		case "turn_context":
			var tc struct {
				Model string `json:"model"`
			}
			if err := json.Unmarshal(rec.Payload, &tc); err != nil {
				return nil
			}
			if m := strings.TrimSpace(tc.Model); m != "" {
				currentModel = m
			}
		case "compacted":
			sess.HasCompaction = true
			var pl codexPayload
			if err := json.Unmarshal(rec.Payload, &pl); err != nil {
				return nil
			}
			add(model.Event{
				CreatedAt: createdAt,
				Source:    "compaction",
				EventType: "compacted",
				TextClean: TruncateMiddle(StripBoilerplate(pl.Message), MaxEventTextBytes),
			}, offset, len(line))
		case "response_item":
			handleResponseItem(rec.Payload, createdAt, offset, len(line))
		case "event_msg":
			var head codexHead
			if err := json.Unmarshal(rec.Payload, &head); err != nil {
				return nil
			}
			switch head.Type {
			case "context_compacted":
				sess.HasCompaction = true
				var pl codexPayload
				if err := json.Unmarshal(rec.Payload, &pl); err != nil {
					return nil
				}
				text := strings.TrimSpace(pl.Message)
				if text == "" {
					text = "context compacted"
				}
				add(model.Event{
					CreatedAt: createdAt,
					Source:    "compaction",
					EventType: "compacted",
					TextClean: TruncateMiddle(StripBoilerplate(text), MaxEventTextBytes),
				}, offset, len(line))
			case "error", "stream_error":
				var pl codexPayload
				if err := json.Unmarshal(rec.Payload, &pl); err != nil {
					return nil
				}
				text := strings.TrimSpace(pl.Message)
				if text == "" {
					text = codexHeadError(head)
				}
				if text == "" {
					text = head.Type
				}
				add(model.Event{
					CreatedAt: createdAt,
					Source:    "error",
					EventType: head.Type,
					ErrorText: TruncateMiddle(text, codexMaxErrorBytes),
					TextClean: TruncateMiddle(text, MaxEventTextBytes),
				}, offset, len(line))
			case "turn_aborted":
				var pl codexPayload
				if err := json.Unmarshal(rec.Payload, &pl); err != nil {
					return nil
				}
				reason := strings.TrimSpace(pl.Reason)
				if reason == "" {
					reason = "turn aborted"
				}
				add(model.Event{
					CreatedAt: createdAt,
					Source:    "error",
					EventType: "turn_aborted",
					ErrorText: TruncateMiddle(reason, codexMaxErrorBytes),
					TextClean: TruncateMiddle("turn aborted: "+reason, MaxEventTextBytes),
				}, offset, len(line))
			case "task_complete":
				if errText := codexHeadError(head); errText != "" {
					add(model.Event{
						CreatedAt: createdAt,
						Source:    "error",
						EventType: "task_complete",
						ErrorText: errText,
						TextClean: TruncateMiddle(errText, MaxEventTextBytes),
					}, offset, len(line))
				}
			case "user_message", "agent_message", "item_completed":
				// Duplicates of response_item/message text (and reasoning noise
				// inside item_completed); response_item is the canonical source.
				return nil
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	if sess.SessionID == "" {
		sess.SessionID = codexSessionIDFromPath(src.TranscriptPath)
	}
	if sess.ParentSessionID == "" {
		sess.ParentSessionID = strings.TrimSpace(src.ParentHint)
	}
	if sess.Workspace == "" {
		sess.Workspace = NormalizeWorkspace(src.WorkspaceHint)
	}
	if title := strings.TrimSpace(src.TitleHint); title != "" {
		sess.Title = title
		sess.TitleRank = 3
	} else if titlePreview != "" {
		sess.Title = titlePreview
		sess.TitleRank = 1
	}
	sess.StartedAt = startedAt
	sess.UpdatedAt = updatedAt
	sess.StepCount = step

	// Events emitted before the header (corrupted or missing) still need the
	// resolved session id.
	for i := range res.Events {
		res.Events[i].SessionID = sess.SessionID
	}

	res.NewOffset = newOffset
	return res, nil
}

// LoadCodexTitles reads ~/.codex/session_index.jsonl (`{"id", "thread_name"}`)
// into an id to title map. An empty path selects the default index location.
// A missing or unreadable index is not an error: Codex simply has no titles.
func LoadCodexTitles(indexPath string) map[string]string {
	titles := make(map[string]string)
	path := strings.TrimSpace(indexPath)
	if path == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return titles
		}
		path = filepath.Join(home, ".codex", "session_index.jsonl")
	}
	_, _ = ScanJSONLLines(path, 0, func(_ int64, line []byte) error {
		var rec struct {
			ID         string `json:"id"`
			ThreadName string `json:"thread_name"`
		}
		if err := json.Unmarshal(line, &rec); err != nil {
			return nil
		}
		id := strings.TrimSpace(rec.ID)
		name := strings.TrimSpace(rec.ThreadName)
		if id != "" && name != "" {
			titles[id] = name
		}
		return nil
	})
	return titles
}

// codexContentText joins the text parts of a message content array. Image parts
// are dropped: base64 payloads carry no search value and dominate line size.
func codexContentText(blocks []codexContentBlock) string {
	parts := make([]string, 0, len(blocks))
	for _, b := range blocks {
		if b.Text == "" {
			continue
		}
		t := strings.ToLower(b.Type)
		if t == "" || strings.Contains(t, "text") {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// codexCleanUserText drops message bodies that are harness injections rather
// than user intent; a message that becomes empty is not an event at all.
func codexCleanUserText(s string) string {
	if s == "" {
		return ""
	}
	out := s
	out = reCodexAgentsInstr.ReplaceAllString(out, "")
	out = reCodexInstructions.ReplaceAllString(out, "")
	out = reCodexAgentsHeading.ReplaceAllString(out, "")
	out = reCodexSkillBlock.ReplaceAllString(out, "")
	out = reCodexPluginsBlock.ReplaceAllString(out, "")
	out = reCodexT3Notice.ReplaceAllString(out, "")
	out = reCodexHistoricalUser.ReplaceAllString(out, "")
	out = StripBoilerplate(out)
	return strings.TrimSpace(out)
}

// codexArgText flattens a tool call argument payload: `arguments` is a JSON
// string, `input` is raw text (JS for exec, a patch for apply_patch).
func codexArgText(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err == nil {
			return s
		}
	}
	return string(trimmed)
}

// codexOutputText flattens a tool result payload. function_call_output carries
// a plain string, custom_tool_call_output carries an array of text blocks.
func codexOutputText(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	switch trimmed[0] {
	case '"':
		var s string
		if err := json.Unmarshal(trimmed, &s); err == nil {
			return s
		}
		return ""
	case '[':
		var blocks []codexContentBlock
		if err := json.Unmarshal(trimmed, &blocks); err != nil {
			return ""
		}
		return codexContentText(blocks)
	case '{':
		var obj struct {
			Text    string              `json:"text"`
			Output  json.RawMessage     `json:"output"`
			Content []codexContentBlock `json:"content"`
		}
		if err := json.Unmarshal(trimmed, &obj); err != nil {
			return ""
		}
		if len(obj.Content) > 0 {
			return codexContentText(obj.Content)
		}
		if len(obj.Output) > 0 {
			return codexOutputText(obj.Output)
		}
		return obj.Text
	}
	return ""
}

// codexHeadError returns a bounded error message from the envelope-level error
// field, or empty when the record did not fail.
func codexHeadError(head codexHead) string {
	msg := codexErrorText(head.Error)
	if msg != "" {
		return TruncateMiddle(msg, codexMaxErrorBytes)
	}
	if head.Status == "failed" {
		return "failed"
	}
	return ""
}

// codexErrorText accepts both error shapes seen in rollouts: a plain string and
// an object with a message plus a provider error code.
func codexErrorText(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err == nil {
			return strings.TrimSpace(s)
		}
		return ""
	}
	var obj struct {
		Message string `json:"message"`
		Code    string `json:"codex_error_info"`
	}
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return ""
	}
	msg := strings.TrimSpace(obj.Message)
	code := strings.TrimSpace(obj.Code)
	switch {
	case msg != "" && code != "":
		return msg + " (" + code + ")"
	case msg != "":
		return msg
	default:
		return code
	}
}

// codexOutputError detects a failed tool result from its text or status. The
// exec wrapper reports exit codes as text ("Process exited with code N") and as
// JSON chunks ({"exit_code": N}), both possibly zero for a successful call.
func codexOutputError(text string, failed bool) string {
	scan := text
	if len(scan) > codexMaxOutputScan {
		scan = clipUTF8(scan, codexMaxOutputScan)
	}
	for _, m := range reCodexProcessExit.FindAllStringSubmatch(scan, 8) {
		if !codexZeroExit(m[1]) {
			return "exit code " + m[1]
		}
	}
	for _, m := range reCodexJSONExitCode.FindAllStringSubmatch(scan, 8) {
		if !codexZeroExit(m[1]) {
			return "exit code " + m[1]
		}
	}
	if reCodexSuccessFalse.MatchString(scan) {
		return "tool reported failure"
	}
	if failed {
		if first := codexFirstLine(text); first != "" {
			return TruncateMiddle(first, codexMaxErrorBytes)
		}
		return "tool call failed"
	}
	return ""
}

func codexZeroExit(code string) bool {
	c := strings.TrimSpace(code)
	return c == "0" || c == "+0" || c == "-0"
}

// codexFilesTouched extracts paths from tool payloads, including the explicit
// apply_patch headers (`*** Update File: <path>`) that plain path regexes miss
// for relocated or extension-less targets.
func codexFilesTouched(text string) string {
	if text == "" {
		return ""
	}
	scan := text
	if len(scan) > codexMaxScanText {
		scan = clipUTF8(scan, codexMaxScanText)
	}
	extracted := ExtractPathsAndIDs(scan)
	patched := reCodexPatchPath.FindAllStringSubmatch(scan, MaxFilesTouched)
	if len(patched) == 0 {
		return extracted
	}
	items := make([]string, 0, len(patched)+8)
	if extracted != "" {
		items = append(items, strings.Fields(extracted)...)
	}
	for _, m := range patched {
		if p := NormalizeWorkspace(strings.TrimSpace(m[1])); p != "" {
			items = append(items, p)
		}
	}
	return JoinUniqueSpace(items)
}

// codexParentFromSource resolves the parent thread from an object source value
// ({"subagent":{"thread_spawn":{"parent_thread_id":...}}}); string sources such
// as "vscode" carry no parent.
func codexParentFromSource(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return ""
	}
	var src struct {
		Subagent *struct {
			ThreadSpawn *struct {
				ParentThreadID string `json:"parent_thread_id"`
			} `json:"thread_spawn"`
		} `json:"subagent"`
	}
	if err := json.Unmarshal(trimmed, &src); err != nil {
		return ""
	}
	if src.Subagent == nil || src.Subagent.ThreadSpawn == nil {
		return ""
	}
	return strings.TrimSpace(src.Subagent.ThreadSpawn.ParentThreadID)
}

// codexSessionIDFromPath reads the uuid suffix of rollout-<ISO>-<uuid>.jsonl.
func codexSessionIDFromPath(path string) string {
	base := filepath.Base(strings.TrimSpace(path))
	if m := reCodexSessionIDPath.FindStringSubmatch(base); m != nil {
		return m[1]
	}
	return ""
}

func codexFirstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func codexFirstLine(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	return s
}
