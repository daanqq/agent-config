package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"
)

func buildTestMuxBinary(t *testing.T, dir string) string {
	t.Helper()
	bin := filepath.Join(dir, "dsh-acp-mux")
	build := exec.Command("go", "build", "-o", bin, "../../cmd/dsh-acp-mux")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build failed: %v\n%s", err, string(out))
	}
	return bin
}

func writeFakeDshScript(t *testing.T, dir, startsFile string) string {
	t.Helper()
	fakeDsh := filepath.Join(dir, "fake-dsh.py")
	script := fmt.Sprintf(`#!/usr/bin/env python3
import sys, json, os
with open(%q, "a") as f:
    f.write(str(os.getpid()) + "\n")
n = 0
for line in sys.stdin:
    line = line.strip()
    if not line: continue
    msg = json.loads(line)
    m = msg.get("method")
    mid = msg.get("id")
    if m == "initialize":
        print(json.dumps({"jsonrpc":"2.0","id":mid,"result":{"protocolVersion":1}}), flush=True)
    elif m == "session/new":
        n += 1
        print(json.dumps({"jsonrpc":"2.0","id":mid,"result":{"sessionId":f"s-{n}","configOptions":[]}}), flush=True)
    elif m == "session/close":
        print(json.dumps({"jsonrpc":"2.0","id":mid,"result":{}}), flush=True)
`, startsFile)
	if err := os.WriteFile(fakeDsh, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return fakeDsh
}

func TestDaemonSingleInstanceAndIdleShutdown(t *testing.T) {
	tmp := t.TempDir()
	bin := buildTestMuxBinary(t, tmp)
	startsFile := filepath.Join(tmp, "starts.log")
	fakeDsh := writeFakeDshScript(t, tmp, startsFile)

	runDir := filepath.Join(tmp, "run")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(runDir, "mux.sock")

	const N = 12
	var wg sync.WaitGroup
	errs := make(chan error, N)

	for i := 0; i < N; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			// Also verify drop-in `--profile acp` flag works directly without `--`.
			cmd := exec.CommandContext(ctx, bin, "--socket", sock, "--idle-timeout", "500ms", "--dsh", fakeDsh, "--profile", "acp")
			in, err := cmd.StdinPipe()
			if err != nil {
				errs <- err
				return
			}
			out, err := cmd.StdoutPipe()
			if err != nil {
				errs <- err
				return
			}
			if err := cmd.Start(); err != nil {
				errs <- err
				return
			}
			r := bufio.NewReader(out)
			_, _ = in.Write([]byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}` + "\n"))
			line, err := r.ReadBytes('\n')
			if err != nil {
				errs <- fmt.Errorf("client %d init read: %w", idx, err)
				_ = cmd.Process.Kill()
				return
			}
			var resp map[string]any
			if err := json.Unmarshal(line, &resp); err != nil || resp["result"] == nil {
				errs <- fmt.Errorf("client %d bad init resp: %s", idx, string(line))
				_ = cmd.Process.Kill()
				return
			}
			_, _ = in.Write([]byte(`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"/tmp"}}` + "\n"))
			line2, err := r.ReadBytes('\n')
			if err != nil {
				errs <- fmt.Errorf("client %d session/new read: %w", idx, err)
				_ = cmd.Process.Kill()
				return
			}
			if err := json.Unmarshal(line2, &resp); err != nil || resp["result"] == nil {
				errs <- fmt.Errorf("client %d bad session/new resp: %s", idx, string(line2))
			}
			_ = in.Close()
			if werr := cmd.Wait(); werr != nil {
				errs <- fmt.Errorf("client %d exit error: %w", idx, werr)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(startsFile)
	if err != nil {
		t.Fatalf("read starts.log: %v", err)
	}
	lines := 0
	for _, b := range raw {
		if b == '\n' {
			lines++
		}
	}
	if lines != 1 {
		t.Fatalf("expected exactly 1 backend start across %d concurrent clients, got %d:\n%s", N, lines, string(raw))
	}

	// Poll PID liveness instead of dialing the socket, since dialing resets idleTimer.
	_, pid := Status(sock)
	if pid <= 0 {
		t.Fatalf("expected valid daemon pid before idle shutdown, got %d", pid)
	}
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); err != nil {
			if ok, _ := Status(sock); ok {
				t.Fatalf("socket %s still reachable after daemon pid %d exited", sock, pid)
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("daemon pid %d did not shut down after idle timeout", pid)
}

func TestRefusesRegularFileAtSocketPath(t *testing.T) {
	tmp := t.TempDir()
	runDir := filepath.Join(tmp, "run")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}
	regularFile := filepath.Join(runDir, "important.txt")
	if err := os.WriteFile(regularFile, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := removeIfSocket(regularFile); err == nil {
		t.Fatal("expected removeIfSocket to refuse removing a regular file")
	}
	data, err := os.ReadFile(regularFile)
	if err != nil || string(data) != "keep me" {
		t.Fatalf("regular file was modified or removed: %v %q", err, string(data))
	}
}

func TestStopAndImmediateRestart(t *testing.T) {
	tmp := t.TempDir()
	bin := buildTestMuxBinary(t, tmp)
	startsFile := filepath.Join(tmp, "starts.log")
	fakeDsh := writeFakeDshScript(t, tmp, startsFile)

	runDir := filepath.Join(tmp, "run")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(runDir, "mux.sock")

	runOnce := func() {
		cmd := exec.Command(bin, "--socket", sock, "--idle-timeout", "30s", "--dsh", fakeDsh, "--profile", "acp")
		in, _ := cmd.StdinPipe()
		out, _ := cmd.StdoutPipe()
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		_, _ = in.Write([]byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}` + "\n"))
		r := bufio.NewReader(out)
		if _, err := r.ReadBytes('\n'); err != nil {
			t.Fatalf("init read failed: %v", err)
		}
		_ = in.Close()
		if err := cmd.Wait(); err != nil {
			t.Fatalf("client exited with error: %v", err)
		}
	}

	runOnce()
	if err := Stop(sock); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	// Immediate restart right after Stop must succeed cleanly without daemon.lock contention failure.
	runOnce()
	if err := Stop(sock); err != nil {
		t.Fatalf("second Stop failed: %v", err)
	}
}
