package parser

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/daanqq/agent-config/common/mcp/session-log-mcp/internal/model"
)

const (
	// antigravityMaxArgsScan bounds the argument payload scanned for paths per tool call.
	antigravityMaxArgsScan = 4096
	// antigravityMaxArgsTotal bounds all tool argument payloads scanned for one event.
	antigravityMaxArgsTotal = 32768
	// antigravityMaxToolArgBytes bounds the argument value echoed into the event text.
	antigravityMaxToolArgBytes = 160
	// antigravityMaxErrorBytes bounds the error text stored per event.
	antigravityMaxErrorBytes = 1024
	// antigravityMaxTitleBytes bounds the fallback title taken from the first user turn.
	antigravityMaxTitleBytes = 80
	// antigravityMaxCommandHeader bounds the output prefix scanned for a failing exit code.
	antigravityMaxCommandHeader = 8192
	// antigravityMaxArtifactBytes bounds the indexed body of one brain/*.md artifact.
	antigravityMaxArtifactBytes = 64 * 1024
)

var (
	// reAntigravityUserRequest is anchored on the lowercase wrapper Antigravity writes
	// around the actual reply; a non-greedy match keeps prose mentions of tag names intact.
	reAntigravityUserRequest = regexp.MustCompile(`(?s)<user_request>\s*(.*?)\s*</user_request>`)
	// reAntigravityWorkingDir reads the cwd out of <workspace_folders>.
	reAntigravityWorkingDir = regexp.MustCompile(`(?m)^\s*-\s*Your working directory:\s*(\S+)`)
	// reAntigravityExitCode matches the run_command exit header of a GENERIC record.
	reAntigravityExitCode = regexp.MustCompile(`Command exited with code\s+(-?\d+)`)
	// reAntigravityT3Context drops the thread reference block T3 Code prepends to a reply;
	// the referenced thread is metadata, not something the user typed.
	reAntigravityT3Context = regexp.MustCompile(`(?s)<t3_context\b[^>]*>.*?</t3_context>`)
	// reAntigravityCitations drops quote plumbing that only repeats earlier assistant text.
	reAntigravityCitations = regexp.MustCompile(`(?s)<assistant_citations>.*?</assistant_citations>`)
	// reAntigravitySettings drops setting-change notices appended by the harness.
	reAntigravitySettings = regexp.MustCompile(`(?s)<USER_SETTINGS_CHANGE>.*?</USER_SETTINGS_CHANGE>`)
	// reAntigravityBanner strips leading attachment and thread notices, never mid-text ones.
	reAntigravityBanner = regexp.MustCompile(`\A(?:\s*\[(?:T3 Code|Thread|Review comment|Image|File):[^\]\n]*\]\s*)+`)
)

// antigravityArgKeys lists, in priority order, the tool argument keys that name the
// target of a call. File bodies and edit payloads never reach the indexed summary.
var antigravityArgKeys = []string{
	"Path", "CommandLine", "Command", "query", "Query", "pattern", "Pattern",
	"url", "URL", "ServerName", "ToolName", "toolSummary", "Action", "TaskId", "task", "title",
}

// AntigravitySummary mirrors one row of brain-adjacent conversation_summaries.db.
type AntigravitySummary struct {
	Title                string
	Preview              string
	Workspace            string
	ParentConversationID string
	UpdatedAt            string
}

// AntigravityParser parses Antigravity transcripts: JSONL step records under
// brain/<conversation-id>/.system_generated/logs/transcript_full.jsonl.
type AntigravityParser struct{}

// NewAntigravityParser returns a parser for the "antigravity" agent provider.
func NewAntigravityParser() *AntigravityParser { return &AntigravityParser{} }

// Agent reports the provider id used by discovery and indexing.
func (p *AntigravityParser) Agent() string { return "antigravity" }

var _ ProviderParser = (*AntigravityParser)(nil)

// antigravityRecord is the shared envelope of every transcript line. Payload fields of
// all record types live flat on the record, matching the writer.
type antigravityRecord struct {
	Type      string                `json:"type"`
	CreatedAt string                `json:"created_at"`
	Source    string                `json:"source"`
	Status    string                `json:"status"`
	StepIndex *int                  `json:"step_index"`
	Content   string                `json:"content"`
	Model     string                `json:"model"`
	Error     string                `json:"error"`
	ToolCalls []antigravityToolCall `json:"tool_calls"`
	// Thinking is deliberately not decoded: it stays reachable verbatim through
	// sessions_read(raw=true) and would otherwise dwarf the indexed text.
}

type antigravityToolCall struct {
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

// Parse normalizes Antigravity steps into session metadata and events, resuming at
// opts.StartOffset so a live transcript is only read once per append.
func (p *AntigravityParser) Parse(src SourceFile, opts ParseOptions) (*model.ParseResult, error) {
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

	var (
		startedAt     string
		updatedAt     string
		workspace     string
		fallbackTitle string
		seenStep      = opts.StartStep - 1
	)

	// assignStep keeps Antigravity's own step_index when it is sane and otherwise
	// continues from the highest index seen, which also survives the rare
	// non-monotonic transcript.
	assignStep := func(rec *antigravityRecord) int {
		idx := -1
		if rec.StepIndex != nil && *rec.StepIndex >= 0 {
			idx = *rec.StepIndex
		}
		if idx < 0 {
			idx = seenStep + 1
		}
		if idx > seenStep {
			seenStep = idx
		}
		return idx
	}

	emit := func(offset int64, line []byte, step int, ev model.Event) {
		ev.SessionID = sess.SessionID
		ev.StepIndex = step
		ev.ByteOffset = offset
		ev.ByteLen = int64(len(line))
		res.Events = append(res.Events, ev)
	}

	newOffset, err := ScanJSONLLines(src.TranscriptPath, opts.StartOffset, func(offset int64, line []byte) error {
		var rec antigravityRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			// A truncated tail or corrupted write must not hide later records.
			return nil
		}
		step := assignStep(&rec)

		createdAt := NormalizeTimestamp(rec.CreatedAt)
		if createdAt != "" {
			if startedAt == "" || createdAt < startedAt {
				startedAt = createdAt
			}
			if createdAt > updatedAt {
				updatedAt = createdAt
			}
		}

		switch rec.Type {
		case "USER_INPUT":
			if workspace == "" {
				if m := reAntigravityWorkingDir.FindStringSubmatch(rec.Content); m != nil {
					workspace = NormalizeWorkspace(m[1])
				}
			}
			text := antigravityUserText(rec.Content)
			if text == "" {
				return nil
			}
			if fallbackTitle == "" {
				fallbackTitle = antigravityTitle(text)
			}
			if sess.Preview == "" {
				sess.Preview = MakePreview(text)
			}
			emit(offset, line, step, model.Event{
				CreatedAt:    createdAt,
				Source:       "user",
				EventType:    "USER_INPUT",
				TextClean:    TruncateMiddle(text, MaxEventTextBytes),
				FilesTouched: ExtractPathsAndIDs(text),
			})

		case "PLANNER_RESPONSE":
			content := strings.TrimSpace(rec.Content)
			names := make([]string, 0, len(rec.ToolCalls))
			summaries := make([]string, 0, len(rec.ToolCalls))
			argsBlob := make([]string, 0, len(rec.ToolCalls))
			argsBudget := antigravityMaxArgsTotal
			for _, call := range rec.ToolCalls {
				callLine, args := antigravityCallSummary(call)
				if name := strings.TrimSpace(call.Name); name != "" {
					names = append(names, name)
				}
				summaries = append(summaries, callLine)
				if args != "" && argsBudget > 0 {
					clipped := clipUTF8(args, antigravityMaxArgsScan)
					argsBudget -= len(clipped)
					argsBlob = append(argsBlob, clipped)
				}
			}
			toolNames := JoinUniqueSpace(names)
			parts := make([]string, 0, 2)
			if content != "" {
				parts = append(parts, content)
			}
			if len(summaries) > 0 {
				parts = append(parts, "[tool calls] "+strings.Join(summaries, "\n"))
			}
			if len(parts) == 0 {
				// A thinking-only planner turn has no indexable text.
				return nil
			}
			emit(offset, line, step, model.Event{
				CreatedAt:    createdAt,
				Source:       "assistant",
				EventType:    "PLANNER_RESPONSE",
				Model:        strings.TrimSpace(rec.Model),
				TextClean:    TruncateMiddle(strings.Join(parts, "\n\n"), MaxEventTextBytes),
				ToolNames:    toolNames,
				FilesTouched: ExtractPathsAndIDs(content, strings.Join(argsBlob, "\n")),
			})

		case "GENERIC":
			content := strings.TrimSpace(rec.Content)
			errText := strings.TrimSpace(rec.Error)
			if errText == "" {
				errText = antigravityCommandError(content)
			}
			if content == "" && errText == "" {
				return nil
			}
			emit(offset, line, step, model.Event{
				CreatedAt:    createdAt,
				Source:       "tool",
				EventType:    "GENERIC",
				TextClean:    TruncateMiddle(content, MaxToolOutputBytes),
				FilesTouched: ExtractPathsAndIDs(content),
				ErrorText:    TruncateMiddle(errText, antigravityMaxErrorBytes),
			})

		case "CHECKPOINT":
			sess.HasCompaction = true
			content := strings.TrimSpace(rec.Content)
			if content == "" {
				return nil
			}
			emit(offset, line, step, model.Event{
				CreatedAt: createdAt,
				Source:    "compaction",
				EventType: "CHECKPOINT",
				TextClean: TruncateMiddle(content, MaxEventTextBytes),
			})

		case "ERROR_MESSAGE":
			errText := strings.TrimSpace(rec.Error)
			if errText == "" {
				errText = strings.TrimSpace(rec.Content)
			}
			text := strings.TrimSpace(strings.Join([]string{strings.TrimSpace(rec.Error), strings.TrimSpace(rec.Content)}, "\n"))
			emit(offset, line, step, model.Event{
				CreatedAt: createdAt,
				Source:    "error",
				EventType: "ERROR_MESSAGE",
				TextClean: TruncateMiddle(text, MaxToolOutputBytes),
				ErrorText: TruncateMiddle(errText, antigravityMaxErrorBytes),
			})

		case "SYSTEM_MESSAGE":
			text := StripBoilerplate(rec.Content)
			if text == "" {
				return nil
			}
			emit(offset, line, step, model.Event{
				CreatedAt: createdAt,
				Source:    "system",
				EventType: "SYSTEM_MESSAGE",
				TextClean: TruncateMiddle(text, MaxToolOutputBytes),
			})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	if sess.SessionID == "" {
		sess.SessionID = antigravitySessionIDFromPath(src.TranscriptPath)
	}
	if hint := NormalizeWorkspace(src.WorkspaceHint); hint != "" {
		sess.Workspace = hint
	} else {
		sess.Workspace = workspace
	}
	if hint := strings.TrimSpace(src.TitleHint); hint != "" {
		sess.Title = hint
		sess.TitleRank = 3
	} else if fallbackTitle != "" {
		sess.Title = fallbackTitle
		sess.TitleRank = 1
	}
	sess.ParentSessionID = strings.TrimSpace(src.ParentHint)
	hintUpdated := NormalizeTimestamp(src.UpdatedAtHint)
	if hintUpdated > updatedAt {
		sess.UpdatedAt = hintUpdated
	} else {
		sess.UpdatedAt = updatedAt
	}
	sess.StartedAt = startedAt
	sess.StepCount = seenStep + 1
	if sess.Preview == "" {
		sess.Preview = strings.TrimSpace(src.PreviewHint)
	}

	for i := range res.Events {
		res.Events[i].SessionID = sess.SessionID
	}

	res.Artifacts = antigravityArtifacts(sess.SessionID, src.ArtifactPaths)
	res.NewOffset = newOffset
	return res, nil
}

// antigravityUserText reduces a USER_INPUT payload to the actual reply. The lowercase
// <user_request> wrapper is extracted first so surrounding harness blocks (runtime info,
// workspace folders, settings changes) never reach the indexed text; StripBoilerplate
// then handles the remaining wrapper tags of both shapes.
func antigravityUserText(raw string) string {
	s := raw
	if m := reAntigravityUserRequest.FindStringSubmatch(s); m != nil {
		s = m[1]
	}
	s = reAntigravityBanner.ReplaceAllString(s, "")
	s = reAntigravityT3Context.ReplaceAllString(s, "")
	s = reAntigravityCitations.ReplaceAllString(s, "")
	s = reAntigravitySettings.ReplaceAllString(s, "")
	return StripBoilerplate(s)
}

// antigravityTitle builds the fallback session title from the first user turn.
func antigravityTitle(text string) string {
	s := strings.Join(strings.Fields(text), " ")
	if s == "" {
		return ""
	}
	return clipUTF8(s, antigravityMaxTitleBytes)
}

// antigravityCallSummary renders one tool call as "<name> <primary argument>" and
// returns the raw args payload for path extraction.
func antigravityCallSummary(call antigravityToolCall) (string, string) {
	name := strings.TrimSpace(call.Name)
	if name == "" {
		name = "tool"
	}
	raw := strings.TrimSpace(string(call.Args))
	if raw == "" || raw == "null" {
		return name, ""
	}
	value := ""
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(call.Args, &fields); err == nil {
		for _, key := range antigravityArgKeys {
			v, ok := fields[key]
			if !ok {
				continue
			}
			value = antigravityArgValue(v)
			if value != "" {
				break
			}
		}
	}
	if value == "" {
		return name, raw
	}
	return name + " " + value, raw
}

// antigravityArgValue flattens one argument value onto a single bounded line.
func antigravityArgValue(raw json.RawMessage) string {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return ""
	}
	var str string
	if err := json.Unmarshal(raw, &str); err == nil {
		s = str
	}
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return ""
	}
	return clipUTF8(s, antigravityMaxToolArgBytes)
}

// antigravityCommandError reports a failing run_command exit code from the record
// header. Only the preamble is scanned: an exit code echoed by the command output
// itself would otherwise be reported as a failure.
func antigravityCommandError(content string) string {
	if content == "" {
		return ""
	}
	header := content
	if len(header) > antigravityMaxCommandHeader {
		header = clipUTF8(header, antigravityMaxCommandHeader)
	}
	if i := strings.Index(header, "Command output:"); i > 0 {
		header = header[:i]
	}
	for _, line := range strings.Split(header, "\n") {
		m := reAntigravityExitCode.FindStringSubmatch(line)
		if m == nil || m[1] == "0" {
			continue
		}
		return clipUTF8(strings.TrimSpace(line), antigravityMaxErrorBytes)
	}
	return ""
}

// antigravitySessionIDFromPath derives the conversation id from
// brain/<conversation-id>/.system_generated/logs/transcript_full.jsonl.
func antigravitySessionIDFromPath(path string) string {
	s := strings.TrimSpace(path)
	if s == "" {
		return ""
	}
	s = filepath.ToSlash(s)
	const marker = "/.system_generated/"
	i := strings.LastIndex(s, marker)
	if i <= 0 {
		return ""
	}
	return filepath.Base(s[:i])
}

// antigravityArtifacts loads the markdown reports living next to a transcript.
func antigravityArtifacts(sessionID string, paths []string) []model.Artifact {
	if len(paths) == 0 {
		return nil
	}
	out := make([]model.Artifact, 0, len(paths))
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" || !strings.HasSuffix(strings.ToLower(p), ".md") {
			continue
		}
		info, err := os.Stat(p)
		if err != nil || info.IsDir() {
			continue
		}
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		out = append(out, model.Artifact{
			SessionID:    sessionID,
			ArtifactPath: p,
			Name:         filepath.Base(p),
			UpdatedAt:    info.ModTime().UTC().Format("2006-01-02T15:04:05.000Z"),
			FileMtimeNs:  info.ModTime().UnixNano(),
			FileSize:     info.Size(),
			Content:      TruncateMiddle(string(data), antigravityMaxArtifactBytes),
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// LoadAntigravitySummaries reads titles, previews and workspaces from an Antigravity
// conversation_summaries.db. The database is opened read-only and is optional: a
// missing or unreadable file yields an empty map because the transcript alone is
// enough to index a session.
func LoadAntigravitySummaries(dbPath string) map[string]AntigravitySummary {
	out := make(map[string]AntigravitySummary)
	path := strings.TrimSpace(dbPath)
	if path == "" {
		return out
	}
	if _, err := os.Stat(path); err != nil {
		return out
	}
	dsn := fmt.Sprintf("file:%s?mode=ro&_pragma=busy_timeout(2000)",
		strings.ReplaceAll(url.PathEscape(path), "%2F", "/"))
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return out
	}
	defer db.Close()

	rows, err := db.Query(`SELECT conversation_id, title, preview, workspace_uris,
		parent_conversation_id, last_modified_time FROM conversation_summaries`)
	if err != nil {
		return out
	}
	defer rows.Close()

	for rows.Next() {
		var (
			id, title, preview, uris, parent sql.NullString
			updated                          any
		)
		if err := rows.Scan(&id, &title, &preview, &uris, &parent, &updated); err != nil {
			continue
		}
		convID := strings.TrimSpace(id.String)
		if convID == "" {
			continue
		}
		out[convID] = AntigravitySummary{
			Title:                strings.TrimSpace(title.String),
			Preview:              strings.TrimSpace(preview.String),
			Workspace:            antigravityFirstWorkspace(uris.String),
			ParentConversationID: strings.TrimSpace(parent.String),
			UpdatedAt:            NormalizeTimestamp(antigravityValueString(updated)),
		}
	}
	return out
}

// antigravityFirstWorkspace normalizes the first entry of a workspace_uris JSON array.
func antigravityFirstWorkspace(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	var uris []string
	if err := json.Unmarshal([]byte(s), &uris); err == nil {
		for _, u := range uris {
			if w := NormalizeWorkspace(u); w != "" {
				return w
			}
		}
		return ""
	}
	return NormalizeWorkspace(strings.Trim(s, "[]\""))
}

// antigravityValueString stringifies a DATETIME column value whatever type the
// driver hands back (text, blob or parsed time).
func antigravityValueString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case []byte:
		return string(x)
	case time.Time:
		return x.UTC().Format(time.RFC3339Nano)
	default:
		return fmt.Sprint(x)
	}
}
