package mux

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type pipeBackend struct {
	pr *io.PipeReader
	pw *io.PipeWriter
	cr *io.PipeReader
	cw *io.PipeWriter
}

func newPipeBackend() (*pipeBackend, io.ReadWriteCloser) {
	cr, cw := io.Pipe()
	pr, pw := io.Pipe()
	b := &pipeBackend{pr: pr, pw: pw, cr: cr, cw: cw}
	return b, &duplexPipe{r: pr, w: cw, closeFn: func() {
		_ = cw.Close()
		_ = pr.Close()
	}}
}

type duplexPipe struct {
	r       io.Reader
	w       io.Writer
	closeFn func()
	once    sync.Once
}

func (d *duplexPipe) Read(p []byte) (int, error)  { return d.r.Read(p) }
func (d *duplexPipe) Write(p []byte) (int, error) { return d.w.Write(p) }
func (d *duplexPipe) Close() error {
	d.once.Do(d.closeFn)
	return nil
}

func (b *pipeBackend) closeBackendSide() {
	_ = b.pw.Close()
	_ = b.cr.Close()
}

type fakeACPServer struct {
	pb            *pipeBackend
	writeMu       sync.Mutex
	mu            sync.Mutex
	active        map[string]bool
	closedCount   map[string]int
	cancelled     map[string]int
	cancelReqIDs  []string
	permReplies   map[string]json.RawMessage
	nextSess      atomic.Int64
	nextPermID    atomic.Int64

	onNewDelay       time.Duration
	onCloseDelay     time.Duration
	hangClose        bool
	askPermission    bool
	cancelPermission bool
	holdPromptCh     chan struct{}

	closedCh    chan string
	permDoneCh  chan string
	cancelReqCh chan string
	done        chan struct{}
}

func startFakeACPServer(t *testing.T, pb *pipeBackend) *fakeACPServer {
	t.Helper()
	s := &fakeACPServer{
		pb:          pb,
		active:      make(map[string]bool),
		closedCount: make(map[string]int),
		cancelled:   make(map[string]int),
		permReplies: make(map[string]json.RawMessage),
		closedCh:    make(chan string, 64),
		permDoneCh:  make(chan string, 64),
		cancelReqCh: make(chan string, 64),
		done:        make(chan struct{}),
	}
	go s.loop()
	return s
}

func (s *fakeACPServer) sendJSON(v any) {
	b, _ := json.Marshal(v)
	b = append(b, '\n')
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, _ = s.pb.pw.Write(b)
}

func (s *fakeACPServer) loop() {
	defer close(s.done)
	r := bufio.NewReader(s.pb.cr)
	pendingPerm := make(map[string]chan json.RawMessage)
	var permMu sync.Mutex

	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			var env rpcEnvelope
			if json.Unmarshal(line, &env) == nil {
				hasID := len(env.ID) > 0 && string(env.ID) != "null"
				hasMethod := env.Method != ""
				if !hasMethod && hasID {
					key := canonicalID(env.ID)
					permMu.Lock()
					ch := pendingPerm[key]
					delete(pendingPerm, key)
					permMu.Unlock()
					if ch != nil {
						ch <- env.Result
					}
					continue
				}
				go s.handle(env, &permMu, pendingPerm)
			}
		}
		if err != nil {
			return
		}
	}
}

func (s *fakeACPServer) handle(env rpcEnvelope, permMu *sync.Mutex, pendingPerm map[string]chan json.RawMessage) {
	switch env.Method {
	case "initialize":
		s.sendJSON(map[string]any{
			"jsonrpc": "2.0",
			"id":      env.ID,
			"result":  map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"name": "fake-dsh"}},
		})
	case "session/new":
		if s.onNewDelay > 0 {
			time.Sleep(s.onNewDelay)
		}
		sid := fmt.Sprintf("sess-%d", s.nextSess.Add(1))
		s.mu.Lock()
		s.active[sid] = true
		s.mu.Unlock()
		s.sendJSON(map[string]any{
			"jsonrpc": "2.0",
			"id":      env.ID,
			"result":  map[string]any{"sessionId": sid, "configOptions": []any{}},
		})
	case "session/resume":
		sid, _ := extractExactStringField(env.Params, "sessionId")
		s.mu.Lock()
		already := s.active[sid]
		if !already {
			s.active[sid] = true
		}
		s.mu.Unlock()
		if already {
			s.sendJSON(map[string]any{
				"jsonrpc": "2.0",
				"id":      env.ID,
				"error":   map[string]any{"code": -32602, "message": "session is already active: " + sid},
			})
			return
		}
		// Emit an early update before returning resume result to verify pre-reserved ownership.
		s.sendJSON(map[string]any{
			"jsonrpc": "2.0",
			"method":  "session/update",
			"params":  map[string]any{"sessionId": sid, "update": map[string]any{"sessionUpdate": "available_commands_update"}},
		})
		s.sendJSON(map[string]any{
			"jsonrpc": "2.0",
			"id":      env.ID,
			"result":  map[string]any{"configOptions": []any{}},
		})
	case "session/close":
		sid, _ := extractExactStringField(env.Params, "sessionId")
		if s.hangClose {
			return
		}
		if s.onCloseDelay > 0 {
			time.Sleep(s.onCloseDelay)
		}
		s.mu.Lock()
		delete(s.active, sid)
		s.closedCount[sid]++
		s.mu.Unlock()
		select {
		case s.closedCh <- sid:
		default:
		}
		s.sendJSON(map[string]any{
			"jsonrpc": "2.0",
			"id":      env.ID,
			"result":  map[string]any{},
		})
	case "session/cancel":
		sid, _ := extractExactStringField(env.Params, "sessionId")
		s.mu.Lock()
		s.cancelled[sid]++
		s.mu.Unlock()
	case "$/cancel_request", "$/cancelRequest":
		reqID, _, ok := extractCancelIDField(env.Params)
		if ok {
			canon := canonicalID(reqID)
			s.mu.Lock()
			s.cancelReqIDs = append(s.cancelReqIDs, canon)
			s.mu.Unlock()
			select {
			case s.cancelReqCh <- canon:
			default:
			}
		}
	case "session/prompt":
		var p struct {
			SessionID string `json:"sessionId"`
			Prompt    []struct {
				Text string `json:"text"`
			} `json:"prompt"`
		}
		_ = json.Unmarshal(env.Params, &p)
		if s.holdPromptCh != nil {
			<-s.holdPromptCh
		}
		if s.askPermission {
			pid := s.nextPermID.Add(1)
			pidRaw, _ := json.Marshal(pid)
			ch := make(chan json.RawMessage, 1)
			permMu.Lock()
			pendingPerm[canonicalID(pidRaw)] = ch
			permMu.Unlock()
			s.sendJSON(map[string]any{
				"jsonrpc": "2.0",
				"id":      pid,
				"method":  "session/request_permission",
				"params": map[string]any{
					"sessionId": p.SessionID,
					"toolCall":  map[string]any{"title": "bash"},
				},
			})
			if s.cancelPermission {
				time.Sleep(20 * time.Millisecond)
				s.sendJSON(map[string]any{
					"jsonrpc": "2.0",
					"method":  "$/cancel_request",
					"params":  map[string]any{"requestId": pid},
				})
				s.sendJSON(map[string]any{
					"jsonrpc": "2.0",
					"id":      env.ID,
					"result":  map[string]any{"stopReason": "cancelled"},
				})
				return
			}
			reply := <-ch
			s.mu.Lock()
			s.permReplies[p.SessionID] = reply
			s.mu.Unlock()
			select {
			case s.permDoneCh <- p.SessionID:
			default:
			}
		}
		text := ""
		if len(p.Prompt) > 0 {
			text = p.Prompt[0].Text
		}
		s.sendJSON(map[string]any{
			"jsonrpc": "2.0",
			"method":  "session/update",
			"params": map[string]any{
				"sessionId": p.SessionID,
				"update": map[string]any{
					"sessionUpdate": "agent_message_chunk",
					"content":       map[string]any{"type": "text", "text": "echo:" + text},
				},
			},
		})
		s.sendJSON(map[string]any{
			"jsonrpc": "2.0",
			"id":      env.ID,
			"result":  map[string]any{"stopReason": "end_turn"},
		})
	}
}

func dialMuxClient(ctx context.Context, m *Multiplexer) (net.Conn, *bufio.Reader) {
	c1, c2 := net.Pipe()
	go m.ServeClient(ctx, c2)
	return c1, bufio.NewReader(c1)
}

func writeRPCErr(w io.Writer, msg any) error {
	b, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	_, err = w.Write(b)
	return err
}

func readRPCErr(r *bufio.Reader) (rpcEnvelope, error) {
	line, err := r.ReadBytes('\n')
	if err != nil {
		return rpcEnvelope{}, err
	}
	var env rpcEnvelope
	if err := json.Unmarshal(line, &env); err != nil {
		return rpcEnvelope{}, fmt.Errorf("unmarshal %q: %w", string(line), err)
	}
	return env, nil
}

func writeRPC(t *testing.T, w io.Writer, msg any) {
	t.Helper()
	if err := writeRPCErr(w, msg); err != nil {
		t.Fatal(err)
	}
}

func readRPC(t *testing.T, r *bufio.Reader) rpcEnvelope {
	t.Helper()
	env, err := readRPCErr(r)
	if err != nil {
		t.Fatalf("readRPC failed: %v", err)
	}
	return env
}

func TestConcurrentClientsIsolation(t *testing.T) {
	pb, backend := newPipeBackend()
	srv := startFakeACPServer(t, pb)
	m := New(backend, log.New(io.Discard, "", 0), nil)
	defer func() {
		pb.closeBackendSide()
		m.Shutdown()
		<-srv.done
	}()

	const N = 20
	ctx := context.Background()
	var wg sync.WaitGroup
	errs := make(chan error, N)

	for i := 0; i < N; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			conn, r := dialMuxClient(ctx, m)
			defer func() { _ = conn.Close() }()

			if err := writeRPCErr(conn, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": 1}}); err != nil {
				errs <- err
				return
			}
			initResp, err := readRPCErr(r)
			if err != nil || string(initResp.ID) != "1" || len(initResp.Error) > 0 {
				errs <- fmt.Errorf("client %d bad init: %+v err=%v", idx, initResp, err)
				return
			}

			if err := writeRPCErr(conn, map[string]any{"jsonrpc": "2.0", "id": 2, "method": "session/new", "params": map[string]any{"cwd": "/tmp", "mcpServers": []any{}}}); err != nil {
				errs <- err
				return
			}
			newResp, err := readRPCErr(r)
			if err != nil {
				errs <- err
				return
			}
			sid, _ := extractExactStringField(newResp.Result, "sessionId")
			if string(newResp.ID) != "2" || sid == "" {
				errs <- fmt.Errorf("client %d bad session/new: %+v", idx, newResp)
				return
			}

			want := fmt.Sprintf("OK %d", idx)
			if err := writeRPCErr(conn, map[string]any{
				"jsonrpc": "2.0",
				"id":      3,
				"method":  "session/prompt",
				"params": map[string]any{
					"sessionId": sid,
					"prompt":    []map[string]any{{"type": "text", "text": want}},
				},
			}); err != nil {
				errs <- err
				return
			}

			var gotChunk string
			for {
				msg, err := readRPCErr(r)
				if err != nil {
					errs <- err
					return
				}
				if msg.Method == "session/update" {
					var upd struct {
						SessionID string `json:"sessionId"`
						Update    struct {
							Content struct {
								Text string `json:"text"`
							} `json:"content"`
						} `json:"update"`
					}
					_ = json.Unmarshal(msg.Params, &upd)
					if upd.SessionID != sid {
						errs <- fmt.Errorf("client %d cross-talk: got update for %s want %s", idx, upd.SessionID, sid)
						return
					}
					gotChunk += upd.Update.Content.Text
					continue
				}
				if string(msg.ID) != "3" {
					errs <- fmt.Errorf("client %d unexpected id %s", idx, string(msg.ID))
					return
				}
				break
			}
			if gotChunk != "echo:"+want {
				errs <- fmt.Errorf("client %d got %q want %q", idx, gotChunk, "echo:"+want)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	// Poll backend active map directly (not m.Stats()) until all 20 disconnect-triggered closes finish.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		srv.mu.Lock()
		activeLeft := len(srv.active)
		srv.mu.Unlock()
		if activeLeft == 0 && m.IsIdle() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	srv.mu.Lock()
	activeLeft := len(srv.active)
	srv.mu.Unlock()
	t.Fatalf("expected 0 active sessions after disconnect, got %d (isIdle=%v)", activeLeft, m.IsIdle())
}

func TestSessionResumeWaitsForExplicitCloseAndDisconnectNoHang(t *testing.T) {
	pb, backend := newPipeBackend()
	srv := startFakeACPServer(t, pb)
	srv.onCloseDelay = 100 * time.Millisecond
	m := New(backend, log.New(io.Discard, "", 0), nil)
	defer func() {
		pb.closeBackendSide()
		m.Shutdown()
		<-srv.done
	}()

	ctx := context.Background()
	c1, r1 := dialMuxClient(ctx, m)
	writeRPC(t, c1, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "session/new", "params": map[string]any{"cwd": "/tmp"}})
	sid, _ := extractExactStringField(readRPC(t, r1).Result, "sessionId")

	// Client 1 sends explicit session/close AND immediately disconnects (previously overwrote closingSessions).
	writeRPC(t, c1, map[string]any{"jsonrpc": "2.0", "id": 2, "method": "session/close", "params": map[string]any{"sessionId": sid}})
	_ = c1.Close()

	// Client 2 immediately calls session/resume (no artificial sleep!).
	c2, r2 := dialMuxClient(ctx, m)
	defer func() { _ = c2.Close() }()
	writeRPC(t, c2, map[string]any{"jsonrpc": "2.0", "id": "res-1", "method": "session/resume", "params": map[string]any{"sessionId": sid, "cwd": "/tmp"}})

	// Expect early available_commands_update BEFORE or alongside resume response, then resume response.
	gotEarlyUpdate := false
	for {
		msg := readRPC(t, r2)
		if msg.Method == "session/update" {
			gotEarlyUpdate = true
			continue
		}
		if len(msg.Error) > 0 {
			t.Fatalf("session/resume failed: %s", string(msg.Error))
		}
		if string(msg.ID) != `"res-1"` {
			t.Fatalf("unexpected id %s", string(msg.ID))
		}
		break
	}
	if !gotEarlyUpdate {
		t.Fatal("expected early session/update emitted during session/resume to be delivered to resuming client")
	}

	srv.mu.Lock()
	closes := srv.closedCount[sid]
	srv.mu.Unlock()
	if closes != 1 {
		t.Fatalf("expected exactly 1 backend session/close, got %d", closes)
	}
}

func TestCloseWaitTimeoutUnblocksResume(t *testing.T) {
	pb, backend := newPipeBackend()
	srv := startFakeACPServer(t, pb)
	srv.hangClose = true
	m := New(backend, log.New(io.Discard, "", 0), nil)
	m.closeWaitTimeout = 120 * time.Millisecond
	defer func() {
		pb.closeBackendSide()
		m.Shutdown()
		<-srv.done
	}()

	ctx := context.Background()
	c1, r1 := dialMuxClient(ctx, m)
	writeRPC(t, c1, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "session/new", "params": map[string]any{"cwd": "/tmp"}})
	sid, _ := extractExactStringField(readRPC(t, r1).Result, "sessionId")
	_ = c1.Close()

	c2, r2 := dialMuxClient(ctx, m)
	defer func() { _ = c2.Close() }()
	// Give disconnect a tick to register closingSessions.
	time.Sleep(15 * time.Millisecond)
	writeRPC(t, c2, map[string]any{"jsonrpc": "2.0", "id": 10, "method": "session/resume", "params": map[string]any{"sessionId": sid, "cwd": "/tmp"}})
	// Because wait runs off the read loop, initialize on the same connection must still succeed immediately!
	writeRPC(t, c2, map[string]any{"jsonrpc": "2.0", "id": 11, "method": "initialize", "params": map[string]any{"protocolVersion": 1}})

	gotInit := false
	gotTimeoutErr := false
	for !gotInit || !gotTimeoutErr {
		msg := readRPC(t, r2)
		switch string(msg.ID) {
		case "11":
			if len(msg.Error) > 0 {
				t.Fatalf("init failed: %s", string(msg.Error))
			}
			gotInit = true
		case "10":
			if len(msg.Error) == 0 {
				t.Fatalf("expected timeout error on wedged close, got %+v", msg)
			}
			gotTimeoutErr = true
		}
	}
}

func TestCancelRequestBidirectional(t *testing.T) {
	pb, backend := newPipeBackend()
	srv := startFakeACPServer(t, pb)
	srv.holdPromptCh = make(chan struct{})
	m := New(backend, log.New(io.Discard, "", 0), nil)
	defer func() {
		close(srv.holdPromptCh)
		pb.closeBackendSide()
		m.Shutdown()
		<-srv.done
	}()

	ctx := context.Background()
	c1, r1 := dialMuxClient(ctx, m)
	defer func() { _ = c1.Close() }()
	writeRPC(t, c1, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "session/new", "params": map[string]any{"cwd": "/tmp"}})
	sid, _ := extractExactStringField(readRPC(t, r1).Result, "sessionId")

	// Start held prompt with client-local id > 2^53 to verify float64-free canonicalID mapping.
	writeRPC(t, c1, map[string]any{
		"jsonrpc": "2.0",
		"id":      json.Number("9007199254740993"),
		"method":  "session/prompt",
		"params":  map[string]any{"sessionId": sid, "prompt": []map[string]any{{"type": "text", "text": "slow"}}},
	})
	time.Sleep(20 * time.Millisecond)

	// Send real ACP $/cancel_request with requestId.
	writeRPC(t, c1, map[string]any{
		"jsonrpc": "2.0",
		"method":  "$/cancel_request",
		"params":  map[string]any{"requestId": json.Number("9007199254740993")},
	})

	select {
	case gotBackendCanonID := <-srv.cancelReqCh:
		// Backend must receive the remapped small sequential backend ID, NOT 9007199254740993.
		if gotBackendCanonID == "n:9007199254740993" {
			t.Fatalf("cancel_request leaked unmapped client requestId to backend")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for remapped $/cancel_request on backend")
	}
}

func TestBackendCancelReversePermissionRoutedToOwner(t *testing.T) {
	pb, backend := newPipeBackend()
	srv := startFakeACPServer(t, pb)
	srv.askPermission = true
	srv.cancelPermission = true
	m := New(backend, log.New(io.Discard, "", 0), nil)
	defer func() {
		pb.closeBackendSide()
		m.Shutdown()
		<-srv.done
	}()

	ctx := context.Background()
	c1, r1 := dialMuxClient(ctx, m)
	defer func() { _ = c1.Close() }()
	writeRPC(t, c1, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "session/new", "params": map[string]any{"cwd": "/tmp"}})
	sid, _ := extractExactStringField(readRPC(t, r1).Result, "sessionId")

	writeRPC(t, c1, map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "session/prompt",
		"params":  map[string]any{"sessionId": sid, "prompt": []map[string]any{{"type": "text", "text": "perm"}}},
	})
	permReq := readRPC(t, r1)
	if permReq.Method != "session/request_permission" {
		t.Fatalf("expected request_permission, got %+v", permReq)
	}
	cancelNotif := readRPC(t, r1)
	if cancelNotif.Method != "$/cancel_request" {
		t.Fatalf("expected backend $/cancel_request routed to client, got %+v", cancelNotif)
	}
	gotID, _, ok := extractCancelIDField(cancelNotif.Params)
	if !ok || string(gotID) != string(permReq.ID) {
		t.Fatalf("expected cancel requestId=%s, got %s", string(permReq.ID), string(gotID))
	}
	promptDone := readRPC(t, r1)
	if string(promptDone.ID) != "2" {
		t.Fatalf("expected prompt done id 2, got %+v", promptDone)
	}
}

func TestOrphanedInFlightSessionNewCleanedUp(t *testing.T) {
	pb, backend := newPipeBackend()
	srv := startFakeACPServer(t, pb)
	srv.onNewDelay = 100 * time.Millisecond
	m := New(backend, log.New(io.Discard, "", 0), nil)
	defer func() {
		pb.closeBackendSide()
		m.Shutdown()
		<-srv.done
	}()

	c1, _ := dialMuxClient(context.Background(), m)
	writeRPC(t, c1, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "session/new", "params": map[string]any{"cwd": "/tmp"}})
	time.Sleep(20 * time.Millisecond)
	_ = c1.Close()

	select {
	case sid := <-srv.closedCh:
		if sid == "" {
			t.Fatal("empty closed sessionId")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for orphaned session/new to be closed")
	}
}

func TestReversePermissionRoutingAndDisconnectCancel(t *testing.T) {
	pb, backend := newPipeBackend()
	srv := startFakeACPServer(t, pb)
	srv.askPermission = true
	m := New(backend, log.New(io.Discard, "", 0), nil)
	defer func() {
		pb.closeBackendSide()
		m.Shutdown()
		<-srv.done
	}()

	ctx := context.Background()

	c1, r1 := dialMuxClient(ctx, m)
	writeRPC(t, c1, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "session/new", "params": map[string]any{"cwd": "/tmp"}})
	sid1, _ := extractExactStringField(readRPC(t, r1).Result, "sessionId")

	writeRPC(t, c1, map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "session/prompt",
		"params":  map[string]any{"sessionId": sid1, "prompt": []map[string]any{{"type": "text", "text": "run"}}},
	})
	permReq := readRPC(t, r1)
	if permReq.Method != "session/request_permission" {
		t.Fatalf("expected reverse request_permission, got %+v", permReq)
	}
	writeRPC(t, c1, map[string]any{
		"jsonrpc": "2.0",
		"id":      permReq.ID,
		"result":  map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": "allow-once"}},
	})
	_ = readRPC(t, r1) // update
	promptDone := readRPC(t, r1)
	if string(promptDone.ID) != "2" {
		t.Fatalf("expected prompt done id 2, got %+v", promptDone)
	}
	_ = c1.Close()

	c2, r2 := dialMuxClient(ctx, m)
	writeRPC(t, c2, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "session/new", "params": map[string]any{"cwd": "/tmp"}})
	sid2, _ := extractExactStringField(readRPC(t, r2).Result, "sessionId")

	writeRPC(t, c2, map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "session/prompt",
		"params":  map[string]any{"sessionId": sid2, "prompt": []map[string]any{{"type": "text", "text": "drop"}}},
	})
	permReq2 := readRPC(t, r2)
	if permReq2.Method != "session/request_permission" {
		t.Fatalf("expected reverse request_permission, got %+v", permReq2)
	}
	_ = c2.Close()

	deadline := time.After(2 * time.Second)
	for {
		select {
		case sid := <-srv.permDoneCh:
			if sid != sid2 {
				continue
			}
			srv.mu.Lock()
			raw := string(srv.permReplies[sid2])
			srv.mu.Unlock()
			if raw != `{"outcome":{"outcome":"cancelled"}}` {
				t.Fatalf("expected cancelled permission fallback, got %q", raw)
			}
			return
		case <-deadline:
			t.Fatal("timed out waiting for automatic cancelled permission reply")
		}
	}
}

func TestOwnershipDuplicateIDAndCaseAmbiguity(t *testing.T) {
	pb, backend := newPipeBackend()
	srv := startFakeACPServer(t, pb)
	srv.holdPromptCh = make(chan struct{})
	m := New(backend, log.New(io.Discard, "", 0), nil)
	defer func() {
		close(srv.holdPromptCh)
		pb.closeBackendSide()
		m.Shutdown()
		<-srv.done
	}()

	ctx := context.Background()
	c1, r1 := dialMuxClient(ctx, m)
	defer func() { _ = c1.Close() }()
	c2, r2 := dialMuxClient(ctx, m)
	defer func() { _ = c2.Close() }()

	writeRPC(t, c1, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "session/new", "params": map[string]any{"cwd": "/tmp"}})
	sid, _ := extractExactStringField(readRPC(t, r1).Result, "sessionId")

	// Cross-client session/set_mode rejected.
	writeRPC(t, c2, map[string]any{"jsonrpc": "2.0", "id": 9, "method": "session/set_mode", "params": map[string]any{"sessionId": sid, "mode": "auto"}})
	if errResp := readRPC(t, r2); len(errResp.Error) == 0 {
		t.Fatalf("expected ownership error on session/set_mode, got %+v", errResp)
	}

	// Ambiguous case-variant sessionId rejected.
	_, _ = c1.Write([]byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":5,"method":"session/prompt","params":{"sessionId":%q,"SessionId":"other"}}`+"\n", sid)))
	if errResp := readRPC(t, r1); len(errResp.Error) == 0 {
		t.Fatalf("expected ambiguous sessionId error, got %+v", errResp)
	}

	// Duplicate active JSON-RPC request ID rejected cleanly.
	writeRPC(t, c1, map[string]any{"jsonrpc": "2.0", "id": 42, "method": "session/prompt", "params": map[string]any{"sessionId": sid, "prompt": []map[string]any{{"type": "text", "text": "a"}}}})
	writeRPC(t, c1, map[string]any{"jsonrpc": "2.0", "id": 42, "method": "initialize", "params": map[string]any{}})
	if errResp := readRPC(t, r1); len(errResp.Error) == 0 {
		t.Fatalf("expected duplicate in-flight id error, got %+v", errResp)
	}
}

func TestCanonicalIDPreservesLargeIntegers(t *testing.T) {
	a := canonicalID(json.RawMessage("9007199254740992"))
	b := canonicalID(json.RawMessage("9007199254740993"))
	if a == b {
		t.Fatalf("large integer IDs collided: %q == %q", a, b)
	}
}
