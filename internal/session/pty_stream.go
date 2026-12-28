package session

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

const (
	// Binary WebSocket frame type tags (must match frontend/src/store/ptyBus.ts).
	framePtyOutput byte = 0x01 // Server -> Client: [0x01][tabLen:u8][blockLen:u8][tabID][blockID][raw bytes]
	framePtyInput  byte = 0x02 // Client -> Server: [0x02][tabLen:u8][tabID][raw bytes]
	framePtyResize byte = 0x03 // Client -> Server: [0x03][tabLen:u8][tabID][rows:u16 BE][cols:u16 BE]

	wsSendQueueDepth = 256
	wsWriteTimeout   = 5 * time.Second
	wsMaxReadBytes   = 2 * 1024 * 1024
)

type ptyStreamClient struct {
	conn   *websocket.Conn
	ctx    context.Context
	cancel context.CancelFunc
	sendCh chan []byte
}

// ptyStreamServer serves a dedicated loopback-only binary WebSocket for low-latency
// bidirectional PTY I/O, bypassing Wails JSON event serialization and HTTP POST IPC.
type ptyStreamServer struct {
	ln       net.Listener
	srv      *http.Server
	token    string
	url      string
	onInput  func(tabID string, data []byte) error
	onResize func(tabID string, rows, cols int) error

	mu          sync.RWMutex
	clients     map[*ptyStreamClient]struct{}
	clientCount atomic.Int32
	closed      bool
}

func newPtyStreamServer(
	onInput func(tabID string, data []byte) error,
	onResize func(tabID string, rows, cols int) error,
) (*ptyStreamServer, error) {
	tokenBytes := make([]byte, 32)
	if _, err := rand.Read(tokenBytes); err != nil {
		return nil, fmt.Errorf("generate pty stream token: %w", err)
	}
	token := hex.EncodeToString(tokenBytes)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen pty stream loopback: %w", err)
	}

	s := &ptyStreamServer{
		ln:       ln,
		token:    token,
		url:      fmt.Sprintf("ws://%s/pty?token=%s", ln.Addr().String(), token),
		onInput:  onInput,
		onResize: onResize,
		clients:  make(map[*ptyStreamClient]struct{}),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/pty", s.handleWebSocket)
	s.srv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}

	go func() {
		if err := s.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			// Server stopped unexpectedly; manager will fall back to Wails events.
		}
	}()

	return s, nil
}

// URL returns the authenticated loopback WebSocket URL for the frontend.
func (s *ptyStreamServer) URL() string {
	if s == nil {
		return ""
	}
	return s.url
}

// HasClients reports whether at least one frontend WebSocket client is connected.
func (s *ptyStreamServer) HasClients() bool {
	if s == nil {
		return false
	}
	return s.clientCount.Load() > 0
}

// BroadcastOutput sends a raw binary PTY output frame to all connected clients.
// The send never blocks: a client whose write queue is full has stopped
// draining (stalled renderer or dead connection) and is canceled instead —
// the PTY read loop must not stall behind a slow consumer. The client
// reconnects on its own and resyncs from the frontend replay buffer.
// Returns true if delivered to at least one client.
func (s *ptyStreamServer) BroadcastOutput(tabID, blockID string, data []byte) bool {
	if s == nil || len(data) == 0 || s.clientCount.Load() == 0 {
		return false
	}
	if len(tabID) > 255 || len(blockID) > 255 {
		return false
	}

	frame := encodePtyOutputFrame(tabID, blockID, data)

	s.mu.RLock()
	if s.closed || len(s.clients) == 0 {
		s.mu.RUnlock()
		return false
	}
	targets := make([]*ptyStreamClient, 0, len(s.clients))
	for c := range s.clients {
		targets = append(targets, c)
	}
	s.mu.RUnlock()

	delivered := false
	for _, c := range targets {
		select {
		case c.sendCh <- frame:
			delivered = true
		default:
			// Queue full: the writeLoop is stuck on this client. Drop it so
			// output delivery (and the PTY read loop behind it) never blocks.
			c.cancel()
		}
	}
	return delivered
}

// Close shuts down the loopback WebSocket server and disconnects all clients.
func (s *ptyStreamServer) Close() {
	if s == nil {
		return
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	clients := make([]*ptyStreamClient, 0, len(s.clients))
	for c := range s.clients {
		clients = append(clients, c)
	}
	s.clients = make(map[*ptyStreamClient]struct{})
	s.clientCount.Store(0)
	s.mu.Unlock()

	for _, c := range clients {
		c.cancel()
		_ = c.conn.Close(websocket.StatusGoingAway, "server shutting down")
	}

	_ = s.srv.Close()
	_ = s.ln.Close()
}

func (s *ptyStreamServer) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	gotToken := r.URL.Query().Get("token")
	if subtle.ConstantTimeCompare([]byte(gotToken), []byte(s.token)) != 1 {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	// Origin is wails://wails.localhost (production) or http://localhost:<port> (dev),
	// which differs from 127.0.0.1:<ephemeral>; authentication is enforced via random token.
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true,
	})
	if err != nil {
		return
	}
	conn.SetReadLimit(wsMaxReadBytes)

	ctx, cancel := context.WithCancel(r.Context())
	client := &ptyStreamClient{
		conn:   conn,
		ctx:    ctx,
		cancel: cancel,
		sendCh: make(chan []byte, wsSendQueueDepth),
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		cancel()
		_ = conn.Close(websocket.StatusGoingAway, "server closed")
		return
	}
	s.clients[client] = struct{}{}
	s.clientCount.Store(int32(len(s.clients)))
	s.mu.Unlock()

	defer func() {
		cancel()
		s.mu.Lock()
		if _, ok := s.clients[client]; ok {
			delete(s.clients, client)
			s.clientCount.Store(int32(len(s.clients)))
		}
		s.mu.Unlock()
		_ = conn.CloseNow()
	}()

	go s.writeLoop(client)
	s.readLoop(client)
}

func (s *ptyStreamServer) writeLoop(c *ptyStreamClient) {
	for {
		select {
		case <-c.ctx.Done():
			return
		case frame := <-c.sendCh:
			writeCtx, cancel := context.WithTimeout(c.ctx, wsWriteTimeout)
			err := c.conn.Write(writeCtx, websocket.MessageBinary, frame)
			cancel()
			if err != nil {
				c.cancel()
				return
			}
		}
	}
}

func (s *ptyStreamServer) readLoop(c *ptyStreamClient) {
	for {
		msgType, payload, err := c.conn.Read(c.ctx)
		if err != nil {
			return
		}
		if msgType != websocket.MessageBinary || len(payload) < 2 {
			continue
		}
		s.handleClientFrame(payload)
	}
}

func (s *ptyStreamServer) handleClientFrame(frame []byte) {
	kind := frame[0]
	tabLen := int(frame[1])
	if len(frame) < 2+tabLen {
		return
	}
	tabID := string(frame[2 : 2+tabLen])
	body := frame[2+tabLen:]

	switch kind {
	case framePtyInput:
		if len(body) > 0 && s.onInput != nil {
			_ = s.onInput(tabID, body)
		}
	case framePtyResize:
		if len(body) >= 4 && s.onResize != nil {
			rows := int(binary.BigEndian.Uint16(body[0:2]))
			cols := int(binary.BigEndian.Uint16(body[2:4]))
			_ = s.onResize(tabID, rows, cols)
		}
	}
}

func encodePtyOutputFrame(tabID, blockID string, data []byte) []byte {
	tabLen := len(tabID)
	blockLen := len(blockID)
	frame := make([]byte, 3+tabLen+blockLen+len(data))
	frame[0] = framePtyOutput
	frame[1] = byte(tabLen)
	frame[2] = byte(blockLen)
	copy(frame[3:3+tabLen], tabID)
	copy(frame[3+tabLen:3+tabLen+blockLen], blockID)
	copy(frame[3+tabLen+blockLen:], data)
	return frame
}
