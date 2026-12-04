package mux

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// MaxLineBytes bounds a single NDJSON RPC frame to prevent unbounded memory growth.
	MaxLineBytes = 64 * 1024 * 1024
	// MaxClientQueueBytes caps buffered outbound bytes per slow client.
	MaxClientQueueBytes = 16 * 1024 * 1024
	// MaxClientQueueFrames caps buffered outbound frames per slow client.
	MaxClientQueueFrames = 2048
	// MaxPendingPerClient caps simultaneous in-flight RPC requests per client.
	MaxPendingPerClient = 1024
	// backendWriteQueueFrames decouples backendReadLoop from backend stdin writes to avoid pipe deadlocks.
	backendWriteQueueFrames = 2048
	// defaultCloseWaitTimeout bounds how long session/resume waits for an in-flight session/close.
	defaultCloseWaitTimeout = 15 * time.Second
	// shutdownDrainTimeout gives client writers a brief window to flush final error frames on shutdown.
	shutdownDrainTimeout = 200 * time.Millisecond
)

// Backend represents the shared stdio ACP backend (e.g. a single `dsh --profile acp` process).
type Backend interface {
	io.ReadWriteCloser
}

type rpcEnvelope struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  json.RawMessage `json:"error,omitempty"`
}

type closeEntry struct {
	ch chan struct{}
}

type pendingClientReq struct {
	client       *clientConn
	origID       json.RawMessage
	origCanonID  string
	method       string
	sessionID    string
	reservedOwn  bool // true if sessionOwners[sessionID] was claimed before forwarding
	closeEntry   *closeEntry
}

type pendingBackendReq struct {
	client      *clientConn
	origID      json.RawMessage
	origCanonID string
	revID       string
	method      string
}

type clientConn struct {
	id         uint64
	rwc        io.ReadWriteCloser
	mux        *Multiplexer
	closeOnce  sync.Once
	closedCh   chan struct{}
	writeDone  chan struct{}
	writeErr   atomic.Bool

	// Outbound queue guarded by qMu + qCond for byte-budgeted backpressure and clean drain.
	qMu      sync.Mutex
	qCond    *sync.Cond
	qLines   [][]byte
	qBytes   int
	qClosing bool

	// ownedSessions is guarded by mux.mu.
	ownedSessions map[string]struct{}
}

// Multiplexer shares one ACP stdio backend across many concurrent ACP clients.
type Multiplexer struct {
	backend Backend
	logger  *log.Logger

	closeWaitTimeout time.Duration

	backendWriteCh   chan []byte
	backendWriteDone chan struct{}

	mu               sync.Mutex
	closed           bool
	pendingAccepts   int
	nextClientID     uint64
	nextBackendReqID int64
	nextReverseReqID int64

	clients          map[uint64]*clientConn
	sessionOwners    map[string]*clientConn
	closingSessions  map[string]*closeEntry
	pendingFromCli   map[int64]*pendingClientReq
	pendingFromBack  map[string]*pendingBackendReq // revID -> pending
	backendRevIndex  map[string]string             // canonical(backendOrigID) -> revID
	clientReqIndex   map[uint64]map[string]int64   // clientID -> canonical(origID) -> backendReqID

	onActivityChange func()

	doneCh   chan struct{}
	doneOnce sync.Once
	wg       sync.WaitGroup
}

// New creates a Multiplexer attached to backend and starts its background I/O loops.
func New(backend Backend, logger *log.Logger, onActivityChange func()) *Multiplexer {
	if logger == nil {
		logger = log.New(io.Discard, "", 0)
	}
	m := &Multiplexer{
		backend:          backend,
		logger:           logger,
		closeWaitTimeout: defaultCloseWaitTimeout,
		backendWriteCh:   make(chan []byte, backendWriteQueueFrames),
		backendWriteDone: make(chan struct{}),
		clients:          make(map[uint64]*clientConn),
		sessionOwners:    make(map[string]*clientConn),
		closingSessions:  make(map[string]*closeEntry),
		pendingFromCli:   make(map[int64]*pendingClientReq),
		pendingFromBack:  make(map[string]*pendingBackendReq),
		backendRevIndex:  make(map[string]string),
		clientReqIndex:   make(map[uint64]map[string]int64),
		onActivityChange: onActivityChange,
		doneCh:           make(chan struct{}),
	}
	m.wg.Add(2)
	go m.backendWriteLoop()
	go m.backendReadLoop()
	return m
}

// Done closes when the backend exits or the multiplexer shuts down.
func (m *Multiplexer) Done() <-chan struct{} {
	return m.doneCh
}

// Shutdown closes all clients, stops the backend, and waits for background loops to exit.
func (m *Multiplexer) Shutdown() {
	m.failAllAndClose("multiplexer shutting down")
	_ = m.backend.Close()
	m.wg.Wait()
}

// Stats returns active client count and active owned session count.
func (m *Multiplexer) Stats() (activeClients int, activeSessions int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.clients), len(m.sessionOwners)
}

// IsIdle reports whether there are no active clients, sessions, closing sessions, or in-flight requests.
func (m *Multiplexer) IsIdle() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.isIdleLocked()
}

func (m *Multiplexer) isIdleLocked() bool {
	return m.pendingAccepts == 0 &&
		len(m.clients) == 0 &&
		len(m.sessionOwners) == 0 &&
		len(m.closingSessions) == 0 &&
		len(m.pendingFromCli) == 0
}

// BeginAccept reserves a slot before ServeClient registers an accepted connection,
// preventing idle shutdown from closing the daemon mid-accept.
func (m *Multiplexer) BeginAccept() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return false
	}
	m.pendingAccepts++
	m.notifyActivityLocked()
	return true
}

// CancelAccept releases a reservation from BeginAccept if ServeClient is not invoked.
func (m *Multiplexer) CancelAccept() {
	m.mu.Lock()
	if m.pendingAccepts > 0 {
		m.pendingAccepts--
	}
	m.notifyActivityLocked()
	m.mu.Unlock()
}

// TryBeginIdleShutdown atomically closes the multiplexer only if it is completely idle.
func (m *Multiplexer) TryBeginIdleShutdown() bool {
	m.mu.Lock()
	if m.closed || !m.isIdleLocked() {
		m.mu.Unlock()
		return false
	}
	m.closed = true
	m.mu.Unlock()
	m.doneOnce.Do(func() {
		close(m.doneCh)
	})
	return true
}

// ServeClient attaches one client connection and blocks until it disconnects or the mux shuts down.
func (m *Multiplexer) ServeClient(ctx context.Context, rwc io.ReadWriteCloser) {
	m.ServeAcceptedClient(ctx, rwc, false)
}

// ServeAcceptedClient attaches a client connection, optionally consuming a BeginAccept reservation.
func (m *Multiplexer) ServeAcceptedClient(ctx context.Context, rwc io.ReadWriteCloser, fromAccept bool) {
	m.mu.Lock()
	if fromAccept && m.pendingAccepts > 0 {
		m.pendingAccepts--
	}
	if m.closed {
		m.notifyActivityLocked()
		m.mu.Unlock()
		_ = rwc.Close()
		return
	}
	m.nextClientID++
	c := &clientConn{
		id:            m.nextClientID,
		rwc:           rwc,
		mux:           m,
		closedCh:      make(chan struct{}),
		writeDone:     make(chan struct{}),
		ownedSessions: make(map[string]struct{}),
	}
	c.qCond = sync.NewCond(&c.qMu)
	m.clients[c.id] = c
	m.clientReqIndex[c.id] = make(map[string]int64)
	m.notifyActivityLocked()
	m.mu.Unlock()

	defer m.handleClientDisconnect(c)

	ctxDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			c.closeNow()
		case <-m.doneCh:
			c.drainAndClose(shutdownDrainTimeout)
		case <-ctxDone:
		}
	}()
	defer close(ctxDone)

	go c.writeLoop()

	c.readLoop()
	// Allow any already-queued responses (e.g. final session/close reply on half-close) to flush briefly.
	c.drainAndClose(shutdownDrainTimeout)
	<-c.writeDone
}

func (c *clientConn) closeNow() {
	c.qMu.Lock()
	c.qClosing = true
	c.qLines = nil
	c.qBytes = 0
	c.qCond.Broadcast()
	c.qMu.Unlock()

	c.closeOnce.Do(func() {
		close(c.closedCh)
		_ = c.rwc.Close()
	})
}

func (c *clientConn) drainAndClose(timeout time.Duration) {
	c.qMu.Lock()
	c.qClosing = true
	c.qCond.Broadcast()
	c.qMu.Unlock()

	select {
	case <-c.writeDone:
	case <-time.After(timeout):
	}
	c.closeNow()
}

func (c *clientConn) enqueue(line []byte, droppable bool) bool {
	if c.writeErr.Load() {
		return false
	}
	c.qMu.Lock()
	if c.qClosing {
		c.qMu.Unlock()
		return false
	}
	if len(c.qLines) >= MaxClientQueueFrames || c.qBytes+len(line) > MaxClientQueueBytes {
		if droppable {
			c.qMu.Unlock()
			c.mux.logger.Printf("client %d outbound queue full; dropping update frame (%d bytes)", c.id, len(line))
			return true
		}
		c.qMu.Unlock()
		c.writeErr.Store(true)
		c.mux.logger.Printf("client %d outbound queue exceeded budget; closing connection", c.id)
		c.closeNow()
		return false
	}
	c.qLines = append(c.qLines, line)
	c.qBytes += len(line)
	c.qCond.Signal()
	c.qMu.Unlock()
	return true
}

func (c *clientConn) writeLoop() {
	defer close(c.writeDone)
	for {
		c.qMu.Lock()
		for len(c.qLines) == 0 && !c.qClosing {
			c.qCond.Wait()
		}
		if len(c.qLines) == 0 && c.qClosing {
			c.qMu.Unlock()
			return
		}
		line := c.qLines[0]
		c.qLines[0] = nil
		c.qLines = c.qLines[1:]
		if len(c.qLines) == 0 {
			c.qLines = nil
		}
		c.qBytes -= len(line)
		c.qMu.Unlock()

		if len(line) == 0 {
			continue
		}
		if line[len(line)-1] != '\n' {
			line = append(line, '\n')
		}
		if _, err := c.rwc.Write(line); err != nil {
			c.writeErr.Store(true)
			c.closeNow()
			return
		}
	}
}

func (c *clientConn) readLoop() {
	reader := bufio.NewReaderSize(c.rwc, 64*1024)
	for {
		line, err := readBoundedLine(reader, MaxLineBytes)
		if len(line) > 0 {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 {
				c.mux.handleClientMessage(c, trimmed)
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
				select {
				case <-c.closedCh:
				default:
					c.mux.logger.Printf("client %d read error: %v", c.id, err)
				}
			}
			return
		}
	}
}

func readBoundedLine(r *bufio.Reader, maxBytes int) ([]byte, error) {
	var buf []byte
	for {
		frag, err := r.ReadSlice('\n')
		if len(buf)+len(frag) > maxBytes {
			return nil, fmt.Errorf("JSON-RPC line exceeds %d bytes", maxBytes)
		}
		buf = append(buf, frag...)
		if err == nil {
			return buf, nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return buf, err
	}
}

func (m *Multiplexer) handleClientMessage(c *clientConn, raw []byte) {
	var env rpcEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		m.logger.Printf("client %d sent invalid JSON: %v", c.id, err)
		return
	}

	hasID := len(env.ID) > 0 && string(bytes.TrimSpace(env.ID)) != "null"
	hasMethod := env.Method != ""

	if !hasMethod && hasID {
		m.handleClientResponseToBackend(c, raw, env)
		return
	}
	if hasMethod && !hasID {
		m.handleClientNotification(c, raw, env)
		return
	}
	if hasMethod && hasID {
		m.handleClientRequest(c, raw, env)
		return
	}
}

func (m *Multiplexer) handleClientResponseToBackend(c *clientConn, raw []byte, env rpcEnvelope) {
	var revID string
	if err := json.Unmarshal(env.ID, &revID); err != nil {
		return
	}
	m.mu.Lock()
	pend, ok := m.pendingFromBack[revID]
	if ok && pend.client == c {
		delete(m.pendingFromBack, revID)
		if m.backendRevIndex[pend.origCanonID] == revID {
			delete(m.backendRevIndex, pend.origCanonID)
		}
	} else {
		ok = false
	}
	m.mu.Unlock()
	if !ok {
		return
	}

	rewritten, err := rewriteJSONID(raw, pend.origID)
	if err != nil {
		m.logger.Printf("failed to rewrite reverse response id: %v", err)
		return
	}
	if err := m.enqueueBackendLine(rewritten); err != nil {
		m.logger.Printf("backend write failed for reverse response: %v", err)
	}
}

func (m *Multiplexer) handleClientNotification(c *clientConn, raw []byte, env rpcEnvelope) {
	switch env.Method {
	case "session/cancel":
		sid, ok := extractExactStringField(env.Params, "sessionId")
		if !ok || sid == "" {
			return
		}
		if !m.clientOwnsSession(c, sid) {
			m.logger.Printf("client %d ignored session/cancel for unowned session %s", c.id, sid)
			return
		}
	case "$/cancel_request", "$/cancelRequest":
		reqIDRaw, keyName, ok := extractCancelIDField(env.Params)
		if !ok {
			return
		}
		canon := canonicalID(reqIDRaw)
		m.mu.Lock()
		backendID, exists := m.clientReqIndex[c.id][canon]
		m.mu.Unlock()
		if !exists {
			return
		}
		rewritten, err := rewriteCancelNotification(raw, keyName, backendID)
		if err == nil {
			_ = m.enqueueBackendLine(rewritten)
		}
		return
	default:
		if strings.HasPrefix(env.Method, "session/") {
			sid, ok := extractExactStringField(env.Params, "sessionId")
			if !ok || (sid != "" && !m.clientOwnsSession(c, sid)) {
				return
			}
		}
	}
	if err := m.enqueueBackendLine(raw); err != nil {
		m.logger.Printf("backend write failed for notification %s: %v", env.Method, err)
	}
}

func (m *Multiplexer) handleClientRequest(c *clientConn, raw []byte, env rpcEnvelope) {
	sid, sidValid := extractExactStringField(env.Params, "sessionId")
	if !sidValid {
		m.sendErrorToClient(c, env.ID, -32602, "ambiguous or invalid sessionId parameter")
		return
	}

	// For session/resume and session/load, run the wait+forward off the read loop if a close is in flight
	// so a slow close does not stall other traffic on the connection.
	if (env.Method == "session/resume" || env.Method == "session/load") && sid != "" {
		m.mu.Lock()
		closing := m.closingSessions[sid]
		m.mu.Unlock()
		if closing != nil {
			rawCopy := append([]byte(nil), raw...)
			envCopy := env
			envCopy.ID = append(json.RawMessage(nil), env.ID...)
			go func() {
				if !m.waitForClosingSession(c, sid) {
					m.sendErrorToClient(c, envCopy.ID, -32000, fmt.Sprintf("timed out waiting for previous close of session %q", sid))
					return
				}
				m.forwardClientRequest(c, rawCopy, envCopy, sid)
			}()
			return
		}
	}

	m.forwardClientRequest(c, raw, env, sid)
}

func (m *Multiplexer) forwardClientRequest(c *clientConn, raw []byte, env rpcEnvelope, sid string) {
	canonID := canonicalID(env.ID)

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		m.sendErrorToClient(c, env.ID, -32000, "ACP backend is closed")
		return
	}
	if _, alive := m.clients[c.id]; !alive {
		m.mu.Unlock()
		return
	}

	cliIdx := m.clientReqIndex[c.id]
	if len(cliIdx) >= MaxPendingPerClient {
		m.mu.Unlock()
		m.sendErrorToClient(c, env.ID, -32000, "too many concurrent in-flight requests")
		return
	}
	if _, dup := cliIdx[canonID]; dup {
		m.mu.Unlock()
		m.sendErrorToClient(c, env.ID, -32600, "duplicate in-flight JSON-RPC request id")
		return
	}

	var reservedOwn bool
	var ce *closeEntry
	var reuseCloseWait *closeEntry

	switch env.Method {
	case "session/new", "session/list":
		// No pre-existing session ownership required.
	case "session/resume", "session/load":
		if sid != "" {
			if m.closingSessions[sid] != nil {
				// Another close started right after our unlocked check; retry wait path.
				m.mu.Unlock()
				if !m.waitForClosingSession(c, sid) {
					m.sendErrorToClient(c, env.ID, -32000, fmt.Sprintf("timed out waiting for previous close of session %q", sid))
					return
				}
				m.forwardClientRequest(c, raw, env, sid)
				return
			}
			if owner, exists := m.sessionOwners[sid]; exists && owner != c {
				m.mu.Unlock()
				m.sendErrorToClient(c, env.ID, -32602, fmt.Sprintf("session is already active: %s", sid))
				return
			}
			// Reserve ownership before forwarding so early session/update notifications route to this client
			// and concurrent resumes of the same sessionId are serialized.
			if m.sessionOwners[sid] == nil {
				m.sessionOwners[sid] = c
				c.ownedSessions[sid] = struct{}{}
				reservedOwn = true
			}
		}
	case "session/close":
		if sid != "" {
			if m.sessionOwners[sid] != c {
				m.mu.Unlock()
				m.sendErrorToClient(c, env.ID, -32602, fmt.Sprintf("session %q is not owned by this connection", sid))
				return
			}
			// Release ownership immediately and attach to a single closeEntry so disconnect cannot create a duplicate close.
			delete(m.sessionOwners, sid)
			delete(c.ownedSessions, sid)
			if existing := m.closingSessions[sid]; existing != nil {
				reuseCloseWait = existing
			} else {
				ce = &closeEntry{ch: make(chan struct{})}
				m.closingSessions[sid] = ce
			}
		}
	default:
		// Enforce ownership on all other session/* methods carrying sessionId (prompt, set_config_option,
		// set_mode, set_model, fork, delete, etc.).
		if strings.HasPrefix(env.Method, "session/") && sid != "" {
			if m.sessionOwners[sid] != c {
				m.mu.Unlock()
				m.sendErrorToClient(c, env.ID, -32602, fmt.Sprintf("session %q is not owned by this connection", sid))
				return
			}
		}
	}

	if reuseCloseWait != nil {
		m.notifyActivityLocked()
		m.mu.Unlock()
		// Close is already in flight; wait for it and reply with empty result.
		go func() {
			m.waitForClosingSession(c, sid)
			resp, err := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      env.ID,
				"result":  map[string]any{},
			})
			if err == nil {
				c.enqueue(resp, false)
			}
		}()
		return
	}

	m.nextBackendReqID++
	bID := m.nextBackendReqID
	pend := &pendingClientReq{
		client:      c,
		origID:      append(json.RawMessage(nil), env.ID...),
		origCanonID: canonID,
		method:      env.Method,
		sessionID:   sid,
		reservedOwn: reservedOwn,
		closeEntry:  ce,
	}
	m.pendingFromCli[bID] = pend
	cliIdx[canonID] = bID
	m.notifyActivityLocked()
	m.mu.Unlock()

	newIDRaw, _ := json.Marshal(bID)
	rewritten, err := rewriteJSONID(raw, newIDRaw)
	if err != nil {
		m.rollbackPendingClientReq(bID)
		m.sendErrorToClient(c, env.ID, -32603, "failed to rewrite request id")
		return
	}
	if err := m.enqueueBackendLine(rewritten); err != nil {
		m.rollbackPendingClientReq(bID)
		m.sendErrorToClient(c, env.ID, -32000, fmt.Sprintf("backend write failed: %v", err))
		return
	}
}

func (m *Multiplexer) waitForClosingSession(c *clientConn, sessionID string) bool {
	timer := time.NewTimer(m.closeWaitTimeout)
	defer timer.Stop()
	for {
		m.mu.Lock()
		ce := m.closingSessions[sessionID]
		m.mu.Unlock()
		if ce == nil {
			return true
		}
		select {
		case <-ce.ch:
		case <-c.closedCh:
			return false
		case <-m.doneCh:
			return false
		case <-timer.C:
			return false
		}
	}
}

func (m *Multiplexer) clientOwnsSession(c *clientConn, sessionID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sessionOwners[sessionID] == c
}

func (m *Multiplexer) rollbackPendingClientReq(bID int64) {
	m.mu.Lock()
	pend, ok := m.pendingFromCli[bID]
	if !ok {
		m.mu.Unlock()
		return
	}
	delete(m.pendingFromCli, bID)
	if idx := m.clientReqIndex[pend.client.id]; idx != nil && idx[pend.origCanonID] == bID {
		delete(idx, pend.origCanonID)
	}
	if pend.reservedOwn && pend.sessionID != "" {
		if m.sessionOwners[pend.sessionID] == pend.client {
			delete(m.sessionOwners, pend.sessionID)
		}
		delete(pend.client.ownedSessions, pend.sessionID)
	}
	if pend.closeEntry != nil {
		m.finishClosingSessionLocked(pend.sessionID, pend.closeEntry)
	}
	m.notifyActivityLocked()
	m.mu.Unlock()
}

func (m *Multiplexer) backendWriteLoop() {
	defer m.wg.Done()
	defer close(m.backendWriteDone)
	for {
		select {
		case <-m.doneCh:
			return
		case line := <-m.backendWriteCh:
			if len(line) == 0 {
				continue
			}
			out := make([]byte, len(line)+1)
			copy(out, line)
			out[len(line)] = '\n'
			if _, err := m.backend.Write(out); err != nil {
				m.logger.Printf("backend write failed: %v", err)
				m.failAllAndClose("ACP backend write failed")
				return
			}
		}
	}
}

func (m *Multiplexer) enqueueBackendLine(line []byte) error {
	cp := append([]byte(nil), line...)
	select {
	case <-m.doneCh:
		return errors.New("ACP backend is closed")
	case m.backendWriteCh <- cp:
		return nil
	}
}

func (m *Multiplexer) backendReadLoop() {
	defer m.wg.Done()
	reader := bufio.NewReaderSize(m.backend, 64*1024)
	for {
		line, err := readBoundedLine(reader, MaxLineBytes)
		if len(line) > 0 {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 {
				m.handleBackendMessage(trimmed)
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
				m.logger.Printf("backend read ended: %v", err)
			}
			m.failAllAndClose("ACP backend exited")
			return
		}
	}
}

func (m *Multiplexer) handleBackendMessage(raw []byte) {
	var env rpcEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		m.logger.Printf("backend sent non-JSON line: %v", err)
		return
	}

	hasID := len(env.ID) > 0 && string(bytes.TrimSpace(env.ID)) != "null"
	hasMethod := env.Method != ""

	if !hasMethod && hasID {
		m.handleBackendResponse(raw, env)
		return
	}
	if hasMethod && !hasID {
		m.handleBackendNotification(raw, env)
		return
	}
	if hasMethod && hasID {
		m.handleBackendReverseRequest(raw, env)
		return
	}
}

func (m *Multiplexer) handleBackendResponse(raw []byte, env rpcEnvelope) {
	var bID int64
	if err := json.Unmarshal(env.ID, &bID); err != nil {
		return
	}

	var orphanSessionToClose string
	var orphanCloseEntry *closeEntry

	m.mu.Lock()
	pend, ok := m.pendingFromCli[bID]
	if !ok {
		m.mu.Unlock()
		return
	}
	delete(m.pendingFromCli, bID)
	if pend.client != nil {
		if idx := m.clientReqIndex[pend.client.id]; idx != nil && idx[pend.origCanonID] == bID {
			delete(idx, pend.origCanonID)
		}
	}

	isSuccess := len(env.Error) == 0 || string(bytes.TrimSpace(env.Error)) == "null"

	// Internal daemon-initiated session/close (pend.client == nil).
	if pend.client == nil {
		if pend.closeEntry != nil {
			m.finishClosingSessionLocked(pend.sessionID, pend.closeEntry)
		}
		m.notifyActivityLocked()
		m.mu.Unlock()
		return
	}

	_, clientAlive := m.clients[pend.client.id]

	switch pend.method {
	case "session/new", "session/fork":
		if isSuccess {
			if sid, ok := extractExactStringField(env.Result, "sessionId"); ok && sid != "" {
				if clientAlive {
					m.sessionOwners[sid] = pend.client
					pend.client.ownedSessions[sid] = struct{}{}
				} else if m.sessionOwners[sid] == nil && m.closingSessions[sid] == nil {
					// Atomically register closeEntry under m.mu before releasing lock.
					orphanCloseEntry = &closeEntry{ch: make(chan struct{})}
					m.closingSessions[sid] = orphanCloseEntry
					orphanSessionToClose = sid
				}
			}
		}
	case "session/resume", "session/load":
		if pend.sessionID != "" {
			if !isSuccess {
				if pend.reservedOwn {
					if m.sessionOwners[pend.sessionID] == pend.client {
						delete(m.sessionOwners, pend.sessionID)
					}
					delete(pend.client.ownedSessions, pend.sessionID)
				}
			} else if !clientAlive {
				// Client disconnected while resume/load was in flight; clean up if no one else owns it.
				if m.sessionOwners[pend.sessionID] == pend.client {
					delete(m.sessionOwners, pend.sessionID)
				}
				if m.sessionOwners[pend.sessionID] == nil && m.closingSessions[pend.sessionID] == nil {
					orphanCloseEntry = &closeEntry{ch: make(chan struct{})}
					m.closingSessions[pend.sessionID] = orphanCloseEntry
					orphanSessionToClose = pend.sessionID
				}
			}
		}
	case "session/close":
		if pend.sessionID != "" {
			if m.sessionOwners[pend.sessionID] == pend.client {
				delete(m.sessionOwners, pend.sessionID)
			}
			delete(pend.client.ownedSessions, pend.sessionID)
			if pend.closeEntry != nil {
				m.finishClosingSessionLocked(pend.sessionID, pend.closeEntry)
			}
		}
	case "session/delete":
		if isSuccess && pend.sessionID != "" {
			if m.sessionOwners[pend.sessionID] == pend.client {
				delete(m.sessionOwners, pend.sessionID)
			}
			delete(pend.client.ownedSessions, pend.sessionID)
		}
	}
	m.notifyActivityLocked()
	m.mu.Unlock()

	if orphanSessionToClose != "" {
		m.logger.Printf("closing orphaned session %s from disconnected client", orphanSessionToClose)
		m.sendInternalSessionClose(orphanSessionToClose, orphanCloseEntry)
		return
	}

	if !clientAlive {
		return
	}

	rewritten, err := rewriteJSONID(raw, pend.origID)
	if err != nil {
		m.logger.Printf("failed to restore response id for client %d: %v", pend.client.id, err)
		return
	}
	pend.client.enqueue(rewritten, false)
}

func (m *Multiplexer) handleBackendNotification(raw []byte, env rpcEnvelope) {
	// Route backend->client request cancellations via pendingFromBack instead of sessionId.
	if env.Method == "$/cancel_request" || env.Method == "$/cancelRequest" {
		reqIDRaw, keyName, ok := extractCancelIDField(env.Params)
		if !ok {
			return
		}
		canon := canonicalID(reqIDRaw)
		m.mu.Lock()
		revID, exists := m.backendRevIndex[canon]
		var owner *clientConn
		if exists {
			delete(m.backendRevIndex, canon)
			if pend := m.pendingFromBack[revID]; pend != nil {
				owner = pend.client
				delete(m.pendingFromBack, revID)
			}
		}
		m.mu.Unlock()
		if owner == nil {
			return
		}
		rewritten, err := rewriteCancelNotification(raw, keyName, revID)
		if err == nil {
			owner.enqueue(rewritten, false)
		}
		return
	}

	sid, ok := extractExactStringField(env.Params, "sessionId")
	if !ok || sid == "" {
		return
	}
	m.mu.Lock()
	owner := m.sessionOwners[sid]
	m.mu.Unlock()
	if owner == nil {
		return
	}
	// session/update frames can be dropped if a slow client exceeds its byte budget, rather than killing the turn.
	droppable := env.Method == "session/update"
	owner.enqueue(append([]byte(nil), raw...), droppable)
}

func (m *Multiplexer) handleBackendReverseRequest(raw []byte, env rpcEnvelope) {
	sid, ok := extractExactStringField(env.Params, "sessionId")
	if !ok || sid == "" {
		m.replyReverseUnavailable(env.ID, env.Method)
		return
	}

	origCanon := canonicalID(env.ID)

	m.mu.Lock()
	owner := m.sessionOwners[sid]
	if owner == nil {
		m.mu.Unlock()
		m.replyReverseUnavailable(env.ID, env.Method)
		return
	}
	m.nextReverseReqID++
	revID := fmt.Sprintf("mux-rev-%d", m.nextReverseReqID)
	m.pendingFromBack[revID] = &pendingBackendReq{
		client:      owner,
		origID:      append(json.RawMessage(nil), env.ID...),
		origCanonID: origCanon,
		revID:       revID,
		method:      env.Method,
	}
	m.backendRevIndex[origCanon] = revID
	m.mu.Unlock()

	revIDRaw, _ := json.Marshal(revID)
	rewritten, err := rewriteJSONID(raw, revIDRaw)
	if err != nil || !owner.enqueue(rewritten, false) {
		// Only send fallback reply if handleClientDisconnect has not already claimed and replied to revID.
		m.mu.Lock()
		_, stillPending := m.pendingFromBack[revID]
		if stillPending {
			delete(m.pendingFromBack, revID)
			if m.backendRevIndex[origCanon] == revID {
				delete(m.backendRevIndex, origCanon)
			}
		}
		m.mu.Unlock()
		if stillPending {
			m.replyReverseUnavailable(env.ID, env.Method)
		}
	}
}

func (m *Multiplexer) replyReverseUnavailable(origID json.RawMessage, method string) {
	var msg []byte
	if method == "session/request_permission" {
		msg, _ = json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      origID,
			"result": map[string]any{
				"outcome": map[string]any{
					"outcome": "cancelled",
				},
			},
		})
	} else {
		msg, _ = json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      origID,
			"error": map[string]any{
				"code":    -32000,
				"message": "owning ACP client disconnected",
			},
		})
	}
	if len(msg) > 0 {
		_ = m.enqueueBackendLine(msg)
	}
}

type sessionCloseTask struct {
	sid   string
	entry *closeEntry
}

func (m *Multiplexer) handleClientDisconnect(c *clientConn) {
	var toClose []sessionCloseTask
	var reverseToCancel []*pendingBackendReq

	m.mu.Lock()
	delete(m.clients, c.id)
	delete(m.clientReqIndex, c.id)

	// Atomically move owned sessions into closingSessions while still holding m.mu so a concurrent
	// session/resume on another connection cannot slip through before close is registered.
	for sid := range c.ownedSessions {
		if m.sessionOwners[sid] == c {
			delete(m.sessionOwners, sid)
			if !m.closed && m.closingSessions[sid] == nil {
				ce := &closeEntry{ch: make(chan struct{})}
				m.closingSessions[sid] = ce
				toClose = append(toClose, sessionCloseTask{sid: sid, entry: ce})
			}
		}
	}
	c.ownedSessions = nil

	for revID, pend := range m.pendingFromBack {
		if pend.client == c {
			delete(m.pendingFromBack, revID)
			if m.backendRevIndex[pend.origCanonID] == revID {
				delete(m.backendRevIndex, pend.origCanonID)
			}
			reverseToCancel = append(reverseToCancel, pend)
		}
	}
	closed := m.closed
	m.notifyActivityLocked()
	m.mu.Unlock()

	if closed {
		return
	}

	// Unblock any pending permission/reverse requests first so backend session teardown settles promptly.
	for _, pend := range reverseToCancel {
		m.replyReverseUnavailable(pend.origID, pend.method)
	}

	for _, task := range toClose {
		m.sendInternalSessionClose(task.sid, task.entry)
	}
}

func (m *Multiplexer) sendInternalSessionClose(sessionID string, ce *closeEntry) {
	cancelMsg, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"method":  "session/cancel",
		"params":  map[string]any{"sessionId": sessionID},
	})
	_ = m.enqueueBackendLine(cancelMsg)

	m.mu.Lock()
	if m.closed {
		m.finishClosingSessionLocked(sessionID, ce)
		m.notifyActivityLocked()
		m.mu.Unlock()
		return
	}
	m.nextBackendReqID++
	bID := m.nextBackendReqID
	m.pendingFromCli[bID] = &pendingClientReq{
		client:     nil,
		method:     "session/close",
		sessionID:  sessionID,
		closeEntry: ce,
	}
	m.notifyActivityLocked()
	m.mu.Unlock()

	closeMsg, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      bID,
		"method":  "session/close",
		"params":  map[string]any{"sessionId": sessionID},
	})
	if err := m.enqueueBackendLine(closeMsg); err != nil {
		m.mu.Lock()
		delete(m.pendingFromCli, bID)
		m.finishClosingSessionLocked(sessionID, ce)
		m.notifyActivityLocked()
		m.mu.Unlock()
	}
}

func (m *Multiplexer) failAllAndClose(reason string) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	pending := m.pendingFromCli
	m.pendingFromCli = make(map[int64]*pendingClientReq)
	m.clientReqIndex = make(map[uint64]map[string]int64)
	m.pendingFromBack = make(map[string]*pendingBackendReq)
	m.backendRevIndex = make(map[string]string)
	m.sessionOwners = make(map[string]*clientConn)
	for sid, ce := range m.closingSessions {
		delete(m.closingSessions, sid)
		close(ce.ch)
	}
	clients := make([]*clientConn, 0, len(m.clients))
	for _, c := range m.clients {
		clients = append(clients, c)
	}
	m.mu.Unlock()

	for _, pend := range pending {
		if pend.client != nil {
			m.sendErrorToClient(pend.client, pend.origID, -32000, reason)
		}
	}
	// Signal mux shutdown so ServeClient drains queued error frames briefly before closing sockets.
	m.doneOnce.Do(func() {
		close(m.doneCh)
	})
	for _, c := range clients {
		go c.drainAndClose(shutdownDrainTimeout)
	}
}

func (m *Multiplexer) sendErrorToClient(c *clientConn, id json.RawMessage, code int, message string) {
	payload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error": map[string]any{
			"code":    code,
			"message": message,
		},
	})
	if err == nil {
		c.enqueue(payload, false)
	}
}

func (m *Multiplexer) finishClosingSessionLocked(sessionID string, ce *closeEntry) {
	if ce != nil && m.closingSessions[sessionID] == ce {
		delete(m.closingSessions, sessionID)
		close(ce.ch)
	}
}

func (m *Multiplexer) notifyActivityLocked() {
	if m.onActivityChange != nil {
		go m.onActivityChange()
	}
}

func rewriteJSONID(raw []byte, newID json.RawMessage) ([]byte, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	obj["id"] = newID
	return json.Marshal(obj)
}

// extractExactStringField reads an exact case-sensitive string property from a JSON object and
// rejects objects containing conflicting case-variant keys (which Go's struct decoder would alias).
func extractExactStringField(raw json.RawMessage, exactKey string) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return "", true
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return "", true
	}
	var foundExact json.RawMessage
	hasExact := false
	for k, v := range obj {
		if k == exactKey {
			foundExact = v
			hasExact = true
		} else if strings.EqualFold(k, exactKey) {
			return "", false
		}
	}
	if !hasExact || string(bytes.TrimSpace(foundExact)) == "null" {
		return "", true
	}
	var s string
	if err := json.Unmarshal(foundExact, &s); err != nil {
		return "", false
	}
	return s, true
}

// extractCancelIDField extracts ACP's `requestId` (preferred) or legacy `id` from cancel params.
func extractCancelIDField(raw json.RawMessage) (val json.RawMessage, keyName string, ok bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil, "", false
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return nil, "", false
	}
	if v, exists := obj["requestId"]; exists && len(v) > 0 && string(bytes.TrimSpace(v)) != "null" {
		return v, "requestId", true
	}
	if v, exists := obj["id"]; exists && len(v) > 0 && string(bytes.TrimSpace(v)) != "null" {
		return v, "id", true
	}
	return nil, "", false
}

func rewriteCancelNotification(raw []byte, keyName string, newID any) ([]byte, error) {
	var msg map[string]json.RawMessage
	if err := json.Unmarshal(raw, &msg); err != nil {
		return nil, err
	}
	var params map[string]json.RawMessage
	if err := json.Unmarshal(msg["params"], &params); err != nil {
		return nil, err
	}
	encodedID, err := json.Marshal(newID)
	if err != nil {
		return nil, err
	}
	params[keyName] = encodedID
	encodedParams, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	msg["params"] = encodedParams
	return json.Marshal(msg)
}

func canonicalID(raw json.RawMessage) string {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return string(bytes.TrimSpace(raw))
	}
	switch x := v.(type) {
	case json.Number:
		return "n:" + x.String()
	case string:
		b, _ := json.Marshal(x)
		return "s:" + string(b)
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return string(bytes.TrimSpace(raw))
		}
		return "o:" + string(b)
	}
}
