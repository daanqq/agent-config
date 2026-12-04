package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"dsh-acp-mux/internal/daemon"
)

func main() {
	var (
		daemonMode  bool
		statusMode  bool
		stopMode    bool
		socketPath  string
		dshPath     string
		profileName string
		idleTimeout time.Duration
	)

	defaultIdle := 10 * time.Minute
	if envIdle := strings.TrimSpace(os.Getenv("DSH_ACP_MUX_IDLE_TIMEOUT")); envIdle != "" {
		if d, err := time.ParseDuration(envIdle); err == nil {
			defaultIdle = d
		}
	}
	defaultDsh := strings.TrimSpace(os.Getenv("DSH_ACP_MUX_DSH"))
	if defaultDsh == "" {
		defaultDsh = "dsh"
	}

	fs := flag.NewFlagSet("dsh-acp-mux", flag.ExitOnError)
	fs.BoolVar(&daemonMode, "daemon", false, "run as the shared background ACP multiplexer daemon")
	fs.BoolVar(&statusMode, "status", false, "print daemon status and exit")
	fs.BoolVar(&stopMode, "stop", false, "stop the running daemon and exit")
	fs.StringVar(&socketPath, "socket", strings.TrimSpace(os.Getenv("DSH_ACP_MUX_SOCKET")), "Unix socket path (auto-derived if empty)")
	fs.StringVar(&dshPath, "dsh", defaultDsh, "path or name of the dsh executable")
	fs.StringVar(&profileName, "profile", "", "dsh profile shortcut (allows drop-in replacement for `dsh --profile acp`)")
	fs.DurationVar(&idleTimeout, "idle-timeout", defaultIdle, "exit daemon after this idle duration with 0 clients (0 disables)")
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, "Usage: dsh-acp-mux [flags] [-- dsh-args...]\n\n")
		fmt.Fprintf(os.Stderr, "Multiplexes many ACP stdio clients onto one shared `dsh --profile acp` daemon.\n\n")
		fs.PrintDefaults()
	}

	if err := fs.Parse(os.Args[1:]); err != nil {
		os.Exit(2)
	}

	dshArgs := fs.Args()
	if len(dshArgs) == 0 {
		if profileName != "" {
			dshArgs = []string{"--profile", profileName}
		} else {
			dshArgs = []string{"--profile", "acp"}
		}
	} else if profileName != "" {
		dshArgs = append([]string{"--profile", profileName}, dshArgs...)
	}

	if socketPath == "" {
		var err error
		socketPath, err = daemon.DefaultSocketPath(dshPath, dshArgs)
		if err != nil {
			fmt.Fprintf(os.Stderr, "dsh-acp-mux: %v\n", err)
			os.Exit(1)
		}
	}

	cfg := daemon.Config{
		SocketPath:  socketPath,
		DshPath:     dshPath,
		DshArgs:     dshArgs,
		IdleTimeout: idleTimeout,
		StartWait:   15 * time.Second,
	}

	switch {
	case statusMode:
		running, pid := daemon.Status(cfg.SocketPath)
		if running {
			fmt.Printf("running pid=%d socket=%s\n", pid, cfg.SocketPath)
			os.Exit(0)
		}
		fmt.Printf("stopped socket=%s\n", cfg.SocketPath)
		os.Exit(1)
	case stopMode:
		if err := daemon.Stop(cfg.SocketPath); err != nil {
			fmt.Fprintf(os.Stderr, "dsh-acp-mux: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("stopped socket=%s\n", cfg.SocketPath)
	case daemonMode:
		if err := daemon.RunDaemon(context.Background(), cfg); err != nil {
			fmt.Fprintf(os.Stderr, "dsh-acp-mux daemon: %v\n", err)
			os.Exit(1)
		}
	default:
		if err := daemon.RunClient(context.Background(), cfg, os.Stdin, os.Stdout); err != nil {
			fmt.Fprintf(os.Stderr, "dsh-acp-mux: %v\n", err)
			os.Exit(1)
		}
	}
}
