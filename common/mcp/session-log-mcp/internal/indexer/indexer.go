package indexer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/daanqq/agent-config/common/mcp/session-log-mcp/internal/model"
	"github.com/daanqq/agent-config/common/mcp/session-log-mcp/internal/parser"
	"github.com/daanqq/agent-config/common/mcp/session-log-mcp/internal/store"
)

const (
	defaultMinSyncInterval = 3 * time.Second
	defaultBatchSize       = 128
)

// SyncStats reports work performed during a Sync run.
type SyncStats struct {
	Discovered       int   `json:"discovered"`
	IndexedFull      int   `json:"indexed_full"`
	IndexedInc       int   `json:"indexed_incremental"`
	SkippedUnchanged int   `json:"skipped_unchanged"`
	TitlesUpdated    int   `json:"titles_updated,omitempty"`
	PrunedSessions   int   `json:"pruned_sessions,omitempty"`
	PrunedArtifacts  int   `json:"pruned_artifacts,omitempty"`
	Errors           int   `json:"errors"`
	DurationMs       int64 `json:"duration_ms"`
}

// Config configures an Indexer instance.
type Config struct {
	HomeDir         string
	Workers         int
	MinSyncInterval time.Duration
	// Providers optionally restricts indexing to a subset (empty = all 4 providers).
	Providers []string
}

// Indexer discovers and incrementally indexes transcripts across Antigravity, Claude, Pi, and Codex.
// It also implements mcp.Backend by combining lazy EnsureFresh with Store queries.
type Indexer struct {
	store           *store.Store
	homeDir         string
	workers         int
	minSyncInterval time.Duration
	enabled         map[string]bool
	parsers         map[string]parser.ProviderParser

	mu       sync.Mutex
	lastSync time.Time
}

// New creates a new Indexer backed by st.
func New(st *store.Store, cfg Config) *Indexer {
	home := cfg.HomeDir
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	workers := cfg.Workers
	if workers <= 0 {
		workers = runtime.NumCPU()
		if workers > 8 {
			workers = 8
		}
		if workers < 2 {
			workers = 2
		}
	}
	minInterval := cfg.MinSyncInterval
	if minInterval == 0 {
		minInterval = defaultMinSyncInterval
	}
	enabled := map[string]bool{
		"antigravity": true,
		"claude":      true,
		"pi":          true,
		"codex":       true,
	}
	if len(cfg.Providers) > 0 {
		enabled = make(map[string]bool, len(cfg.Providers))
		for _, p := range cfg.Providers {
			enabled[strings.ToLower(strings.TrimSpace(p))] = true
		}
	}

	return &Indexer{
		store:           st,
		homeDir:         home,
		workers:         workers,
		minSyncInterval: minInterval,
		enabled:         enabled,
		parsers: map[string]parser.ProviderParser{
			"antigravity": parser.NewAntigravityParser(),
			"claude":      parser.NewClaudeParser(),
			"pi":          parser.NewPiParser(),
			"codex":       parser.NewCodexParser(),
		},
	}
}

func (ix *Indexer) acquireFileLock(ctx context.Context, nonBlocking bool) (*os.File, bool, error) {
	lockPath := ix.store.DBPath() + ".lock"
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, err
	}
	if nonBlocking {
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			f.Close()
			if errors.Is(err, syscall.EWOULDBLOCK) {
				return nil, false, nil
			}
			return nil, false, err
		}
		return f, true, nil
	}

	// Poll LOCK_NB with a short interval so SIGINT/SIGTERM cancellation unblocks promptly.
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return f, true, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			f.Close()
			return nil, false, err
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, false, ctx.Err()
		case <-ticker.C:
		}
	}
}

func releaseFileLock(f *os.File) {
	if f == nil {
		return
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	_ = f.Close()
}

// EnsureFresh runs an incremental sync if minSyncInterval has elapsed since the last sync.
// In read-only mode or when another process already holds the sync lock, it returns cleanly.
func (ix *Indexer) EnsureFresh(ctx context.Context) error {
	if ix.store.IsReadOnly() {
		return nil
	}
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if !ix.lastSync.IsZero() && time.Since(ix.lastSync) < ix.minSyncInterval {
		return nil
	}
	lockFile, acquired, err := ix.acquireFileLock(ctx, true)
	if err != nil {
		return err
	}
	if !acquired {
		// Another process is actively syncing; serve immediately from current WAL snapshot.
		return nil
	}
	defer releaseFileLock(lockFile)

	_, err = ix.syncLocked(ctx)
	if err == nil {
		ix.lastSync = time.Now()
	}
	return err
}

// Sync forces an immediate incremental sync across all enabled providers.
func (ix *Indexer) Sync(ctx context.Context) (*SyncStats, error) {
	if ix.store.IsReadOnly() {
		return &SyncStats{}, nil
	}
	ix.mu.Lock()
	defer ix.mu.Unlock()

	lockFile, _, err := ix.acquireFileLock(ctx, false)
	if err != nil {
		return nil, err
	}
	defer releaseFileLock(lockFile)

	stats, err := ix.syncLocked(ctx)
	if err == nil {
		ix.lastSync = time.Now()
	}
	return stats, err
}

// Backend forwarding methods (satisfies internal/mcp.Backend).
func (ix *Indexer) ListSessions(opts store.ListOptions) ([]model.Session, error) {
	return ix.store.ListSessions(opts)
}

func (ix *Indexer) Search(opts store.SearchOptions) ([]model.SearchHit, error) {
	return ix.store.Search(opts)
}

func (ix *Indexer) ReadSession(opts store.ReadOptions) (*model.ReadSessionResult, error) {
	return ix.store.ReadSession(opts)
}

func (ix *Indexer) QuerySQL(ctx context.Context, sqlText string, maxRows int) (*model.QueryResult, error) {
	return ix.store.QuerySQL(ctx, sqlText, maxRows)
}

type parseJob struct {
	src         parser.SourceFile
	opts        parser.ParseOptions
	incremental bool
}

type parseOutput struct {
	res         *model.ParseResult
	incremental bool
	err         error
}

type discoveryResult struct {
	sources         []parser.SourceFile
	scannedAgents   map[string]bool
	keepTranscripts map[string]map[string]bool
	keepArtifacts   map[string]map[string]bool
}

func (ix *Indexer) syncLocked(ctx context.Context) (*SyncStats, error) {
	start := time.Now()
	stats := &SyncStats{}

	indexedFiles, err := ix.store.IndexedFilesByPath()
	if err != nil {
		return nil, fmt.Errorf("load indexed files: %w", err)
	}
	indexedArtifacts, err := ix.store.IndexedArtifactsByPath()
	if err != nil {
		return nil, fmt.Errorf("load indexed artifacts: %w", err)
	}

	disc := ix.discoverAll()
	sources := deduplicateSources(disc.sources)
	stats.Discovered = len(sources)

	var jobs []parseJob
	titleUpdates := make(map[string]string)

	for _, src := range sources {
		prev, exists := indexedFiles[src.TranscriptPath]

		// Filter artifact paths to only new/changed ones.
		var changedArtifacts []string
		for _, ap := range src.ArtifactPaths {
			info, err := os.Stat(ap)
			if err != nil || info.IsDir() {
				continue
			}
			if prevMtime, ok := indexedArtifacts[ap]; !ok || prevMtime != info.ModTime().UnixNano() {
				changedArtifacts = append(changedArtifacts, ap)
			}
		}

		transcriptUnchanged := exists && prev.FileMtimeNs == src.MtimeNs && prev.FileSize == src.Size
		if transcriptUnchanged && len(changedArtifacts) == 0 {
			if src.TitleHint != "" && src.TitleHint != prev.Title {
				titleUpdates[prev.SessionID] = src.TitleHint
			}
			stats.SkippedUnchanged++
			continue
		}

		if exists && prev.SessionID != "" {
			// Preserve the canonical session_id from the initial header parse (e.g. Pi files
			// whose header id differs from the filename suffix).
			src.SessionID = prev.SessionID
		}

		src.ArtifactPaths = changedArtifacts

		// Incremental append is safe only when the file strictly grew (not rewritten in place to the same size)
		// or only artifacts changed, and not for Codex (whose parser state depends on earlier session_meta/call_id records).
		canIncremental := exists &&
			prev.ParsedOffset > 0 &&
			src.Size >= prev.ParsedOffset &&
			(src.Size > prev.FileSize || (transcriptUnchanged && len(changedArtifacts) > 0)) &&
			(src.Agent != "codex" || (transcriptUnchanged && len(changedArtifacts) > 0))

		if canIncremental {
			jobs = append(jobs, parseJob{
				src: src,
				opts: parser.ParseOptions{
					StartOffset: prev.ParsedOffset,
					StartStep:   prev.StepCount,
				},
				incremental: true,
			})
		} else {
			jobs = append(jobs, parseJob{
				src:         src,
				opts:        parser.ParseOptions{StartOffset: 0, StartStep: 0},
				incremental: false,
			})
		}
	}

	if len(titleUpdates) > 0 {
		if err := ix.store.UpdateSessionTitles(titleUpdates); err == nil {
			stats.TitlesUpdated = len(titleUpdates)
		}
	}

	var firstErr error
	if len(jobs) > 0 {
		jobCh := make(chan parseJob, min(len(jobs), ix.workers*4))
		outCh := make(chan parseOutput, min(len(jobs), ix.workers*4))

		var wg sync.WaitGroup
		numWorkers := min(ix.workers, len(jobs))
		for i := 0; i < numWorkers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for j := range jobCh {
					if ctx.Err() != nil {
						return
					}
					p := ix.parsers[j.src.Agent]
					if p == nil {
						continue
					}
					res, err := p.Parse(j.src, j.opts)
					outCh <- parseOutput{res: res, incremental: j.incremental, err: err}
				}
			}()
		}

		go func() {
			defer close(jobCh)
			for _, j := range jobs {
				select {
				case <-ctx.Done():
					return
				case jobCh <- j:
				}
			}
		}()

		go func() {
			wg.Wait()
			close(outCh)
		}()

		batch := make([]*model.ParseResult, 0, defaultBatchSize)
		batchIdx := make(map[string]int, defaultBatchSize)
		batchInc := make(map[string]bool, defaultBatchSize)
		type bestVer struct {
			mtime int64
			size  int64
			path  string
		}
		discoveredPaths := make(map[string]bool, len(sources))
		for _, src := range sources {
			discoveredPaths[src.TranscriptPath] = true
		}
		// Pre-seed bestSeen from indexed files. Drop missing paths only when the agent's roots
		// were scanned cleanly (no EACCES/walk errors), so a partial scan never lets an older
		// duplicate overwrite a live newer copy in an unreadable subtree.
		bestSeen := make(map[string]bestVer, len(indexedFiles))
		for path, prev := range indexedFiles {
			if prev.SessionID == "" {
				continue
			}
			if disc.scannedAgents[prev.Agent] && !discoveredPaths[path] {
				continue
			}
			bestSeen[prev.SessionID] = bestVer{mtime: prev.FileMtimeNs, size: prev.FileSize, path: path}
		}
		flush := func() error {
			if len(batch) == 0 {
				return nil
			}
			err := ix.store.UpsertParsedSessions(batch, batchInc)
			if err != nil {
				// Fall back to per-session writes so one failing record cannot poison the batch.
				var lastErr error
				for _, item := range batch {
					oneInc := map[string]bool{item.Session.SessionID: batchInc[item.Session.SessionID]}
					if oneErr := ix.store.UpsertParsedSessions([]*model.ParseResult{item}, oneInc); oneErr != nil {
						stats.Errors++
						lastErr = oneErr
					}
				}
				err = lastErr
			}
			batch = batch[:0]
			clear(batchIdx)
			clear(batchInc)
			return err
		}

		for out := range outCh {
			if out.err != nil {
				stats.Errors++
				continue
			}
			if out.res == nil || out.res.Session.SessionID == "" {
				continue
			}
			sid := out.res.Session.SessionID
			ver := bestVer{mtime: out.res.Session.FileMtimeNs, size: out.res.Session.FileSize, path: out.res.Session.TranscriptPath}
			if prev, ok := bestSeen[sid]; ok && prev.path != ver.path {
				if ver.mtime < prev.mtime || (ver.mtime == prev.mtime && ver.size <= prev.size) {
					continue
				}
			}
			bestSeen[sid] = ver
			if out.incremental {
				stats.IndexedInc++
			} else {
				stats.IndexedFull++
			}
			if idx, inBatch := batchIdx[sid]; inBatch {
				batch[idx] = out.res
			} else {
				batchIdx[sid] = len(batch)
				batch = append(batch, out.res)
			}
			batchInc[sid] = out.incremental
			if len(batch) >= defaultBatchSize {
				if err := flush(); err != nil && firstErr == nil {
					firstErr = err
				}
			}
		}
		if err := flush(); err != nil && firstErr == nil {
			firstErr = err
		}
	}

	// Prune deleted transcripts and artifacts only for providers whose roots were scanned cleanly.
	if ctx.Err() == nil {
		for agent, ok := range disc.scannedAgents {
			if !ok {
				continue
			}
			prunedSess, prunedArt, pErr := ix.store.PruneAgentMissing(agent, disc.keepTranscripts[agent], disc.keepArtifacts[agent])
			if pErr == nil {
				stats.PrunedSessions += prunedSess
				stats.PrunedArtifacts += prunedArt
			}
		}
	}

	stats.DurationMs = time.Since(start).Milliseconds()
	return stats, firstErr
}

// deduplicateSources collapses duplicate SessionIDs across roots (matching sessions PK)
// by preferring the newest/largest file.
func deduplicateSources(sources []parser.SourceFile) []parser.SourceFile {
	byKey := make(map[string]int, len(sources))
	out := make([]parser.SourceFile, 0, len(sources))
	for _, src := range sources {
		if src.SessionID == "" {
			out = append(out, src)
			continue
		}
		key := src.SessionID
		if idx, exists := byKey[key]; exists {
			prev := out[idx]
			if src.MtimeNs > prev.MtimeNs || (src.MtimeNs == prev.MtimeNs && src.Size > prev.Size) {
				out[idx] = src
			}
			continue
		}
		byKey[key] = len(out)
		out = append(out, src)
	}
	return out
}

func (ix *Indexer) discoverAll() discoveryResult {
	res := discoveryResult{
		scannedAgents:   make(map[string]bool),
		keepTranscripts: make(map[string]map[string]bool),
		keepArtifacts:   make(map[string]map[string]bool),
	}
	record := func(agent string, items []parser.SourceFile, scanned bool) {
		res.sources = append(res.sources, items...)
		if !scanned {
			return
		}
		res.scannedAgents[agent] = true
		kt := make(map[string]bool, len(items))
		ka := make(map[string]bool)
		for _, it := range items {
			kt[it.TranscriptPath] = true
			for _, ap := range it.ArtifactPaths {
				ka[ap] = true
			}
		}
		res.keepTranscripts[agent] = kt
		res.keepArtifacts[agent] = ka
	}

	if ix.enabled["antigravity"] {
		items, scanned := ix.discoverAntigravity()
		record("antigravity", items, scanned)
	}
	if ix.enabled["claude"] {
		items, scanned := ix.discoverClaude()
		record("claude", items, scanned)
	}
	if ix.enabled["pi"] {
		items, scanned := ix.discoverPi()
		record("pi", items, scanned)
	}
	if ix.enabled["codex"] {
		items, scanned := ix.discoverCodex()
		record("codex", items, scanned)
	}
	return res
}

func (ix *Indexer) discoverAntigravity() ([]parser.SourceFile, bool) {
	type agRoot struct {
		profile string
		baseDir string
	}
	var roots []agRoot
	scanned := false
	hadReadErr := false

	t3Base := filepath.Join(ix.homeDir, ".t3", "userdata", "providers", "antigravity")
	if entries, err := os.ReadDir(t3Base); err == nil {
		scanned = true
		for _, e := range entries {
			if !e.IsDir() || strings.HasSuffix(e.Name(), "-helper") {
				continue
			}
			acpDir := filepath.Join(t3Base, e.Name(), "antigravity-acp")
			if info, err := os.Stat(filepath.Join(acpDir, "brain")); err == nil && info.IsDir() {
				roots = append(roots, agRoot{profile: e.Name(), baseDir: acpDir})
			} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
				hadReadErr = true
			}
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		hadReadErr = true
	}

	cliDir := filepath.Join(ix.homeDir, ".gemini", "antigravity-cli")
	if info, err := os.Stat(filepath.Join(cliDir, "brain")); err == nil && info.IsDir() {
		scanned = true
		roots = append(roots, agRoot{profile: "cli", baseDir: cliDir})
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		hadReadErr = true
	}

	var out []parser.SourceFile
	for _, r := range roots {
		summaries := parser.LoadAntigravitySummaries(filepath.Join(r.baseDir, "conversation_summaries.db"))
		brainDir := filepath.Join(r.baseDir, "brain")
		convEntries, err := os.ReadDir(brainDir)
		if err != nil {
			hadReadErr = true
			continue
		}
		for _, ce := range convEntries {
			if !ce.IsDir() {
				continue
			}
			convID := ce.Name()
			convDir := filepath.Join(brainDir, convID)
			transcriptPath := filepath.Join(convDir, ".system_generated", "logs", "transcript_full.jsonl")
			info, err := os.Stat(transcriptPath)
			if err != nil {
				if !errors.Is(err, fs.ErrNotExist) {
					hadReadErr = true
				}
				continue
			}
			if info.IsDir() || info.Size() == 0 {
				continue
			}

			arts, artErr := discoverAntigravityArtifacts(convDir)
			if artErr {
				hadReadErr = true
			}
			src := parser.SourceFile{
				Agent:          "antigravity",
				Profile:        r.profile,
				SessionID:      convID,
				TranscriptPath: transcriptPath,
				ArtifactPaths:  arts,
				MtimeNs:        info.ModTime().UnixNano(),
				Size:           info.Size(),
			}
			if sum, ok := summaries[convID]; ok {
				src.TitleHint = sum.Title
				src.PreviewHint = sum.Preview
				src.WorkspaceHint = sum.Workspace
				src.ParentHint = sum.ParentConversationID
				src.UpdatedAtHint = sum.UpdatedAt
			}
			out = append(out, src)
		}
	}
	return out, scanned && !hadReadErr
}

func discoverAntigravityArtifacts(convDir string) ([]string, bool) {
	var paths []string
	hadErr := false
	if entries, err := os.ReadDir(convDir); err == nil {
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
				paths = append(paths, filepath.Join(convDir, e.Name()))
			}
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		hadErr = true
	}
	scratchDir := filepath.Join(convDir, "scratch")
	if info, err := os.Stat(scratchDir); err == nil && info.IsDir() {
		_ = filepath.WalkDir(scratchDir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				hadErr = true
				return nil
			}
			if d.IsDir() {
				rel, _ := filepath.Rel(scratchDir, p)
				if rel != "." && strings.Count(rel, string(os.PathSeparator)) >= 2 {
					return filepath.SkipDir
				}
				return nil
			}
			if strings.HasSuffix(strings.ToLower(d.Name()), ".md") {
				paths = append(paths, p)
			}
			return nil
		})
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		hadErr = true
	}
	return paths, hadErr
}

func (ix *Indexer) discoverClaude() ([]parser.SourceFile, bool) {
	root := filepath.Join(ix.homeDir, ".claude", "projects")
	projectDirs, err := os.ReadDir(root)
	if err != nil {
		return nil, false
	}

	var out []parser.SourceFile
	hadReadErr := false
	for _, pd := range projectDirs {
		if !pd.IsDir() {
			continue
		}
		slug := pd.Name()
		// Skip ephemeral title-generation utility runs.
		if strings.HasPrefix(slug, "-tmp-t3code-claude-title-") {
			continue
		}
		projDir := filepath.Join(root, slug)
		entries, err := os.ReadDir(projDir)
		if err != nil {
			hadReadErr = true
			continue
		}
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".jsonl") {
				sid := strings.TrimSuffix(e.Name(), ".jsonl")
				fullPath := filepath.Join(projDir, e.Name())
				info, err := os.Stat(fullPath)
				if err != nil {
					if !errors.Is(err, fs.ErrNotExist) {
						hadReadErr = true
					}
					continue
				}
				if info.Size() == 0 {
					continue
				}
				src := parser.SourceFile{
					Agent:          "claude",
					SessionID:      sid,
					TranscriptPath: fullPath,
					TitleHint:      readClaudeCustomTitle(filepath.Join(projDir, sid, "custom-title.json")),
					MtimeNs:        info.ModTime().UnixNano(),
					Size:           info.Size(),
				}
				out = append(out, src)
				continue
			}

			// Discover subagents/<agent-hex>.jsonl inside session directories.
			if e.IsDir() {
				parentID := e.Name()
				subDir := filepath.Join(projDir, parentID, "subagents")
				subEntries, err := os.ReadDir(subDir)
				if err != nil {
					if !errors.Is(err, fs.ErrNotExist) {
						hadReadErr = true
					}
					continue
				}
				for _, se := range subEntries {
					if se.IsDir() || !strings.HasSuffix(se.Name(), ".jsonl") {
						continue
					}
					fullPath := filepath.Join(subDir, se.Name())
					info, err := os.Stat(fullPath)
					if err != nil {
						if !errors.Is(err, fs.ErrNotExist) {
							hadReadErr = true
						}
						continue
					}
					if info.Size() == 0 {
						continue
					}
					subID := parentID + "/" + strings.TrimSuffix(se.Name(), ".jsonl")
					out = append(out, parser.SourceFile{
						Agent:          "claude",
						Profile:        "subagent",
						SessionID:      subID,
						ParentHint:     parentID,
						TranscriptPath: fullPath,
						MtimeNs:        info.ModTime().UnixNano(),
						Size:           info.Size(),
					})
				}
			}
		}
	}
	return out, !hadReadErr
}

func readClaudeCustomTitle(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var obj struct {
		CustomTitle string `json:"customTitle"`
		Title       string `json:"title"`
	}
	if err := json.Unmarshal(data, &obj); err != nil {
		return ""
	}
	if obj.CustomTitle != "" {
		return obj.CustomTitle
	}
	return obj.Title
}

func (ix *Indexer) discoverPi() ([]parser.SourceFile, bool) {
	var out []parser.SourceFile
	scanned := false
	hadReadErr := false

	// Primary sessions: ~/.pi/agent/sessions/<encoded-cwd>/*.jsonl
	sessionsRoot := filepath.Join(ix.homeDir, ".pi", "agent", "sessions")
	if dirs, err := os.ReadDir(sessionsRoot); err == nil {
		scanned = true
		for _, d := range dirs {
			if !d.IsDir() {
				continue
			}
			subDir := filepath.Join(sessionsRoot, d.Name())
			files, err := os.ReadDir(subDir)
			if err != nil {
				hadReadErr = true
				continue
			}
			for _, f := range files {
				if f.IsDir() || !strings.HasSuffix(f.Name(), ".jsonl") {
					continue
				}
				fullPath := filepath.Join(subDir, f.Name())
				info, err := os.Stat(fullPath)
				if err != nil {
					if !errors.Is(err, fs.ErrNotExist) {
						hadReadErr = true
					}
					continue
				}
				if info.Size() == 0 {
					continue
				}
				out = append(out, parser.SourceFile{
					Agent:          "pi",
					SessionID:      extractPiSessionID(f.Name()),
					TranscriptPath: fullPath,
					MtimeNs:        info.ModTime().UnixNano(),
					Size:           info.Size(),
				})
			}
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		hadReadErr = true
	}

	// Subagent sessions: ~/.pi/agent/subagent-sessions/*.jsonl
	subRoot := filepath.Join(ix.homeDir, ".pi", "agent", "subagent-sessions")
	if files, err := os.ReadDir(subRoot); err == nil {
		scanned = true
		for _, f := range files {
			if f.IsDir() || !strings.HasSuffix(f.Name(), ".jsonl") {
				continue
			}
			fullPath := filepath.Join(subRoot, f.Name())
			info, err := os.Stat(fullPath)
			if err != nil {
				if !errors.Is(err, fs.ErrNotExist) {
					hadReadErr = true
				}
				continue
			}
			if info.Size() == 0 {
				continue
			}
			out = append(out, parser.SourceFile{
				Agent:          "pi",
				Profile:        "subagent",
				SessionID:      extractPiSessionID(f.Name()),
				TranscriptPath: fullPath,
				MtimeNs:        info.ModTime().UnixNano(),
				Size:           info.Size(),
			})
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		hadReadErr = true
	}

	return out, scanned && !hadReadErr
}

func extractPiSessionID(filename string) string {
	stem := strings.TrimSuffix(filename, ".jsonl")
	if idx := strings.LastIndex(stem, "_"); idx >= 0 && idx+1 < len(stem) {
		return stem[idx+1:]
	}
	return stem
}

var reUUIDSuffix = regexp.MustCompile(`([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})$`)

func (ix *Indexer) discoverCodex() ([]parser.SourceFile, bool) {
	codexDir := filepath.Join(ix.homeDir, ".codex")
	titles := parser.LoadCodexTitles(filepath.Join(codexDir, "session_index.jsonl"))

	roots := []struct {
		dir     string
		profile string
	}{
		{filepath.Join(codexDir, "sessions"), ""},
		{filepath.Join(codexDir, "archived_sessions"), "archived"},
	}

	var out []parser.SourceFile
	scanned := false
	hadReadErr := false
	for _, r := range roots {
		if _, err := os.Stat(r.dir); err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				hadReadErr = true
			}
			continue
		}
		scanned = true
		_ = filepath.WalkDir(r.dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				hadReadErr = true
				return nil
			}
			if d.IsDir() {
				return nil
			}
			if !strings.HasSuffix(d.Name(), ".jsonl") {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				if !errors.Is(err, fs.ErrNotExist) {
					hadReadErr = true
				}
				return nil
			}
			if info.Size() == 0 {
				return nil
			}
			sid := extractCodexSessionID(d.Name())
			out = append(out, parser.SourceFile{
				Agent:          "codex",
				Profile:        r.profile,
				SessionID:      sid,
				TitleHint:      titles[sid],
				TranscriptPath: p,
				MtimeNs:        info.ModTime().UnixNano(),
				Size:           info.Size(),
			})
			return nil
		})
	}
	return out, scanned && !hadReadErr
}

func extractCodexSessionID(filename string) string {
	stem := strings.TrimSuffix(filename, ".jsonl")
	if m := reUUIDSuffix.FindStringSubmatch(stem); len(m) == 2 {
		return m[1]
	}
	return stem
}
