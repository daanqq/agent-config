package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/daanqq/agent-config/common/mcp/session-log-mcp/internal/model"
	"github.com/daanqq/agent-config/common/mcp/session-log-mcp/internal/store"
)

type fakeBackend struct {
	ensureFreshCalls int
	ensureFreshErr   error

	listCalls  int
	listOpts   store.ListOptions
	listResult []model.Session
	listErr    error

	searchCalls  int
	searchOpts   store.SearchOptions
	searchResult []model.SearchHit
	searchErr    error

	readCalls  int
	readOpts   store.ReadOptions
	readResult *model.ReadSessionResult
	readErr    error

	queryCalls   int
	querySQL     string
	queryMaxRows int
	queryResult  *model.QueryResult
	queryErr     error
}

func (f *fakeBackend) EnsureFresh(context.Context) error {
	f.ensureFreshCalls++
	return f.ensureFreshErr
}

func (f *fakeBackend) ListSessions(opts store.ListOptions) ([]model.Session, error) {
	f.listCalls++
	f.listOpts = opts
	return f.listResult, f.listErr
}

func (f *fakeBackend) Search(opts store.SearchOptions) ([]model.SearchHit, error) {
	f.searchCalls++
	f.searchOpts = opts
	return f.searchResult, f.searchErr
}

func (f *fakeBackend) ReadSession(opts store.ReadOptions) (*model.ReadSessionResult, error) {
	f.readCalls++
	f.readOpts = opts
	return f.readResult, f.readErr
}

func (f *fakeBackend) QuerySQL(_ context.Context, sqlText string, maxRows int) (*model.QueryResult, error) {
	f.queryCalls++
	f.querySQL = sqlText
	f.queryMaxRows = maxRows
	return f.queryResult, f.queryErr
}

type testResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *rpcError       `json:"error"`
}

func runServer(t *testing.T, backend Backend, input string) (string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	srv := NewServer(backend, strings.NewReader(input), &out, &errOut)
	if err := srv.Serve(context.Background()); err != nil {
		t.Fatalf("Serve() error = %v", err)
	}
	return out.String(), errOut.String()
}

// messages renders one JSON-RPC message per line.
func messages(t *testing.T, msgs ...any) string {
	t.Helper()
	var b strings.Builder
	for _, msg := range msgs {
		data, err := json.Marshal(msg)
		if err != nil {
			t.Fatalf("marshal message: %v", err)
		}
		b.Write(data)
		b.WriteByte('\n')
	}
	return b.String()
}

func decodeResponses(t *testing.T, out string) []testResponse {
	t.Helper()
	trimmed := strings.TrimSpace(out)
	if trimmed == "" {
		return nil
	}
	var resps []testResponse
	for _, line := range strings.Split(trimmed, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var resp testResponse
		if err := json.Unmarshal([]byte(line), &resp); err != nil {
			t.Fatalf("decode response %q: %v", line, err)
		}
		if resp.JSONRPC != "2.0" {
			t.Fatalf("response jsonrpc = %q, want 2.0", resp.JSONRPC)
		}
		resps = append(resps, resp)
	}
	return resps
}

func callTool(t *testing.T, backend Backend, name string, args any) (callToolResult, string) {
	t.Helper()
	params := map[string]any{"name": name}
	if args != nil {
		params["arguments"] = args
	}
	out, errOut := runServer(t, backend, messages(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      7,
		"method":  "tools/call",
		"params":  params,
	}))
	resps := decodeResponses(t, out)
	if len(resps) != 1 {
		t.Fatalf("got %d responses, want 1: %q", len(resps), out)
	}
	if resps[0].Error != nil {
		t.Fatalf("unexpected JSON-RPC error: %+v", resps[0].Error)
	}
	var result callToolResult
	if err := json.Unmarshal(resps[0].Result, &result); err != nil {
		t.Fatalf("decode tool result: %v", err)
	}
	if len(result.Content) != 1 || result.Content[0].Type != "text" {
		t.Fatalf("unexpected content: %+v", result.Content)
	}
	return result, errOut
}

func TestInitialize(t *testing.T) {
	tests := []struct {
		name string
		msg  map[string]any
		want string
	}{
		{
			name: "echoes client protocol version",
			msg: map[string]any{
				"jsonrpc": "2.0", "id": 1, "method": "initialize",
				"params": map[string]any{"protocolVersion": "2025-06-18"},
			},
			want: "2025-06-18",
		},
		{
			name: "falls back to default without params",
			msg:  map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize"},
			want: defaultProtocolVersion,
		},
		{
			name: "falls back to default for empty version",
			msg: map[string]any{
				"jsonrpc": "2.0", "id": 1, "method": "initialize",
				"params": map[string]any{"protocolVersion": "  "},
			},
			want: defaultProtocolVersion,
		},
		{
			name: "falls back to default for unsupported version",
			msg: map[string]any{
				"jsonrpc": "2.0", "id": 1, "method": "initialize",
				"params": map[string]any{"protocolVersion": "2099-01-01"},
			},
			want: defaultProtocolVersion,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out, _ := runServer(t, &fakeBackend{}, messages(t, tc.msg))
			resps := decodeResponses(t, out)
			if len(resps) != 1 {
				t.Fatalf("got %d responses, want 1", len(resps))
			}
			if resps[0].Error != nil {
				t.Fatalf("unexpected error: %+v", resps[0].Error)
			}
			var result struct {
				ProtocolVersion string         `json:"protocolVersion"`
				Capabilities    map[string]any `json:"capabilities"`
				ServerInfo      struct {
					Name    string `json:"name"`
					Version string `json:"version"`
				} `json:"serverInfo"`
			}
			if err := json.Unmarshal(resps[0].Result, &result); err != nil {
				t.Fatalf("decode result: %v", err)
			}
			if result.ProtocolVersion != tc.want {
				t.Errorf("protocolVersion = %q, want %q", result.ProtocolVersion, tc.want)
			}
			if _, ok := result.Capabilities["tools"]; !ok {
				t.Errorf("capabilities.tools missing: %v", result.Capabilities)
			}
			if result.ServerInfo.Name != "session-log-mcp" || result.ServerInfo.Version != "0.1.0" {
				t.Errorf("serverInfo = %+v", result.ServerInfo)
			}
		})
	}
}

func TestNotificationsAreSilent(t *testing.T) {
	backend := &fakeBackend{}
	out, errOut := runServer(t, backend, messages(t,
		map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"},
		map[string]any{"jsonrpc": "2.0", "id": nil, "method": "tools/list"},
		map[string]any{"jsonrpc": "2.0", "method": "some/unknownNotification", "params": map[string]any{"x": 1}},
		map[string]any{"jsonrpc": "2.0", "id": 3, "method": "ping"},
	))
	if out == "" {
		t.Fatal("expected the ping response, got no output")
	}
	resps := decodeResponses(t, out)
	if len(resps) != 1 {
		t.Fatalf("got %d responses, want only the ping response: %q", len(resps), out)
	}
	if string(resps[0].ID) != "3" {
		t.Errorf("response id = %s, want 3", resps[0].ID)
	}
	if errOut != "" {
		t.Errorf("unexpected stderr output: %q", errOut)
	}
}

func TestPing(t *testing.T) {
	out, _ := runServer(t, &fakeBackend{}, messages(t, map[string]any{"jsonrpc": "2.0", "id": "abc", "method": "ping"}))
	resps := decodeResponses(t, out)
	if len(resps) != 1 {
		t.Fatalf("got %d responses, want 1", len(resps))
	}
	if string(resps[0].ID) != `"abc"` {
		t.Errorf("id = %s, want \"abc\"", resps[0].ID)
	}
	if got := strings.TrimSpace(string(resps[0].Result)); got != "{}" {
		t.Errorf("result = %s, want {}", got)
	}
}

func TestToolsList(t *testing.T) {
	out, _ := runServer(t, &fakeBackend{}, messages(t, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"}))
	resps := decodeResponses(t, out)
	if len(resps) != 1 {
		t.Fatalf("got %d responses, want 1", len(resps))
	}
	if resps[0].Error != nil {
		t.Fatalf("unexpected error: %+v", resps[0].Error)
	}
	var result toolListResult
	if err := json.Unmarshal(resps[0].Result, &result); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	if len(result.Tools) != 4 {
		t.Fatalf("got %d tools, want 4", len(result.Tools))
	}

	wantNames := []string{"sessions_list", "sessions_search", "sessions_read", "sessions_query"}
	wantRequired := map[string][]string{
		"sessions_list":   nil,
		"sessions_search": {"query"},
		"sessions_read":   {"session_id"},
		"sessions_query":  {"sql"},
	}
	seen := map[string]bool{}
	for i, tool := range result.Tools {
		if tool.Name != wantNames[i] {
			t.Errorf("tool[%d] = %q, want %q", i, tool.Name, wantNames[i])
		}
		seen[tool.Name] = true
		if tool.Description == "" {
			t.Errorf("%s: empty description", tool.Name)
		}
		if strings.Contains(tool.Description, "\u2014") {
			t.Errorf("%s: description contains an em dash", tool.Name)
		}

		var schema struct {
			Type       string                     `json:"type"`
			Properties map[string]json.RawMessage `json:"properties"`
			Required   []string                   `json:"required"`
		}
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
			t.Fatalf("%s: inputSchema is not valid JSON: %v", tool.Name, err)
		}
		if schema.Type != "object" {
			t.Errorf("%s: schema type = %q, want object", tool.Name, schema.Type)
		}
		if len(schema.Properties) == 0 {
			t.Errorf("%s: schema has no properties", tool.Name)
		}
		if got, want := len(schema.Required), len(wantRequired[tool.Name]); got != want {
			t.Errorf("%s: %d required fields, want %d", tool.Name, got, want)
		}
		for _, req := range wantRequired[tool.Name] {
			if !containsString(schema.Required, req) {
				t.Errorf("%s: required field %q missing", tool.Name, req)
			}
			if _, ok := schema.Properties[req]; !ok {
				t.Errorf("%s: required field %q has no schema", tool.Name, req)
			}
		}
		for _, prop := range []string{"workspace", "agent", "since", "until", "include_children", "only_compacted", "limit"} {
			if tool.Name != "sessions_list" {
				continue
			}
			if _, ok := schema.Properties[prop]; !ok {
				t.Errorf("%s: property %q missing", tool.Name, prop)
			}
		}
	}
	for _, name := range wantNames {
		if !seen[name] {
			t.Errorf("tool %q missing", name)
		}
	}

	queryTool := result.Tools[3]
	for _, want := range []string{"sessions", "events", "events_fts", "artifacts", "artifacts_fts", "session_id", "text_clean", "artifact_path", "git"} {
		if !strings.Contains(queryTool.Description, want) {
			t.Errorf("sessions_query description does not mention %q", want)
		}
	}

	searchProps := json.RawMessage(result.Tools[1].InputSchema)
	for _, prop := range []string{"query", "workspace", "agent", "session_id", "types", "since", "until", "include_artifacts", "limit"} {
		if !strings.Contains(string(searchProps), `"`+prop+`"`) {
			t.Errorf("sessions_search schema does not mention %q", prop)
		}
	}
	readProps := string(result.Tools[2].InputSchema)
	for _, prop := range []string{"session_id", "from_step", "to_step", "raw", "max_raw_bytes"} {
		if !strings.Contains(readProps, `"`+prop+`"`) {
			t.Errorf("sessions_read schema does not mention %q", prop)
		}
	}
	queryProps := string(result.Tools[3].InputSchema)
	for _, prop := range []string{"sql", "max_rows"} {
		if !strings.Contains(queryProps, `"`+prop+`"`) {
			t.Errorf("sessions_query schema does not mention %q", prop)
		}
	}
}

func containsString(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

func TestSessionsList(t *testing.T) {
	backend := &fakeBackend{
		listResult: []model.Session{
			{SessionID: "s1", Agent: "claude", Workspace: "/home/user/echat", StepCount: 12},
		},
	}
	result, errOut := callTool(t, backend, "sessions_list", map[string]any{
		"workspace":        "echat",
		"agent":            "claude",
		"since":            "2026-01-01",
		"until":            "2026-02-01",
		"include_children": true,
		"only_compacted":   true,
		"limit":            5,
	})
	if result.IsError {
		t.Fatalf("unexpected isError: %s", result.Content[0].Text)
	}
	if errOut != "" {
		t.Errorf("unexpected stderr output: %q", errOut)
	}
	if backend.ensureFreshCalls != 1 {
		t.Errorf("EnsureFresh calls = %d, want 1", backend.ensureFreshCalls)
	}
	want := store.ListOptions{
		Workspace:       "echat",
		Agent:           "claude",
		Since:           "2026-01-01",
		Until:           "2026-02-01",
		IncludeChildren: true,
		OnlyCompacted:   true,
		Limit:           5,
	}
	if backend.listOpts != want {
		t.Errorf("ListOptions = %+v, want %+v", backend.listOpts, want)
	}
	var sessions []model.Session
	if err := json.Unmarshal([]byte(result.Content[0].Text), &sessions); err != nil {
		t.Fatalf("decode text payload: %v", err)
	}
	if len(sessions) != 1 || sessions[0].SessionID != "s1" {
		t.Errorf("sessions = %+v", sessions)
	}
}

func TestSessionsListDefaultsAndEmptyResult(t *testing.T) {
	backend := &fakeBackend{}
	result, _ := callTool(t, backend, "sessions_list", nil)
	if result.IsError {
		t.Fatalf("unexpected isError: %s", result.Content[0].Text)
	}
	if backend.listOpts != (store.ListOptions{}) {
		t.Errorf("ListOptions = %+v, want zero value", backend.listOpts)
	}
	if got := strings.TrimSpace(result.Content[0].Text); got != "[]" {
		t.Errorf("empty result text = %q, want []", got)
	}
}

func TestSessionsSearch(t *testing.T) {
	step4 := 4
	backend := &fakeBackend{
		searchResult: []model.SearchHit{
			{Kind: "event", SessionID: "s1", Agent: "claude", StepIndex: &step4, Snippet: "[needle]"},
		},
	}
	result, _ := callTool(t, backend, "sessions_search", map[string]any{
		"query":      "  needle  ",
		"workspace":  "echat",
		"agent":      "claude",
		"session_id": "s1",
		"types":      []string{"user_message", "assistant_message"},
		"since":      "2026-01-01",
		"until":      "2026-02-01",
		"limit":      3,
	})
	if result.IsError {
		t.Fatalf("unexpected isError: %s", result.Content[0].Text)
	}
	if backend.searchOpts.Query != "needle" {
		t.Errorf("Query = %q, want trimmed needle", backend.searchOpts.Query)
	}
	if !backend.searchOpts.IncludeArtifacts {
		t.Error("IncludeArtifacts = false, want default true")
	}
	if len(backend.searchOpts.EventTypes) != 2 || backend.searchOpts.EventTypes[0] != "user_message" {
		t.Errorf("EventTypes = %v", backend.searchOpts.EventTypes)
	}
	if backend.searchOpts.Workspace != "echat" || backend.searchOpts.Agent != "claude" ||
		backend.searchOpts.SessionID != "s1" || backend.searchOpts.Limit != 3 {
		t.Errorf("SearchOptions = %+v", backend.searchOpts)
	}
	var hits []model.SearchHit
	if err := json.Unmarshal([]byte(result.Content[0].Text), &hits); err != nil {
		t.Fatalf("decode text payload: %v", err)
	}
	if len(hits) != 1 || hits[0].Snippet != "[needle]" {
		t.Errorf("hits = %+v", hits)
	}

	backend = &fakeBackend{}
	if _, _ = callTool(t, backend, "sessions_search", map[string]any{"query": "x", "include_artifacts": false}); backend.searchOpts.IncludeArtifacts {
		t.Error("IncludeArtifacts = true, want explicit false")
	}
}

func TestSessionsSearchValidation(t *testing.T) {
	backend := &fakeBackend{}
	result, _ := callTool(t, backend, "sessions_search", map[string]any{"query": "   "})
	if !result.IsError {
		t.Fatal("expected isError for empty query")
	}
	if !strings.Contains(result.Content[0].Text, "query is required") {
		t.Errorf("message = %q", result.Content[0].Text)
	}
	if backend.searchCalls != 0 {
		t.Errorf("Search calls = %d, want 0", backend.searchCalls)
	}

	result, _ = callTool(t, backend, "sessions_search", map[string]any{"limit": 5})
	if !result.IsError || !strings.Contains(result.Content[0].Text, "query is required") {
		t.Errorf("missing query: isError = %v, text = %q", result.IsError, result.Content[0].Text)
	}

	result, _ = callTool(t, backend, "sessions_search", map[string]any{"query": "x", "limit": "many"})
	if !result.IsError || !strings.Contains(result.Content[0].Text, "invalid arguments") {
		t.Errorf("wrong argument type: isError = %v, text = %q", result.IsError, result.Content[0].Text)
	}
}

func TestSessionsRead(t *testing.T) {
	backend := &fakeBackend{
		readResult: &model.ReadSessionResult{
			Session:  model.Session{SessionID: "s1", Agent: "codex", StepCount: 3},
			FromStep: 2,
			ToStep:   4,
			Events: []model.ReadEvent{
				{StepIndex: 2, Source: "assistant", EventType: "assistant_message", Text: "hi", Raw: "{...}"},
			},
			Artifacts: []string{"brain/task.md"},
		},
	}
	result, _ := callTool(t, backend, "sessions_read", map[string]any{
		"session_id":    " s1 ",
		"from_step":     2,
		"to_step":       4,
		"raw":           true,
		"max_raw_bytes": 1024,
	})
	if result.IsError {
		t.Fatalf("unexpected isError: %s", result.Content[0].Text)
	}
	want := store.ReadOptions{SessionID: "s1", FromStep: 2, ToStep: 4, Raw: true, MaxRawBytes: 1024}
	if backend.readOpts != want {
		t.Errorf("ReadOptions = %+v, want %+v", backend.readOpts, want)
	}
	var payload model.ReadSessionResult
	if err := json.Unmarshal([]byte(result.Content[0].Text), &payload); err != nil {
		t.Fatalf("decode text payload: %v", err)
	}
	if payload.Session.SessionID != "s1" || len(payload.Events) != 1 || payload.Events[0].Raw != "{...}" {
		t.Errorf("payload = %+v", payload)
	}
}

func TestSessionsReadDefaults(t *testing.T) {
	backend := &fakeBackend{readResult: &model.ReadSessionResult{Session: model.Session{SessionID: "s1"}}}
	if result, _ := callTool(t, backend, "sessions_read", map[string]any{"session_id": "s1"}); result.IsError {
		t.Fatalf("unexpected isError: %s", result.Content[0].Text)
	}
	// to_step = -1 lets the store pick the default window size from from_step.
	want := store.ReadOptions{SessionID: "s1", FromStep: 0, ToStep: -1}
	if backend.readOpts != want {
		t.Errorf("ReadOptions = %+v, want %+v", backend.readOpts, want)
	}

	backend = &fakeBackend{}
	result, _ := callTool(t, backend, "sessions_read", map[string]any{})
	if !result.IsError || !strings.Contains(result.Content[0].Text, "session_id is required") {
		t.Errorf("missing session_id: isError = %v, text = %q", result.IsError, result.Content[0].Text)
	}
	if backend.readCalls != 0 {
		t.Errorf("ReadSession calls = %d, want 0", backend.readCalls)
	}
}

func TestSessionsQuery(t *testing.T) {
	backend := &fakeBackend{
		queryResult: &model.QueryResult{
			Columns:  []string{"session_id", "step_count"},
			Rows:     [][]any{{"s1", int64(12)}},
			RowCount: 1,
		},
	}
	result, _ := callTool(t, backend, "sessions_query", map[string]any{
		"sql":      " SELECT session_id FROM sessions ",
		"max_rows": 50,
	})
	if result.IsError {
		t.Fatalf("unexpected isError: %s", result.Content[0].Text)
	}
	if backend.querySQL != "SELECT session_id FROM sessions" {
		t.Errorf("QuerySQL text = %q, want trimmed SQL", backend.querySQL)
	}
	if backend.queryMaxRows != 50 {
		t.Errorf("maxRows = %d, want 50", backend.queryMaxRows)
	}
	var payload model.QueryResult
	if err := json.Unmarshal([]byte(result.Content[0].Text), &payload); err != nil {
		t.Fatalf("decode text payload: %v", err)
	}
	if payload.RowCount != 1 || payload.Columns[0] != "session_id" {
		t.Errorf("payload = %+v", payload)
	}

	backend = &fakeBackend{queryResult: &model.QueryResult{}}
	if result, _ := callTool(t, backend, "sessions_query", map[string]any{"sql": "SELECT 1"}); result.IsError {
		t.Fatalf("unexpected isError: %s", result.Content[0].Text)
	}
	if backend.queryMaxRows != 0 {
		t.Errorf("maxRows = %d, want 0 to let the store apply its default", backend.queryMaxRows)
	}
}

func TestSessionsQueryValidation(t *testing.T) {
	backend := &fakeBackend{}
	result, _ := callTool(t, backend, "sessions_query", map[string]any{"sql": "  \n "})
	if !result.IsError || !strings.Contains(result.Content[0].Text, "sql is required") {
		t.Errorf("empty sql: isError = %v, text = %q", result.IsError, result.Content[0].Text)
	}
	if backend.queryCalls != 0 {
		t.Errorf("QuerySQL calls = %d, want 0", backend.queryCalls)
	}

	backend = &fakeBackend{queryErr: errors.New("only read-only SELECT / WITH / EXPLAIN queries are allowed")}
	result, _ = callTool(t, backend, "sessions_query", map[string]any{"sql": "DELETE FROM sessions"})
	if !result.IsError || !strings.Contains(result.Content[0].Text, "read-only") {
		t.Errorf("backend error: isError = %v, text = %q", result.IsError, result.Content[0].Text)
	}
}

func TestToolExecutionErrorBecomesToolError(t *testing.T) {
	backend := &fakeBackend{listErr: errors.New("database is locked")}
	result, _ := callTool(t, backend, "sessions_list", nil)
	if !result.IsError {
		t.Fatal("expected isError for backend failure")
	}
	if !strings.Contains(result.Content[0].Text, "database is locked") {
		t.Errorf("text = %q", result.Content[0].Text)
	}
}

func TestEnsureFreshFailureIsLoggedAndQueryProceeds(t *testing.T) {
	backend := &fakeBackend{
		ensureFreshErr: errors.New("scan failed"),
		listResult:     []model.Session{{SessionID: "s1"}},
	}
	result, errOut := callTool(t, backend, "sessions_list", nil)
	if result.IsError {
		t.Fatalf("query should proceed on refresh failure: %s", result.Content[0].Text)
	}
	if backend.ensureFreshCalls != 1 {
		t.Errorf("EnsureFresh calls = %d, want 1", backend.ensureFreshCalls)
	}
	if !strings.Contains(errOut, "scan failed") {
		t.Errorf("stderr = %q, want the refresh failure", errOut)
	}
}

func TestUnknownTool(t *testing.T) {
	backend := &fakeBackend{}
	in := messages(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      7,
		"method":  "tools/call",
		"params":  map[string]any{"name": "sessions_delete", "arguments": map[string]any{}},
	})
	out, _ := runServer(t, backend, in)
	resps := decodeResponses(t, out)
	if len(resps) != 1 || resps[0].Error == nil {
		t.Fatalf("expected JSON-RPC error for unknown tool, got %+v", resps)
	}
	if resps[0].Error.Code != codeInvalidParams {
		t.Errorf("error code = %d, want %d", resps[0].Error.Code, codeInvalidParams)
	}
	if !strings.Contains(resps[0].Error.Message, "unknown tool") {
		t.Errorf("message = %q", resps[0].Error.Message)
	}
	if backend.ensureFreshCalls != 0 {
		t.Errorf("EnsureFresh calls = %d, want 0 for an unknown tool", backend.ensureFreshCalls)
	}
}

func TestServeUnblocksOnContextCancel(t *testing.T) {
	pr, pw := io.Pipe()
	defer pw.Close()
	defer pr.Close()

	ctx, cancel := context.WithCancel(context.Background())
	srv := NewServer(&fakeBackend{}, pr, io.Discard, io.Discard)
	done := make(chan error, 1)
	go func() {
		done <- srv.Serve(ctx)
	}()

	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Serve error = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Serve stayed blocked on open stdin after context cancellation")
	}
}

func TestUnknownMethod(t *testing.T) {
	out, _ := runServer(t, &fakeBackend{}, messages(t, map[string]any{"jsonrpc": "2.0", "id": 2, "method": "resources/list"}))
	resps := decodeResponses(t, out)
	if len(resps) != 1 {
		t.Fatalf("got %d responses, want 1", len(resps))
	}
	if resps[0].Error == nil || resps[0].Error.Code != codeMethodNotFound {
		t.Fatalf("error = %+v, want code %d", resps[0].Error, codeMethodNotFound)
	}
	if string(resps[0].ID) != "2" {
		t.Errorf("id = %s, want 2", resps[0].ID)
	}
}

func TestMissingMethod(t *testing.T) {
	out, _ := runServer(t, &fakeBackend{}, messages(t, map[string]any{"jsonrpc": "2.0", "id": 4}))
	resps := decodeResponses(t, out)
	if len(resps) != 1 {
		t.Fatalf("got %d responses, want 1", len(resps))
	}
	if resps[0].Error == nil || resps[0].Error.Code != codeInvalidRequest {
		t.Fatalf("error = %+v, want code %d", resps[0].Error, codeInvalidRequest)
	}
}

func TestInvalidJSON(t *testing.T) {
	out, _ := runServer(t, &fakeBackend{}, "{\"jsonrpc\": \"2.0\", \"method\": \n")
	resps := decodeResponses(t, out)
	if len(resps) != 1 {
		t.Fatalf("got %d responses, want 1", len(resps))
	}
	if resps[0].Error == nil || resps[0].Error.Code != codeParseError {
		t.Fatalf("error = %+v, want code %d", resps[0].Error, codeParseError)
	}
	if got := strings.TrimSpace(string(resps[0].ID)); got != "null" {
		t.Errorf("id = %s, want null", got)
	}
}

func TestInvalidParamsOnToolCall(t *testing.T) {
	out, _ := runServer(t, &fakeBackend{}, messages(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params":  "not-an-object",
	}))
	resps := decodeResponses(t, out)
	if len(resps) != 1 {
		t.Fatalf("got %d responses, want 1", len(resps))
	}
	if resps[0].Error == nil || resps[0].Error.Code != codeInvalidParams {
		t.Fatalf("error = %+v, want code %d", resps[0].Error, codeInvalidParams)
	}
}

func TestLargeMessageExceedsScannerLimit(t *testing.T) {
	bigSQL := "SELECT '" + strings.Repeat("a", 128*1024) + "'"
	backend := &fakeBackend{queryResult: &model.QueryResult{Columns: []string{"x"}}}
	result, _ := callTool(t, backend, "sessions_query", map[string]any{"sql": bigSQL})
	if result.IsError {
		t.Fatalf("unexpected isError: %s", result.Content[0].Text[:min(200, len(result.Content[0].Text))])
	}
	if len(backend.querySQL) != len(bigSQL) {
		t.Errorf("SQL length = %d, want %d", len(backend.querySQL), len(bigSQL))
	}
}

func TestMultipleMessagesAndMissingTrailingNewline(t *testing.T) {
	out, _ := runServer(t, &fakeBackend{}, `{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n"+
		`{"jsonrpc":"2.0","id":2,"method":"ping"}`)
	resps := decodeResponses(t, out)
	if len(resps) != 2 {
		t.Fatalf("got %d responses, want 2: %q", len(resps), out)
	}
}

func TestBlankLinesAreIgnored(t *testing.T) {
	out, _ := runServer(t, &fakeBackend{}, "\n\n   \n"+`{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n\n")
	resps := decodeResponses(t, out)
	if len(resps) != 1 {
		t.Fatalf("got %d responses, want 1: %q", len(resps), out)
	}
}

func TestServeStopsOnCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	srv := NewServer(&fakeBackend{}, strings.NewReader(""), io.Discard, io.Discard)
	err := srv.Serve(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Serve() error = %v, want context.Canceled", err)
	}
}

func TestServeReturnsReadError(t *testing.T) {
	srv := NewServer(&fakeBackend{}, errReader{}, io.Discard, io.Discard)
	err := srv.Serve(context.Background())
	if err == nil || !strings.Contains(err.Error(), "broken input") {
		t.Fatalf("Serve() error = %v, want the read failure", err)
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("broken input") }
