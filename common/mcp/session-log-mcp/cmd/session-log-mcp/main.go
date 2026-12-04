package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/daanqq/agent-config/common/mcp/session-log-mcp/internal/indexer"
	"github.com/daanqq/agent-config/common/mcp/session-log-mcp/internal/mcp"
	"github.com/daanqq/agent-config/common/mcp/session-log-mcp/internal/store"
)

func defaultDBPath() string {
	if env := os.Getenv("SESSION_LOG_MCP_DB"); env != "" {
		return env
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(os.TempDir(), "session-log-mcp.db")
	}
	return filepath.Join(home, ".cache", "agent-memory", "events.db")
}

func main() {
	dbPath := flag.String("db", defaultDBPath(), "Path to SQLite session log index database")
	homeDir := flag.String("home", "", "Override home directory for session discovery")
	workers := flag.Int("workers", 0, "Number of concurrent parser workers (0 = auto)")
	readOnly := flag.Bool("read-only", false, "Open the SQLite index strictly read-only without syncing")
	indexOnly := flag.Bool("index-only", false, "Run incremental index sync, print JSON summary, and exit")
	showStats := flag.Bool("stats", false, "Print index statistics as JSON and exit")
	searchQuery := flag.String("search", "", "Run an FTS5 search query from CLI and print JSON hits")
	searchWorkspace := flag.String("workspace", "", "Optional workspace filter for --search")
	searchAgent := flag.String("agent", "", "Optional agent filter for --search (antigravity|claude|pi|codex)")
	searchLimit := flag.Int("limit", 10, "Result limit for --search")
	noSync := flag.Bool("no-sync", false, "Skip index refresh before --search")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	st, err := store.OpenWithOptions(*dbPath, store.OpenOptions{ReadOnly: *readOnly})
	if err != nil {
		fmt.Fprintf(os.Stderr, "session-log-mcp: failed to open store: %v\n", err)
		os.Exit(1)
	}
	defer st.Close()

	ix := indexer.New(st, indexer.Config{
		HomeDir:         *homeDir,
		Workers:         *workers,
		MinSyncInterval: 3 * time.Second,
	})

	if *indexOnly {
		syncStats, err := ix.Sync(ctx)
		if err != nil {
			fmt.Fprintf(os.Stderr, "session-log-mcp: sync error: %v\n", err)
			os.Exit(1)
		}
		dbStats, _ := st.Stats()
		out := map[string]any{
			"sync":  syncStats,
			"index": dbStats,
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(out)
		return
	}

	if *showStats {
		dbStats, err := st.Stats()
		if err != nil {
			fmt.Fprintf(os.Stderr, "session-log-mcp: stats error: %v\n", err)
			os.Exit(1)
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(dbStats)
		return
	}

	if *searchQuery != "" {
		if !*noSync {
			if _, err := ix.Sync(ctx); err != nil {
				fmt.Fprintf(os.Stderr, "session-log-mcp: sync warning: %v\n", err)
			}
		}
		hits, err := st.Search(store.SearchOptions{
			Query:            *searchQuery,
			Workspace:        *searchWorkspace,
			Agent:            *searchAgent,
			IncludeArtifacts: true,
			Limit:            *searchLimit,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "session-log-mcp: search error: %v\n", err)
			os.Exit(1)
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(hits)
		return
	}

	srv := mcp.NewServer(ix, os.Stdin, os.Stdout, os.Stderr)
	if err := srv.Serve(ctx); err != nil && ctx.Err() == nil {
		fmt.Fprintf(os.Stderr, "session-log-mcp: server error: %v\n", err)
		os.Exit(1)
	}
}
