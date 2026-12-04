package model

// Session represents metadata and indexing state for a single agent conversation log.
type Session struct {
	SessionID       string `json:"session_id"`
	Agent           string `json:"agent"`
	Profile         string `json:"profile,omitempty"`
	Workspace       string `json:"workspace,omitempty"`
	Title           string `json:"title,omitempty"`
	TitleRank       int    `json:"-"` // 0=none, 1=fallback/summary, 2=ai-title, 3=explicit rename/hint
	Preview         string `json:"preview,omitempty"`
	ParentSessionID string `json:"parent_session_id,omitempty"`
	StartedAt       string `json:"started_at,omitempty"`
	UpdatedAt       string `json:"updated_at,omitempty"`
	StepCount       int    `json:"step_count"`
	HasCompaction   bool   `json:"has_compaction"`
	TranscriptPath  string `json:"transcript_path"`
	FileMtimeNs     int64  `json:"-"`
	FileSize        int64  `json:"-"`
}

// Event represents a normalized step/turn extracted from an immutable JSONL transcript.
type Event struct {
	SessionID    string `json:"session_id"`
	StepIndex    int    `json:"step_index"`
	CreatedAt    string `json:"created_at,omitempty"`
	Source       string `json:"source"`
	EventType    string `json:"type"`
	Model        string `json:"model,omitempty"`
	TextClean    string `json:"text,omitempty"`
	ToolNames    string `json:"tool_names,omitempty"`
	FilesTouched string `json:"files_touched,omitempty"`
	ErrorText    string `json:"error,omitempty"`
	ByteOffset   int64  `json:"-"`
	ByteLen      int64  `json:"-"`
}

// Artifact represents a markdown or report file associated with a session (e.g. Antigravity brain/*.md).
type Artifact struct {
	SessionID    string `json:"session_id"`
	ArtifactPath string `json:"artifact_path"`
	Name         string `json:"name"`
	UpdatedAt    string `json:"updated_at,omitempty"`
	FileMtimeNs  int64  `json:"-"`
	FileSize     int64  `json:"-"`
	Content      string `json:"content,omitempty"`
}

// ParseResult holds the incrementally or fully parsed output for one session file.
type ParseResult struct {
	Session   Session
	Events    []Event
	Artifacts []Artifact
	NewOffset int64
}

// SearchHit represents a ranked FTS5 match across session events or artifacts.
type SearchHit struct {
	Kind       string  `json:"kind"` // "event" or "artifact"
	SessionID  string  `json:"session_id"`
	Agent      string  `json:"agent"`
	Workspace  string  `json:"workspace,omitempty"`
	Title      string  `json:"title,omitempty"`
	StepIndex  *int    `json:"step_index,omitempty"`
	Artifact   string  `json:"artifact_path,omitempty"`
	CreatedAt  string  `json:"created_at,omitempty"`
	Source     string  `json:"source,omitempty"`
	EventType  string  `json:"type,omitempty"`
	ToolNames  string  `json:"tool_names,omitempty"`
	Snippet    string  `json:"snippet"`
	Rank       float64 `json:"rank"`
}

// ReadEvent is returned by sessions_read, optionally carrying the verbatim raw JSONL line.
type ReadEvent struct {
	StepIndex    int    `json:"step_index"`
	CreatedAt    string `json:"created_at,omitempty"`
	Source       string `json:"source"`
	EventType    string `json:"type"`
	Model        string `json:"model,omitempty"`
	Text         string `json:"text,omitempty"`
	ToolNames    string `json:"tool_names,omitempty"`
	FilesTouched string `json:"files_touched,omitempty"`
	Error        string `json:"error,omitempty"`
	Raw          string `json:"raw,omitempty"`
	RawTruncated bool   `json:"raw_truncated,omitempty"`
}

// ReadSessionResult is the response payload for sessions_read.
type ReadSessionResult struct {
	Session   Session     `json:"session"`
	FromStep  int         `json:"from_step"`
	ToStep    int         `json:"to_step"`
	Events    []ReadEvent `json:"events"`
	Artifacts []string    `json:"artifacts,omitempty"`
}

// QueryResult is the response payload for sessions_query.
type QueryResult struct {
	Columns   []string `json:"columns"`
	Rows      [][]any  `json:"rows"`
	RowCount  int      `json:"row_count"`
	Truncated bool     `json:"truncated"`
}

// IndexStats summarizes what is currently stored in the SQLite index.
type IndexStats struct {
	DBPath          string         `json:"db_path"`
	DBSizeBytes     int64          `json:"db_size_bytes"`
	TotalSessions   int            `json:"total_sessions"`
	TotalEvents     int            `json:"total_events"`
	TotalArtifacts  int            `json:"total_artifacts"`
	SessionsByAgent map[string]int `json:"sessions_by_agent"`
}
