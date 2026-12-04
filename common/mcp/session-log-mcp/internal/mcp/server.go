// Package mcp implements a small newline-delimited JSON-RPC 2.0 server that
// exposes the session log index as MCP tools over stdio.
package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/daanqq/agent-config/common/mcp/session-log-mcp/internal/model"
	"github.com/daanqq/agent-config/common/mcp/session-log-mcp/internal/store"
)

const (
	defaultProtocolVersion = "2024-11-05"
	serverName             = "session-log-mcp"
	serverVersion          = "0.1.0"
)

// JSON-RPC 2.0 error codes used by this server.
const (
	codeParseError     = -32700
	codeInvalidRequest = -32600
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
)

// Backend is the surface the MCP server needs from the session log index.
// Implementations may block on the local SQLite database, so every call is
// serialized through the single-threaded Serve loop.
type Backend interface {
	EnsureFresh(ctx context.Context) error
	ListSessions(opts store.ListOptions) ([]model.Session, error)
	Search(opts store.SearchOptions) ([]model.SearchHit, error)
	ReadSession(opts store.ReadOptions) (*model.ReadSessionResult, error)
	QuerySQL(ctx context.Context, sqlText string, maxRows int) (*model.QueryResult, error)
}

// Server reads newline-delimited JSON-RPC messages and writes one response
// line per request that carries an id.
type Server struct {
	backend Backend
	reader  *bufio.Reader
	out     io.Writer
	errOut  io.Writer
}

// NewServer builds a server that reads MCP messages from in and writes
// responses to out. Diagnostics that are not part of the protocol (index
// refresh failures) go to errOut.
func NewServer(backend Backend, in io.Reader, out io.Writer, errOut io.Writer) *Server {
	if in == nil {
		in = bytes.NewReader(nil)
	}
	if out == nil {
		out = io.Discard
	}
	if errOut == nil {
		errOut = io.Discard
	}
	return &Server{
		backend: backend,
		reader:  bufio.NewReader(in),
		out:     out,
		errOut:  errOut,
	}
}

type readChunk struct {
	line []byte
	err  error
}

// Serve processes messages until the input is exhausted or ctx is cancelled.
// An EOF on input is a clean shutdown, not an error.
func (s *Server) Serve(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ch := make(chan readChunk, 1)
	go func() {
		defer close(ch)
		for {
			// ReadBytes avoids the 64 KiB token ceiling of bufio.Scanner: tool
			// arguments such as SQL queries can be arbitrarily large.
			line, readErr := s.reader.ReadBytes('\n')
			select {
			case ch <- readChunk{line: line, err: readErr}:
			case <-ctx.Done():
				return
			}
			if readErr != nil {
				return
			}
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case chunk, ok := <-ch:
			if !ok {
				return nil
			}
			if trimmed := bytes.TrimSpace(chunk.line); len(trimmed) > 0 {
				if err := s.handleMessage(ctx, trimmed); err != nil {
					return err
				}
			}
			if chunk.err != nil {
				if errors.Is(chunk.err, io.EOF) {
					return nil
				}
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return chunk.err
			}
		}
	}
}

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (s *Server) handleMessage(ctx context.Context, raw []byte) error {
	var req request
	if err := json.Unmarshal(raw, &req); err != nil {
		return s.writeError(nil, codeParseError, "parse error: "+err.Error())
	}
	// Notifications never get a response, including notifications this server
	// does not know about.
	if isNotification(req.ID) {
		return nil
	}
	if req.Method == "" {
		return s.writeError(req.ID, codeInvalidRequest, "invalid request: method is required")
	}

	switch req.Method {
	case "initialize":
		return s.handleInitialize(req)
	case "ping":
		return s.writeResult(req.ID, json.RawMessage(`{}`))
	case "tools/list":
		return s.handleToolsList(req)
	case "tools/call":
		return s.handleToolCall(ctx, req)
	default:
		return s.writeError(req.ID, codeMethodNotFound, "method not found: "+req.Method)
	}
}

func isNotification(id json.RawMessage) bool {
	trimmed := bytes.TrimSpace(id)
	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null"))
}

type initializeParams struct {
	ProtocolVersion string `json:"protocolVersion"`
}

type initializeCapabilities struct {
	Tools struct{} `json:"tools"`
}

type serverInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type initializeResult struct {
	ProtocolVersion string                 `json:"protocolVersion"`
	Capabilities    initializeCapabilities `json:"capabilities"`
	ServerInfo      serverInfo             `json:"serverInfo"`
}

var supportedProtocolVersions = map[string]bool{
	"2024-11-05": true,
	"2025-03-26": true,
	"2025-06-18": true,
}

func (s *Server) handleInitialize(req request) error {
	version := defaultProtocolVersion
	if len(req.Params) > 0 {
		var params initializeParams
		if err := json.Unmarshal(req.Params, &params); err == nil {
			if v := strings.TrimSpace(params.ProtocolVersion); supportedProtocolVersions[v] {
				version = v
			}
		}
	}
	data, err := json.Marshal(initializeResult{
		ProtocolVersion: version,
		Capabilities:    initializeCapabilities{},
		ServerInfo:      serverInfo{Name: serverName, Version: serverVersion},
	})
	if err != nil {
		return s.writeError(req.ID, codeInvalidRequest, err.Error())
	}
	return s.writeResult(req.ID, data)
}

func (s *Server) handleToolsList(req request) error {
	data, err := json.Marshal(toolListResult{Tools: toolCatalog})
	if err != nil {
		return s.writeError(req.ID, codeInvalidRequest, err.Error())
	}
	return s.writeResult(req.ID, data)
}

type callToolParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type textContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type callToolResult struct {
	Content []textContent `json:"content"`
	IsError bool          `json:"isError,omitempty"`
}

func (s *Server) handleToolCall(ctx context.Context, req request) error {
	var params callToolParams
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return s.writeError(req.ID, codeInvalidParams, "invalid params: "+err.Error())
		}
	}

	handler, ok := s.toolHandlers()[params.Name]
	if !ok {
		return s.writeError(req.ID, codeInvalidParams, fmt.Sprintf("unknown tool: %q", params.Name))
	}

	// A stale index still answers questions, so a refresh failure is only
	// reported on stderr and the query proceeds.
	if s.backend != nil {
		if err := s.backend.EnsureFresh(ctx); err != nil {
			fmt.Fprintf(s.errOut, "%s: index refresh failed: %v\n", serverName, err)
		}
	}

	value, err := handler(ctx, params.Arguments)
	if err != nil {
		return s.writeToolText(req.ID, err.Error(), true)
	}
	text, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return s.writeToolText(req.ID, "serialize result: "+err.Error(), true)
	}
	return s.writeToolText(req.ID, string(text), false)
}

func (s *Server) writeToolText(id json.RawMessage, text string, isError bool) error {
	data, err := json.Marshal(callToolResult{
		Content: []textContent{{Type: "text", Text: text}},
		IsError: isError,
	})
	if err != nil {
		return err
	}
	return s.writeResult(id, data)
}

func (s *Server) writeResult(id json.RawMessage, result json.RawMessage) error {
	return s.write(response{JSONRPC: "2.0", ID: id, Result: result})
}

func (s *Server) writeError(id json.RawMessage, code int, message string) error {
	if isNotification(id) {
		id = json.RawMessage("null")
	}
	return s.write(response{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: code, Message: message}})
}

func (s *Server) write(resp response) error {
	data, err := json.Marshal(resp)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	_, err = s.out.Write(data)
	return err
}

type toolHandler func(ctx context.Context, args json.RawMessage) (any, error)

func (s *Server) toolHandlers() map[string]toolHandler {
	return map[string]toolHandler{
		"sessions_list":   s.toolSessionsList,
		"sessions_search": s.toolSessionsSearch,
		"sessions_read":   s.toolSessionsRead,
		"sessions_query":  s.toolSessionsQuery,
	}
}

func decodeArgs(raw json.RawMessage, dst any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	return json.Unmarshal(trimmed, dst)
}

type sessionsListArgs struct {
	Workspace       string `json:"workspace"`
	Agent           string `json:"agent"`
	Since           string `json:"since"`
	Until           string `json:"until"`
	IncludeChildren bool   `json:"include_children"`
	OnlyCompacted   bool   `json:"only_compacted"`
	Limit           int    `json:"limit"`
}

func (s *Server) toolSessionsList(_ context.Context, raw json.RawMessage) (any, error) {
	var args sessionsListArgs
	if err := decodeArgs(raw, &args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}
	sessions, err := s.backend.ListSessions(store.ListOptions{
		Workspace:       args.Workspace,
		Agent:           args.Agent,
		Since:           args.Since,
		Until:           args.Until,
		IncludeChildren: args.IncludeChildren,
		OnlyCompacted:   args.OnlyCompacted,
		Limit:           args.Limit,
	})
	if err != nil {
		return nil, err
	}
	if sessions == nil {
		sessions = []model.Session{}
	}
	return sessions, nil
}

type sessionsSearchArgs struct {
	Query            string   `json:"query"`
	Workspace        string   `json:"workspace"`
	Agent            string   `json:"agent"`
	SessionID        string   `json:"session_id"`
	Types            []string `json:"types"`
	Since            string   `json:"since"`
	Until            string   `json:"until"`
	IncludeArtifacts *bool    `json:"include_artifacts"`
	Limit            int      `json:"limit"`
}

func (s *Server) toolSessionsSearch(_ context.Context, raw json.RawMessage) (any, error) {
	var args sessionsSearchArgs
	if err := decodeArgs(raw, &args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}
	query := strings.TrimSpace(args.Query)
	if query == "" {
		return nil, errors.New("query is required")
	}
	// Artifacts hold plans and reports, so they are searched by default.
	includeArtifacts := true
	if args.IncludeArtifacts != nil {
		includeArtifacts = *args.IncludeArtifacts
	}
	hits, err := s.backend.Search(store.SearchOptions{
		Query:            query,
		Workspace:        args.Workspace,
		Agent:            args.Agent,
		SessionID:        args.SessionID,
		EventTypes:       args.Types,
		Since:            args.Since,
		Until:            args.Until,
		IncludeArtifacts: includeArtifacts,
		Limit:            args.Limit,
	})
	if err != nil {
		return nil, err
	}
	if hits == nil {
		hits = []model.SearchHit{}
	}
	return hits, nil
}

type sessionsReadArgs struct {
	SessionID   string `json:"session_id"`
	FromStep    *int   `json:"from_step"`
	ToStep      *int   `json:"to_step"`
	Raw         bool   `json:"raw"`
	MaxRawBytes int    `json:"max_raw_bytes"`
}

func (s *Server) toolSessionsRead(_ context.Context, raw json.RawMessage) (any, error) {
	var args sessionsReadArgs
	if err := decodeArgs(raw, &args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}
	sessionID := strings.TrimSpace(args.SessionID)
	if sessionID == "" {
		return nil, errors.New("session_id is required")
	}
	fromStep := 0
	if args.FromStep != nil {
		fromStep = *args.FromStep
	}
	// A negative upper bound lets the store apply its default window size from
	// from_step onward, which is what an omitted to_step means.
	toStep := -1
	if args.ToStep != nil {
		toStep = *args.ToStep
	}
	result, err := s.backend.ReadSession(store.ReadOptions{
		SessionID:   sessionID,
		FromStep:    fromStep,
		ToStep:      toStep,
		Raw:         args.Raw,
		MaxRawBytes: args.MaxRawBytes,
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

type sessionsQueryArgs struct {
	SQL     string `json:"sql"`
	MaxRows int    `json:"max_rows"`
}

func (s *Server) toolSessionsQuery(ctx context.Context, raw json.RawMessage) (any, error) {
	var args sessionsQueryArgs
	if err := decodeArgs(raw, &args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}
	sqlText := strings.TrimSpace(args.SQL)
	if sqlText == "" {
		return nil, errors.New("sql is required")
	}
	return s.backend.QuerySQL(ctx, sqlText, args.MaxRows)
}

type toolDefinition struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

type toolListResult struct {
	Tools []toolDefinition `json:"tools"`
}

var toolCatalog = []toolDefinition{
	{
		Name: "sessions_list",
		Description: "List indexed agent sessions (antigravity, claude, pi, codex), newest first. " +
			"Use it to locate a session id before calling sessions_read or to check what was worked on in a workspace.",
		InputSchema: json.RawMessage(`{
  "type": "object",
  "properties": {
    "workspace": {"type": "string", "description": "Substring match on the session workspace path."},
    "agent": {"type": "string", "description": "Exact agent name: 'antigravity', 'claude', 'pi', or 'codex'."},
    "since": {"type": "string", "description": "Lower bound on session update time, ISO-8601 date or timestamp."},
    "until": {"type": "string", "description": "Upper bound on session update time, ISO-8601 date or timestamp."},
    "include_children": {"type": "boolean", "description": "Include subagent sessions. Default false."},
    "only_compacted": {"type": "boolean", "description": "Return only sessions that contain a compaction step."},
    "limit": {"type": "integer", "minimum": 1, "maximum": 200, "description": "Maximum sessions to return. Default 30."}
  },
  "additionalProperties": false
}`),
	},
	{
		Name: "sessions_search",
		Description: "Full-text FTS5 search over indexed session events and markdown artifacts across antigravity, claude, pi, and codex. " +
			"Use it to recall past decisions, tried approaches, or recover pre-compaction details after a CHECKPOINT compaction by passing session_id. " +
			"Prefer it over sessions_query for question answering: it ranks hits and returns snippets. " +
			"Current code, git state, and the live environment always take precedence over past session logs.",
		InputSchema: json.RawMessage(`{
  "type": "object",
  "properties": {
    "query": {"type": "string", "description": "FTS5 query. Literal phrases are quoted automatically if raw syntax fails."},
    "workspace": {"type": "string", "description": "Substring match on the session workspace path."},
    "agent": {"type": "string", "description": "Exact agent name: 'antigravity', 'claude', 'pi', or 'codex'."},
    "session_id": {"type": "string", "description": "Restrict the search to one session (including the current session after compaction)."},
    "types": {"type": "array", "items": {"type": "string"}, "description": "Filter by normalized source ('user', 'assistant', 'tool', 'compaction', 'error', 'system') or provider event_type (e.g. 'USER_INPUT', 'PLANNER_RESPONSE', 'CHECKPOINT', 'tool_result')."},
    "since": {"type": "string", "description": "Lower bound on the event or artifact timestamp."},
    "until": {"type": "string", "description": "Upper bound on the event or artifact timestamp."},
    "include_artifacts": {"type": "boolean", "description": "Also search markdown artifacts such as plans and reports. Default true."},
    "limit": {"type": "integer", "minimum": 1, "maximum": 100, "description": "Maximum hits to return. Default 20."}
  },
  "required": ["query"],
  "additionalProperties": false
}`),
	},
	{
		Name: "sessions_read",
		Description: "Read a contiguous step window of one indexed session transcript (antigravity, claude, pi, or codex), " +
			"optionally with the verbatim raw JSONL line of each step. Use it when a search snippet is not enough context " +
			"or to inspect exact earlier steps before compaction. Treat session logs as historical records, secondary to live code and git state.",
		InputSchema: json.RawMessage(`{
  "type": "object",
  "properties": {
    "session_id": {"type": "string", "description": "Session id from sessions_list or sessions_search."},
    "from_step": {"type": "integer", "minimum": 0, "description": "First step index to return. Default 0."},
    "to_step": {"type": "integer", "minimum": 0, "description": "Last step index to return. Default from_step + 19, capped at 100 steps."},
    "raw": {"type": "boolean", "description": "Include the raw transcript line for each step."},
    "max_raw_bytes": {"type": "integer", "minimum": 0, "description": "Byte budget per raw line. Default 32768, longer lines are truncated in the middle."}
  },
  "required": ["session_id"],
  "additionalProperties": false
}`),
	},
	{
		Name: "sessions_query",
		Description: `Run a read-only SELECT / WITH / EXPLAIN query against the SQLite session index. Current code, git state and live configuration take precedence over what an old session log says: treat session text as a historical record, not as the state of the repository today.

Tables and columns:
sessions(session_id, agent, profile, workspace, title, title_rank, preview, parent_session_id, started_at, updated_at, step_count, has_compaction, transcript_path, file_mtime_ns, file_size, parsed_offset)
events(id, session_id, step_index, created_at, source, event_type, model, text_clean, tool_names, files_touched, error_text, byte_offset, byte_len)
events_fts(session_id UNINDEXED, step_index UNINDEXED, text_clean, tool_names, files_touched, error_text) - external-content FTS5 table over events (join events e ON e.id = events_fts.rowid)
artifacts(id, session_id, artifact_path, name, updated_at, file_mtime_ns, file_size, content)
artifacts_fts(session_id UNINDEXED, artifact_path UNINDEXED, name, content) - external-content FTS5 table over artifacts (join artifacts a ON a.id = artifacts_fts.rowid)

Timestamps are fixed-width UTC ISO-8601 strings (YYYY-MM-DDTHH:MM:SS.000Z), so string comparison and BETWEEN work reliably. Writes, DDL and PRAGMA are rejected.`,
		InputSchema: json.RawMessage(`{
  "type": "object",
  "properties": {
    "sql": {"type": "string", "description": "A single read-only SELECT, WITH or EXPLAIN statement."},
    "max_rows": {"type": "integer", "minimum": 1, "maximum": 500, "description": "Maximum rows to return. Default 100, values above 500 are clamped to 500."}
  },
  "required": ["sql"],
  "additionalProperties": false
}`),
	},
}
