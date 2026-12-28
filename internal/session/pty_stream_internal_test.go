package session

import (
	"context"
	"testing"
	"time"
)

// TestBroadcastOutputDoesNotBlockOnFullQueue protects the delivery contract
// that a stalled WebSocket client (full send queue) is dropped and canceled
// instead of blocking the PTY read loop behind it. Before the non-blocking
// fix, BroadcastOutput parked on a full sendCh until the 5s write timeout,
// freezing all output handling for the tab.
func TestBroadcastOutputDoesNotBlockOnFullQueue(t *testing.T) {
	s := &ptyStreamServer{
		clients: make(map[*ptyStreamClient]struct{}),
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stalled := &ptyStreamClient{
		ctx:    ctx,
		cancel: cancel,
		sendCh: make(chan []byte, wsSendQueueDepth),
	}
	for i := 0; i < wsSendQueueDepth; i++ {
		stalled.sendCh <- []byte("queued")
	}
	s.clients[stalled] = struct{}{}
	s.clientCount.Store(1)

	delivered := make(chan bool, 1)
	go func() { delivered <- s.BroadcastOutput("tab", "block", []byte("payload")) }()

	select {
	case ok := <-delivered:
		if ok {
			t.Fatal("expected stalled client to not count as delivered")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("BroadcastOutput blocked on a full client queue")
	}

	select {
	case <-stalled.ctx.Done():
	default:
		t.Fatal("expected stalled client to be canceled so it reconnects and resyncs")
	}
}
