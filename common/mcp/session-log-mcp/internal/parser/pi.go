package parser

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/daanqq/agent-config/common/mcp/session-log-mcp/internal/model"
)

// piMaxArgsScan bounds how much of a tool call argument payload is scanned for
// paths and IDs; the payload itself is never indexed verbatim.
const piMaxArgsScan = 16384

// piMaxErrorBytes bounds the error text stored per event.
const piMaxErrorBytes = 1024

// PiParser parses Pi agent transcripts: a JSONL entry tree (header, messages,
// compaction summaries and extension state) under ~/.pi/agent/sessions.
type PiParser struct{}

// NewPiParser returns a parser for the "pi" agent provider.
func NewPiParser() *PiParser { return &PiParser{} }

// Agent reports the provider id used by discovery and indexing.
func (p *PiParser) Agent() string { return "pi" }

var _ ProviderParser = (*PiParser)(nil)

// piRecord is the shared envelope for every JSONL line. Payload fields of all
// entry kinds live flat on the record, which keeps the decoder allocation light.
type piRecord struct {
	Type          string          `json:"type"`
	ID            string          `json:"id"`
	Timestamp     string          `json:"timestamp"`
	Cwd           string          `json:"cwd"`
	ParentSession string          `json:"parentSession"`
	Name          string          `json:"name"`
	ModelID       string          `json:"modelId"`
	Summary       string          `json:"summary"`
	Content       json.RawMessage `json:"content"`
	Message       *piMessage      `json:"message"`
}

// piMessage is the payload of a "message" entry. Fields are a union over the
// user, assistant, toolResult, system and bashExecution message roles.
type piMessage struct {
	Role         string          `json:"role"`
	Content      json.RawMessage `json:"content"`
	Model        string          `json:"model"`
	StopReason   string          `json:"stopReason"`
	ErrorMessage string          `json:"errorMessage"`
	ToolName     string          `json:"toolName"`
	ToolCallID   string          `json:"toolCallId"`
	IsError      bool            `json:"isError"`
	Command      string          `json:"command"`
	Output       string          `json:"output"`
	ExitCode     *int            `json:"exitCode"`
	NestedCalls  *piNestedCalls  `json:"nestedCalls"`
}

// piNestedCalls lists the inner tool calls of codemode and mcp wrappers, which
// otherwise would not surface their tool names anywhere in the transcript.
type piNestedCalls struct {
	Calls []piNestedCall `json:"calls"`
}

type piNestedCall struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type piContentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
	Input     json.RawMessage `json:"input"`
}

// piBlocks is the indexable projection of a content payload (string or blocks).
type piBlocks struct {
	Text  string
	Tools []string
	Args  []string
}

// Parse indexes a Pi transcript from opts.StartOffset, tolerating corrupted
// lines so one bad write never hides the rest of the session.
func (p *PiParser) Parse(src SourceFile, opts ParseOptions) (*model.ParseResult, error) {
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

	var currentModel string
	var title string
	var startedAt, updatedAt string
	previewSeen := false

	add := func(ev model.Event, offset int64, byteLen int) {
		ev.StepIndex = step
		step++
		ev.SessionID = sess.SessionID
		ev.ByteOffset = offset
		ev.ByteLen = int64(byteLen)
		res.Events = append(res.Events, ev)
	}

	newOffset, err := ScanJSONLLines(src.TranscriptPath, opts.StartOffset, func(offset int64, line []byte) error {
		var rec piRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			// Truncated or corrupted write (NUL bytes, cut line): skip the record
			// but keep the byte offset so indexing resumes after it.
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
		case "session":
			if id := strings.TrimSpace(rec.ID); id != "" {
				sess.SessionID = id
			}
			if ws := NormalizeWorkspace(rec.Cwd); ws != "" {
				sess.Workspace = ws
			}
			if parent := strings.TrimSpace(rec.ParentSession); parent != "" {
				sess.ParentSessionID = piSessionIDFromPath(parent)
			}
		case "session_info":
			if name := strings.TrimSpace(rec.Name); name != "" {
				title = name
			}
		case "model_change":
			if m := strings.TrimSpace(rec.ModelID); m != "" {
				currentModel = m
			}
		case "compaction", "branch_summary":
			sess.HasCompaction = true
			summary := StripBoilerplate(rec.Summary)
			if summary == "" {
				return nil
			}
			add(model.Event{
				CreatedAt: createdAt,
				Source:    "compaction",
				EventType: rec.Type,
				TextClean: TruncateMiddle(summary, MaxEventTextBytes),
			}, offset, len(line))
		case "custom_message":
			// Extension and background notices are not conversation turns, but
			// their text (subagent results, background terminal output) is worth
			// searching.
			blocks := piExtractContent(rec.Content)
			text := StripBoilerplate(blocks.Text)
			if text == "" {
				return nil
			}
			add(model.Event{
				CreatedAt:    createdAt,
				Source:       "system",
				EventType:    "custom_message",
				TextClean:    TruncateMiddle(text, MaxEventTextBytes),
				ToolNames:    JoinUniqueSpace(blocks.Tools),
				FilesTouched: ExtractPathsAndIDs(text, strings.Join(blocks.Args, "\n")),
			}, offset, len(line))
		case "message":
			if rec.Message == nil {
				return nil
			}
			m := rec.Message
			switch m.Role {
			case "user":
				blocks := piExtractContent(m.Content)
				text := StripBoilerplate(blocks.Text)
				if text == "" {
					return nil
				}
				if !previewSeen {
					sess.Preview = MakePreview(text)
					previewSeen = true
				}
				add(model.Event{
					CreatedAt:    createdAt,
					Source:       "user",
					EventType:    "user",
					TextClean:    TruncateMiddle(text, MaxEventTextBytes),
					FilesTouched: ExtractPathsAndIDs(text, strings.Join(blocks.Args, "\n")),
				}, offset, len(line))
			case "assistant":
				blocks := piExtractContent(m.Content)
				toolNames := JoinUniqueSpace(blocks.Tools)
				errText := strings.TrimSpace(m.ErrorMessage)
				if errText == "" && m.StopReason == "error" {
					errText = "error"
				}
				if blocks.Text == "" && toolNames == "" && errText == "" {
					return nil
				}
				modelName := strings.TrimSpace(m.Model)
				if modelName == "" {
					modelName = currentModel
				}
				textClean := blocks.Text
				if textClean == "" {
					// A pure tool-call turn still carries signal through its tools.
					textClean = "[tool calls] " + toolNames
				}
				add(model.Event{
					CreatedAt:    createdAt,
					Source:       "assistant",
					EventType:    "assistant",
					Model:        modelName,
					TextClean:    TruncateMiddle(textClean, MaxEventTextBytes),
					ToolNames:    toolNames,
					FilesTouched: ExtractPathsAndIDs(blocks.Text, strings.Join(blocks.Args, "\n")),
					ErrorText:    TruncateMiddle(errText, piMaxErrorBytes),
				}, offset, len(line))
			case "toolResult", "tool":
				blocks := piExtractContent(m.Content)
				names := make([]string, 0, 4)
				if name := strings.TrimSpace(m.ToolName); name != "" {
					names = append(names, name)
				}
				if m.NestedCalls != nil {
					for _, call := range m.NestedCalls.Calls {
						names = append(names, call.Name)
						if len(call.Arguments) > 0 {
							blocks.Args = append(blocks.Args, clipUTF8(string(call.Arguments), piMaxArgsScan))
						}
					}
				}
				toolNames := JoinUniqueSpace(names)
				errText := ""
				if m.IsError {
					errText = piFirstLine(blocks.Text, "error")
				}
				if blocks.Text == "" && toolNames == "" && errText == "" {
					return nil
				}
				add(model.Event{
					CreatedAt:    createdAt,
					Source:       "tool",
					EventType:    "tool_result",
					TextClean:    TruncateMiddle(blocks.Text, MaxToolOutputBytes),
					ToolNames:    toolNames,
					FilesTouched: ExtractPathsAndIDs(blocks.Text, strings.Join(blocks.Args, "\n")),
					ErrorText:    TruncateMiddle(errText, piMaxErrorBytes),
				}, offset, len(line))
			case "bashExecution":
				cmd := strings.TrimSpace(m.Command)
				out := strings.TrimSpace(m.Output)
				if cmd == "" && out == "" {
					return nil
				}
				parts := make([]string, 0, 2)
				if cmd != "" {
					parts = append(parts, "$ "+cmd)
				}
				if out != "" {
					parts = append(parts, out)
				}
				errText := ""
				if m.ExitCode != nil && *m.ExitCode != 0 {
					errText = fmt.Sprintf("exit code %d", *m.ExitCode)
				}
				add(model.Event{
					CreatedAt:    createdAt,
					Source:       "user",
					EventType:    "bash_execution",
					TextClean:    TruncateMiddle(strings.Join(parts, "\n"), MaxToolOutputBytes),
					FilesTouched: ExtractPathsAndIDs(cmd, out),
					ErrorText:    errText,
				}, offset, len(line))
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	if sess.SessionID == "" {
		sess.SessionID = piSessionIDFromPath(src.TranscriptPath)
	}
	if sess.ParentSessionID == "" {
		sess.ParentSessionID = piSessionIDFromPath(src.ParentHint)
	}
	if sess.Workspace == "" {
		sess.Workspace = NormalizeWorkspace(src.WorkspaceHint)
	}
	if title != "" {
		sess.Title = title
		sess.TitleRank = 3
	} else if hint := strings.TrimSpace(src.TitleHint); hint != "" {
		sess.Title = hint
		sess.TitleRank = 3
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

// piExtractContent projects a Pi content payload (plain string or block array)
// onto indexable text plus tool call names and argument payloads. Thinking,
// signature and image blocks are dropped: signatures and base64 payloads are
// the main source of multi-megabyte lines and carry no search value.
func piExtractContent(raw json.RawMessage) piBlocks {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return piBlocks{}
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return piBlocks{}
		}
		return piBlocks{Text: s}
	}
	var blocks []piContentBlock
	if err := json.Unmarshal(trimmed, &blocks); err != nil {
		return piBlocks{}
	}
	var out piBlocks
	parts := make([]string, 0, len(blocks))
	for _, b := range blocks {
		switch b.Type {
		case "text":
			if t := strings.TrimSpace(b.Text); t != "" {
				parts = append(parts, t)
			}
		case "toolCall", "tool_use":
			if n := strings.TrimSpace(b.Name); n != "" {
				out.Tools = append(out.Tools, n)
			}
			args := b.Arguments
			if len(args) == 0 {
				args = b.Input
			}
			if len(args) > 0 {
				out.Args = append(out.Args, clipUTF8(string(args), piMaxArgsScan))
			}
		}
	}
	out.Text = strings.Join(parts, "\n\n")
	return out
}

// piSessionIDFromPath derives the session id from a Pi transcript path or from
// the header parentSession value; the file name is <timestamp>_<session-id>.jsonl.
func piSessionIDFromPath(path string) string {
	s := strings.TrimSpace(path)
	if s == "" {
		return ""
	}
	base := filepath.Base(s)
	base = strings.TrimSuffix(base, ".jsonl")
	if i := strings.LastIndex(base, "_"); i >= 0 && i+1 < len(base) {
		base = base[i+1:]
	}
	return strings.TrimSpace(base)
}

// piFirstLine returns a bounded first line of s, or fallback when s is blank.
func piFirstLine(s string, fallback string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return fallback
	}
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	if s == "" {
		return fallback
	}
	return clipUTF8(s, piMaxErrorBytes)
}
