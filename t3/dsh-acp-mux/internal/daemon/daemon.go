package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"dsh-acp-mux/internal/mux"
)

// Config configures both client and daemon modes of dsh-acp-mux.
type Config struct {
	SocketPath  string
	DshPath     string
	DshArgs     []string
	IdleTimeout time.Duration
	StartWait   time.Duration
}

// DefaultSocketPath computes a user-private Unix socket path keyed by the backend command and args.
func DefaultSocketPath(dshPath string, dshArgs []string) (string, error) {
	resolved, err := ResolveCommand(dshPath)
	if err != nil {
		resolved = dshPath
	}
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir != "" {
		dir = filepath.Join(dir, "dsh-acp-mux")
	} else {
		home, herr := os.UserHomeDir()
		if herr != nil {
			dir = filepath.Join(os.TempDir(), fmt.Sprintf("dsh-mux-%d", os.Getuid()))
		} else {
			dir = filepath.Join(home, ".dsh", "run")
		}
	}
	h := sha256.New()
	h.Write([]byte(resolved))
	for _, a := range dshArgs {
		h.Write([]byte{0})
		h.Write([]byte(a))
	}
	tag := hex.EncodeToString(h.Sum(nil))[:12]
	sock := filepath.Join(dir, "mux-"+tag+".sock")
	// Linux sun_path limit is 108 bytes (including NUL). Fall back to a private 0700 subdir in /tmp.
	if len(sock) >= 104 {
		sock = filepath.Join(os.TempDir(), fmt.Sprintf("dsh-mux-%d", os.Getuid()), "m-"+tag+".sock")
	}
	return sock, nil
}

// ResolveCommand resolves cmd via PATH and returns an absolute path where possible.
func ResolveCommand(cmd string) (string, error) {
	p, err := exec.LookPath(cmd)
	if err != nil {
		return "", err
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return p, nil
	}
	return abs, nil
}

func stableDaemonDir() string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if fi, serr := os.Stat(home); serr == nil && fi.IsDir() {
			return home
		}
	}
	return "/"
}

// ensureSecureDir creates dir with 0700 and verifies it is a real, user-owned, non-group/world-accessible directory.
func ensureSecureDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return fmt.Errorf("runtime dir %q is not a regular directory", dir)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("cannot verify ownership of %q", dir)
	}
	if int(st.Uid) != os.Getuid() {
		return fmt.Errorf("runtime dir %q is owned by uid %d, expected %d", dir, st.Uid, os.Getuid())
	}
	if fi.Mode().Perm()&0o077 != 0 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return fmt.Errorf("runtime dir %q has unsafe permissions %o: %w", dir, fi.Mode().Perm(), err)
		}
	}
	return nil
}

// verifySocketBeforeDial checks that the socket parent dir and existing socket (if any) are owned by current UID.
func verifySocketBeforeDial(sockPath string) error {
	if err := ensureSecureDir(filepath.Dir(sockPath)); err != nil {
		return err
	}
	fi, err := os.Lstat(sockPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if fi.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("path %q exists and is not a Unix socket", sockPath)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != os.Getuid() {
		return fmt.Errorf("socket %q is not owned by current user", sockPath)
	}
	return nil
}

// removeIfSocket removes sockPath only if it exists and is actually a Unix socket.
func removeIfSocket(sockPath string) error {
	fi, err := os.Lstat(sockPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if fi.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("refusing to remove non-socket path %q", sockPath)
	}
	return os.Remove(sockPath)
}

func lockPathFor(sockPath string) string       { return sockPath + ".start.lock" }
func daemonLockPathFor(sockPath string) string { return sockPath + ".daemon.lock" }
func pidPathFor(sockPath string) string        { return sockPath + ".pid" }
func logPathFor(sockPath string) string        { return sockPath + ".log" }

// ConnectOrStart connects to the running daemon socket, atomically spawning a detached daemon if needed.
func ConnectOrStart(ctx context.Context, cfg Config) (net.Conn, error) {
	absSock, err := filepath.Abs(cfg.SocketPath)
	if err != nil {
		return nil, fmt.Errorf("resolve socket path: %w", err)
	}
	cfg.SocketPath = absSock

	if err := verifySocketBeforeDial(cfg.SocketPath); err != nil {
		return nil, err
	}
	if conn, err := dialUnix(ctx, cfg.SocketPath, 1500*time.Millisecond); err == nil {
		return conn, nil
	}

	dshResolved, err := ResolveCommand(cfg.DshPath)
	if err != nil {
		return nil, fmt.Errorf("resolve backend command %q: %w", cfg.DshPath, err)
	}
	cfg.DshPath = dshResolved

	lockFile, err := os.OpenFile(lockPathFor(cfg.SocketPath), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open startup lock: %w", err)
	}
	defer func() {
		_ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
		_ = lockFile.Close()
	}()

	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX); err != nil {
		return nil, fmt.Errorf("acquire startup lock: %w", err)
	}

	waitLimit := cfg.StartWait
	if waitLimit <= 0 {
		waitLimit = 15 * time.Second
	}
	deadline := time.Now().Add(waitLimit)

	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("resolve executable: %w", err)
	}

	// Retry loop handles races where a previous daemon is still finishing shutdown (holding daemon.lock).
	for time.Now().Before(deadline) {
		if err := verifySocketBeforeDial(cfg.SocketPath); err != nil {
			return nil, err
		}
		if conn, err := dialUnix(ctx, cfg.SocketPath, 500*time.Millisecond); err == nil {
			return conn, nil
		}

		// If an old daemon is shutting down (socket closed, daemon.lock still held), wait briefly before spawning.
		if isDaemonLockHeld(cfg.SocketPath) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(50 * time.Millisecond):
				continue
			}
		}

		conn, exitedErr, err := spawnAndWaitDaemon(ctx, exe, cfg, deadline)
		if err == nil {
			return conn, nil
		}
		if exitedErr {
			// A daemon may have raced with teardown lock; retry briefly if time remains.
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(100 * time.Millisecond):
				continue
			}
		}
		return nil, err
	}
	return nil, fmt.Errorf("timed out waiting for daemon socket %s; see %s", cfg.SocketPath, logPathFor(cfg.SocketPath))
}

func isDaemonLockHeld(sockPath string) bool {
	f, err := os.OpenFile(daemonLockPathFor(sockPath), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return true
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}

func spawnAndWaitDaemon(ctx context.Context, exe string, cfg Config, deadline time.Time) (net.Conn, bool, error) {
	daemonArgs := []string{
		"--daemon",
		"--socket", cfg.SocketPath,
		"--idle-timeout", cfg.IdleTimeout.String(),
		"--dsh", cfg.DshPath,
		"--",
	}
	daemonArgs = append(daemonArgs, cfg.DshArgs...)

	// On systemd-based Linux hosts (like T3 Code's per-thread AgentScope cgroups),
	// launching via `systemd-run --user` places the shared daemon in its own transient
	// user service cgroup so tearing down the first client's scope never kills the daemon.
	usedSystemd := false
	exitCh := make(chan error, 1)

	if sdRun, lookErr := exec.LookPath("systemd-run"); lookErr == nil && os.Getenv("DSH_ACP_MUX_NO_SYSTEMD") == "" {
		unitName := fmt.Sprintf("dsh-acp-mux-%d-%d", os.Getpid(), time.Now().UnixNano())
		sdArgs := []string{
			"--user",
			"--quiet",
			"--collect",
			"--unit=" + unitName,
			"--working-directory=" + stableDaemonDir(),
			"--property=KillMode=control-group",
		}
		for _, k := range []string{
			"PATH", "HOME", "USER", "DSH_HOME",
			"XDG_RUNTIME_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME",
			"NODE_EXTRA_CA_CERTS", "SSL_CERT_FILE",
			"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY",
			"http_proxy", "https_proxy", "no_proxy",
		} {
			if v, ok := os.LookupEnv(k); ok {
				sdArgs = append(sdArgs, "--setenv="+k+"="+v)
			}
		}
		sdArgs = append(sdArgs, "--", exe)
		sdArgs = append(sdArgs, daemonArgs...)

		sdCmd := exec.CommandContext(ctx, sdRun, sdArgs...)
		if sdErr := sdCmd.Run(); sdErr == nil {
			usedSystemd = true
		}
	}

	if !usedSystemd {
		logFile, err := os.OpenFile(logPathFor(cfg.SocketPath), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return nil, false, fmt.Errorf("open daemon log: %w", err)
		}

		cmd := exec.Command(exe, daemonArgs...)
		cmd.Dir = stableDaemonDir()
		cmd.Stdin = nil
		cmd.Stdout = nil
		cmd.Stderr = logFile
		// Detach into a new session so killing a client's process group never kills the shared daemon.
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

		if err := cmd.Start(); err != nil {
			_ = logFile.Close()
			return nil, false, fmt.Errorf("start daemon: %w", err)
		}
		_ = logFile.Close()

		go func() {
			exitCh <- cmd.Wait()
		}()
	}

	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return nil, false, ctx.Err()
		case err := <-exitCh:
			return nil, true, fmt.Errorf("daemon exited early (%v); see %s", err, logPathFor(cfg.SocketPath))
		default:
		}
		if conn, err := dialUnix(ctx, cfg.SocketPath, 200*time.Millisecond); err == nil {
			return conn, false, nil
		}
		time.Sleep(25 * time.Millisecond)
	}
	return nil, false, fmt.Errorf("timed out waiting for daemon socket %s; see %s", cfg.SocketPath, logPathFor(cfg.SocketPath))
}

func dialUnix(ctx context.Context, sockPath string, timeout time.Duration) (net.Conn, error) {
	d := net.Dialer{Timeout: timeout}
	return d.DialContext(ctx, "unix", sockPath)
}

// RunClient bridges stdin/stdout to the shared daemon Unix socket.
// On stdin EOF it half-closes the write side so pending responses flush cleanly;
// on unexpected daemon disconnect while stdin is still open it returns a non-zero error.
func RunClient(ctx context.Context, cfg Config, in io.Reader, out io.Writer) error {
	conn, err := ConnectOrStart(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	inDone := make(chan error, 1)
	outDone := make(chan error, 1)
	var inClosed atomic.Bool

	go func() {
		_, copyErr := io.Copy(conn, in)
		inClosed.Store(true)
		if uc, ok := conn.(*net.UnixConn); ok {
			_ = uc.CloseWrite()
		} else {
			_ = conn.Close()
		}
		inDone <- copyErr
	}()

	go func() {
		_, copyErr := io.Copy(out, conn)
		outDone <- copyErr
	}()

	select {
	case <-ctx.Done():
		_ = conn.Close()
		return nil
	case <-sigCh:
		_ = conn.Close()
		return nil
	case inErr := <-inDone:
		// Stdin closed normally: give the daemon a short window to flush any final response before closing.
		select {
		case <-outDone:
		case <-time.After(2 * time.Second):
			_ = conn.Close()
			<-outDone
		}
		if inErr != nil && !errors.Is(inErr, io.EOF) && !errors.Is(inErr, net.ErrClosed) {
			return inErr
		}
		return nil
	case outErr := <-outDone:
		_ = conn.Close()
		if inClosed.Load() {
			return nil
		}
		// Daemon closed the connection while stdin was still open (e.g. backend crashed).
		if outErr != nil && !errors.Is(outErr, io.EOF) && !errors.Is(outErr, net.ErrClosed) {
			return fmt.Errorf("daemon connection lost: %w", outErr)
		}
		return errors.New("ACP daemon closed connection unexpectedly")
	}
}

type procBackend struct {
	cmd    *exec.Cmd
	stdin  *os.File
	stdout *os.File
	waitCh chan error
	once   sync.Once
}

func startProcBackend(dshResolved string, dshArgs []string, stderr io.Writer) (*procBackend, error) {
	// Use explicit os.Pipe pairs rather than StdoutPipe so Close() and Wait() never race on pipe closure.
	inR, inW, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("backend stdin pipe: %w", err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		_ = inR.Close()
		_ = inW.Close()
		return nil, fmt.Errorf("backend stdout pipe: %w", err)
	}

	cmd := exec.Command(dshResolved, dshArgs...)
	cmd.Dir = stableDaemonDir()
	cmd.Stdin = inR
	cmd.Stdout = outW
	cmd.Stderr = stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

	if err := cmd.Start(); err != nil {
		_ = inR.Close()
		_ = inW.Close()
		_ = outR.Close()
		_ = outW.Close()
		return nil, fmt.Errorf("start backend %q: %w", dshResolved, err)
	}

	// Close child ends in parent so EOF propagates cleanly when child exits.
	_ = inR.Close()
	_ = outW.Close()

	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
		close(waitCh)
	}()

	return &procBackend{
		cmd:    cmd,
		stdin:  inW,
		stdout: outR,
		waitCh: waitCh,
	}, nil
}

func (b *procBackend) Read(p []byte) (int, error)  { return b.stdout.Read(p) }
func (b *procBackend) Write(p []byte) (int, error) { return b.stdin.Write(p) }
func (b *procBackend) Close() error {
	b.once.Do(func() {
		_ = b.stdin.Close()
		_ = b.stdout.Close()
		if b.cmd.Process == nil {
			return
		}
		// Check if already reaped before signaling the process group.
		select {
		case <-b.waitCh:
			return
		default:
		}
		pid := b.cmd.Process.Pid
		_ = syscall.Kill(-pid, syscall.SIGTERM)
		timer := time.NewTimer(3 * time.Second)
		defer timer.Stop()
		select {
		case <-b.waitCh:
			return
		case <-timer.C:
			// Re-check waitCh before SIGKILL so we never signal a recycled PID.
			select {
			case <-b.waitCh:
				return
			default:
			}
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			<-b.waitCh
		}
	})
	return nil
}

func writePIDFileAtomic(sockPath string, pid int) error {
	pidPath := pidPathFor(sockPath)
	tmpPath := fmt.Sprintf("%s.tmp.%d", pidPath, pid)
	if err := os.WriteFile(tmpPath, []byte(strconv.Itoa(pid)+"\n"), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, pidPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

// RunDaemon starts the single shared ACP backend and serves clients over cfg.SocketPath.
func RunDaemon(ctx context.Context, cfg Config) error {
	absSock, err := filepath.Abs(cfg.SocketPath)
	if err != nil {
		return fmt.Errorf("resolve socket path: %w", err)
	}
	cfg.SocketPath = absSock

	if err := ensureSecureDir(filepath.Dir(cfg.SocketPath)); err != nil {
		return fmt.Errorf("prepare runtime dir: %w", err)
	}

	dlock, err := os.OpenFile(daemonLockPathFor(cfg.SocketPath), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("open daemon lock: %w", err)
	}
	defer func() {
		_ = syscall.Flock(int(dlock.Fd()), syscall.LOCK_UN)
		_ = dlock.Close()
	}()
	if err := syscall.Flock(int(dlock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("another daemon is already active for %s", cfg.SocketPath)
	}

	logFile, logErr := os.OpenFile(logPathFor(cfg.SocketPath), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	var logOut io.Writer = os.Stderr
	if logErr == nil {
		defer func() { _ = logFile.Close() }()
		logOut = logFile
	}
	logger := log.New(logOut, "[dsh-acp-mux] ", log.LstdFlags|log.Lmicroseconds)

	dshResolved, err := ResolveCommand(cfg.DshPath)
	if err != nil {
		return fmt.Errorf("resolve backend command %q: %w", cfg.DshPath, err)
	}

	// Write PID file atomically under dlock BEFORE listening so Status/Stop never see a stale or missing PID.
	if err := writePIDFileAtomic(cfg.SocketPath, os.Getpid()); err != nil {
		return fmt.Errorf("write pid file: %w", err)
	}
	defer func() {
		_ = os.Remove(pidPathFor(cfg.SocketPath))
	}()

	backend, err := startProcBackend(dshResolved, cfg.DshArgs, logOut)
	if err != nil {
		return err
	}
	logger.Printf("started backend pid=%d cmd=%s args=%v", backend.cmd.Process.Pid, dshResolved, cfg.DshArgs)

	if err := removeIfSocket(cfg.SocketPath); err != nil {
		_ = backend.Close()
		return err
	}

	// Restrict umask around net.Listen so the socket is created 0600 with zero permission window.
	oldMask := syscall.Umask(0o077)
	ln, err := net.Listen("unix", cfg.SocketPath)
	syscall.Umask(oldMask)
	if err != nil {
		_ = backend.Close()
		return fmt.Errorf("listen %s: %w", cfg.SocketPath, err)
	}
	if err := os.Chmod(cfg.SocketPath, 0o600); err != nil {
		_ = ln.Close()
		_ = removeIfSocket(cfg.SocketPath)
		_ = backend.Close()
		return fmt.Errorf("chmod socket: %w", err)
	}

	daemonCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var idleMu sync.Mutex
	var idleTimer *time.Timer
	var idleGen uint64
	var m *mux.Multiplexer

	resetIdle := func() {
		if cfg.IdleTimeout <= 0 || m == nil {
			return
		}
		idleMu.Lock()
		defer idleMu.Unlock()
		if !m.IsIdle() {
			idleGen++
			if idleTimer != nil {
				idleTimer.Stop()
				idleTimer = nil
			}
			return
		}
		if idleTimer == nil {
			idleGen++
			myGen := idleGen
			idleTimer = time.AfterFunc(cfg.IdleTimeout, func() {
				idleMu.Lock()
				if myGen != idleGen {
					idleMu.Unlock()
					return
				}
				idleTimer = nil
				idleMu.Unlock()

				if m.TryBeginIdleShutdown() {
					logger.Printf("idle for %s with 0 clients/sessions; shutting down", cfg.IdleTimeout)
					cancel()
				}
			})
		}
	}

	m = mux.New(backend, logger, resetIdle)
	resetIdle()

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	go func() {
		select {
		case <-daemonCtx.Done():
		case sig := <-sigCh:
			logger.Printf("received signal %s; shutting down", sig)
			cancel()
		case <-m.Done():
			logger.Printf("mux closed; shutting down daemon")
			cancel()
		}
		_ = ln.Close()
	}()

	var clientWG sync.WaitGroup
	for {
		conn, acceptErr := ln.Accept()
		if acceptErr != nil {
			if daemonCtx.Err() != nil || errors.Is(acceptErr, net.ErrClosed) {
				break
			}
			logger.Printf("accept error: %v", acceptErr)
			continue
		}
		if !m.BeginAccept() {
			_ = conn.Close()
			continue
		}
		clientWG.Add(1)
		go func(c net.Conn) {
			defer clientWG.Done()
			m.ServeAcceptedClient(daemonCtx, c, true)
		}(conn)
	}

	// Remove the socket immediately once the accept loop ends, before slow backend teardown.
	_ = ln.Close()
	_ = removeIfSocket(cfg.SocketPath)

	idleMu.Lock()
	idleGen++
	if idleTimer != nil {
		idleTimer.Stop()
		idleTimer = nil
	}
	idleMu.Unlock()

	m.Shutdown()
	clientWG.Wait()
	logger.Printf("daemon stopped cleanly")
	return nil
}

// isOurDaemonPID verifies on Linux that pid's /proc/<pid>/cmdline is a dsh-acp-mux --daemon for sockPath.
func isOurDaemonPID(pid int, sockPath string) bool {
	if pid <= 0 {
		return false
	}
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return false
	}
	parts := bytes.Split(raw, []byte{0})
	hasDaemon := false
	hasSock := false
	for _, p := range parts {
		s := string(p)
		if s == "--daemon" {
			hasDaemon = true
		}
		if s == sockPath {
			hasSock = true
		}
	}
	return hasDaemon && hasSock
}

// Status reports whether a daemon is reachable on sockPath along with its verified PID if known.
func Status(sockPath string) (running bool, pid int) {
	if abs, err := filepath.Abs(sockPath); err == nil {
		sockPath = abs
	}
	if raw, err := os.ReadFile(pidPathFor(sockPath)); err == nil {
		if n, perr := strconv.Atoi(strings.TrimSpace(string(raw))); perr == nil && isOurDaemonPID(n, sockPath) {
			pid = n
		}
	}
	if err := verifySocketBeforeDial(sockPath); err != nil {
		return false, pid
	}
	conn, err := net.DialTimeout("unix", sockPath, 300*time.Millisecond)
	if err != nil {
		return false, pid
	}
	_ = conn.Close()
	return true, pid
}

// Stop sends SIGTERM to the verified daemon PID for sockPath and waits until process exit and lock release.
func Stop(sockPath string) error {
	if abs, err := filepath.Abs(sockPath); err == nil {
		sockPath = abs
	}
	running, pid := Status(sockPath)
	if !running && pid == 0 && !isDaemonLockHeld(sockPath) {
		return nil
	}
	if pid <= 0 {
		return fmt.Errorf("daemon is active for %s but verified PID is unavailable", sockPath)
	}
	if !isOurDaemonPID(pid, sockPath) {
		return fmt.Errorf("refusing to signal pid %d: does not match dsh-acp-mux daemon for %s", pid, sockPath)
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		alive := syscall.Kill(pid, 0) == nil
		if !alive && !isDaemonLockHeld(sockPath) {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return fmt.Errorf("daemon pid %d did not exit within 6s", pid)
}
