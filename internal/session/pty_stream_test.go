package session_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"kitsune.com.br/terminal/internal/session"
)

func buildInputFrame(tabID string, payload []byte) []byte {
	frame := make([]byte, 2+len(tabID)+len(payload))
	frame[0] = 0x02
	frame[1] = byte(len(tabID))
	copy(frame[2:2+len(tabID)], tabID)
	copy(frame[2+len(tabID):], payload)
	return frame
}

func buildResizeFrame(tabID string, rows, cols uint16) []byte {
	frame := make([]byte, 2+len(tabID)+4)
	frame[0] = 0x03
	frame[1] = byte(len(tabID))
	copy(frame[2:2+len(tabID)], tabID)
	binary.BigEndian.PutUint16(frame[2+len(tabID):4+len(tabID)], rows)
	binary.BigEndian.PutUint16(frame[4+len(tabID):6+len(tabID)], cols)
	return frame
}

func parseOutputFrame(t *testing.T, frame []byte) (tabID, blockID string, data []byte) {
	t.Helper()
	if len(frame) < 3 || frame[0] != 0x01 {
		t.Fatalf("invalid output frame header: len=%d type=%v", len(frame), frame)
	}
	tabLen := int(frame[1])
	blockLen := int(frame[2])
	if len(frame) < 3+tabLen+blockLen {
		t.Fatalf("truncated output frame: len=%d tabLen=%d blockLen=%d", len(frame), tabLen, blockLen)
	}
	tabID = string(frame[3 : 3+tabLen])
	blockID = string(frame[3+tabLen : 3+tabLen+blockLen])
	data = frame[3+tabLen+blockLen:]
	return tabID, blockID, data
}

func TestPtyStreamRejectsInvalidToken(t *testing.T) {
	mgr, err := session.NewManager(nil, newTestEmitter())
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	defer mgr.Close()

	wsURL := mgr.PtyStreamURL()
	if wsURL == "" {
		t.Fatal("expected non-empty PtyStreamURL")
	}
	baseURL, _, ok := strings.Cut(wsURL, "?")
	if !ok {
		t.Fatalf("expected token query parameter in %q", wsURL)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	_, resp, err := websocket.Dial(ctx, baseURL+"?token=wrong", nil)
	if err == nil {
		t.Fatal("expected websocket dial with wrong token to fail")
	}
	if resp != nil && resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden, got %d", resp.StatusCode)
	}
}

func TestPtyStreamBidirectionalIOAndResize(t *testing.T) {
	emitter := newTestEmitter()
	mgr, err := session.NewManager(nil, emitter)
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	defer mgr.Close()

	wsURL := mgr.PtyStreamURL()
	if wsURL == "" {
		t.Fatal("expected non-empty PtyStreamURL")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("dial pty stream: %v", err)
	}
	defer func() { _ = conn.CloseNow() }()

	tabID := mgr.GetWorkspace().ActiveTabID

	// Send resize over binary WebSocket before running command so stty size reflects it.
	if err := conn.Write(ctx, websocket.MessageBinary, buildResizeFrame(tabID, 42, 133)); err != nil {
		t.Fatalf("write resize frame: %v", err)
	}
	// Give the server readLoop a brief moment to apply TIOCSWINSZ.
	time.Sleep(50 * time.Millisecond)

	block, err := mgr.RunCommand(tabID, `sh -c 'stty size; read line; printf "ECHO:%s\n" "$line"'`)
	if err != nil {
		t.Fatalf("run command: %v", err)
	}

	// Send interactive line input over binary WebSocket.
	if err := conn.Write(ctx, websocket.MessageBinary, buildInputFrame(tabID, []byte("fast_scroll_ok\n"))); err != nil {
		t.Fatalf("write input frame: %v", err)
	}

	var received bytes.Buffer
	for !strings.Contains(received.String(), "ECHO:fast_scroll_ok") {
		msgType, frame, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("read output frame: %v (got so far: %q)", err, received.String())
		}
		if msgType != websocket.MessageBinary {
			t.Fatalf("expected binary message, got %v", msgType)
		}
		gotTab, gotBlock, data := parseOutputFrame(t, frame)
		if gotTab != tabID || gotBlock != block.ID {
			t.Fatalf("unexpected frame ids: tab=%q block=%q (want %q %q)", gotTab, gotBlock, tabID, block.ID)
		}
		received.Write(data)
	}

	fin := emitter.waitForFinishedBlock(t, block.ID, 5*time.Second)
	if fin.ExitCode == nil || *fin.ExitCode != 0 {
		t.Fatalf("expected exit 0, got %+v", fin.ExitCode)
	}
	if !strings.Contains(received.String(), "42 133") {
		t.Fatalf("expected resized dimensions '42 133' in output, got %q", received.String())
	}

	// Verify Wails EventPtyOutput was bypassed while WebSocket client was connected.
	emitter.mu.Lock()
	for _, ev := range emitter.events {
		if ev.name == session.EventPtyOutput {
			emitter.mu.Unlock()
			t.Fatal("expected EventPtyOutput to be bypassed when WebSocket client is connected")
		}
	}
	emitter.mu.Unlock()
}

func TestPtyOutputFallbackChunksSafely(t *testing.T) {
	emitter := newTestEmitter()
	mgr, err := session.NewManager(nil, emitter)
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	defer mgr.Close()

	tabID := mgr.GetWorkspace().ActiveTabID

	// Emit >6 KB of UTF-8 box-drawing + ANSI output with NO WebSocket client connected.
	block, err := mgr.RunCommand(tabID, `python3 -c 'print("\x1b[38;2;255;120;70m" + "│" * 2500 + "\x1b[0m")' 2>/dev/null || awk 'BEGIN{for(i=0;i<2500;i++) printf "\033[32m|\033[0m"; print ""}'`)
	if err != nil {
		t.Fatalf("run command: %v", err)
	}
	emitter.waitForFinishedBlock(t, block.ID, 6*time.Second)

	emitter.mu.Lock()
	defer emitter.mu.Unlock()
	ptyEvents := 0
	for _, ev := range emitter.events {
		if ev.name == session.EventPtyOutput {
			pe := ev.data.(session.PtyOutputEvent)
			ptyEvents++
			if len(pe.Data) > 2048 {
				t.Fatalf("expected fallback EventPtyOutput chunk <= 2048 bytes, got %d", len(pe.Data))
			}
			if strings.ContainsRune(pe.Data, '\uFFFD') {
				t.Fatalf("fallback chunk split a multi-byte UTF-8 rune: %q", pe.Data)
			}
		}
	}
	if ptyEvents < 2 {
		t.Fatalf("expected multiple fallback EventPtyOutput chunks, got %d", ptyEvents)
	}
}

// TestReloadReattachResyncRepaintsTUI simulates a window reload end to end:
// a TUI-style command (private modes + screen paint + SIGWINCH repaint trap)
// keeps running while a "fresh frontend" re-attaches and sends its initial
// resize at the unchanged size. The manager must re-deliver the tracked
// private modes first and then force a SIGWINCH (one-column nudge) so the app
// repaints — the exact contract ActiveTerminal relies on after Cmd+R.
func TestReloadReattachResyncRepaintsTUI(t *testing.T) {
	emitter := newTestEmitter()
	mgr, err := session.NewManager(nil, emitter)
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	defer mgr.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	conn, _, err := websocket.Dial(ctx, mgr.PtyStreamURL(), nil)
	if err != nil {
		t.Fatalf("dial pty stream: %v", err)
	}
	defer func() { _ = conn.CloseNow() }()

	tabID := mgr.GetWorkspace().ActiveTabID

	// Establish the terminal size, as the pre-reload xterm had it.
	if err := conn.Write(ctx, websocket.MessageBinary, buildResizeFrame(tabID, 42, 133)); err != nil {
		t.Fatalf("write resize frame: %v", err)
	}
	time.Sleep(50 * time.Millisecond)

	// A stand-in TUI: enables private modes, paints a frame, and repaints on
	// every SIGWINCH, staying in the foreground like vim/htop/opencode.
	block, err := mgr.RunCommand(tabID, `sh -c "printf '\\033[?1049h\\033[?1000h\\033[?1hPAINT1\\n'; trap 'printf REPAINT_DONE' WINCH; while true; do sleep 0.1; done"`)
	if err != nil {
		t.Fatalf("run command: %v", err)
	}

	var received bytes.Buffer
	readUntil := func(needle string) {
		t.Helper()
		for !strings.Contains(received.String(), needle) {
			msgType, frame, err := conn.Read(ctx)
			if err != nil {
				t.Fatalf("read output frame waiting for %q: %v (got so far: %q)", needle, err, received.String())
			}
			if msgType != websocket.MessageBinary {
				t.Fatalf("expected binary message, got %v", msgType)
			}
			gotTab, gotBlock, data := parseOutputFrame(t, frame)
			if gotTab != tabID || gotBlock != block.ID {
				t.Fatalf("unexpected frame ids: tab=%q block=%q (want %q %q)", gotTab, gotBlock, tabID, block.ID)
			}
			received.Write(data)
		}
	}

	readUntil("PAINT1")

	// Let the block age past the reattach threshold (normal block starts
	// resize within milliseconds; a reload re-attach is seconds later).
	time.Sleep(900 * time.Millisecond)

	// The fresh terminal's initial resize: same size as the PTY already has.
	if err := mgr.Resize(tabID, 42, 133); err != nil {
		t.Fatalf("resize: %v", err)
	}

	// The app must repaint in response to the forced SIGWINCH.
	readUntil("REPAINT_DONE")

	// The mode-restore prologue must have been delivered before the repaint.
	got := received.String()
	prologue := "\x1b[?1;1000;1049h"
	if idxPrologue, idxPaint := strings.Index(got, prologue), strings.Index(got, "REPAINT_DONE"); idxPrologue < 0 || idxPrologue > idxPaint {
		t.Fatalf("mode prologue %q must precede the repaint (prologue@%d repaint@%d): %q", prologue, idxPrologue, idxPaint, got)
	}
	// Prologue is delivered exactly once per reattach resize.
	if strings.Count(got, prologue) != 1 {
		t.Fatalf("expected exactly one mode prologue, got %d in %q", strings.Count(got, prologue), got)
	}
}
