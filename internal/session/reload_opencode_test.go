package session_test

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"kitsune.com.br/terminal/internal/session"
)

// Skipped unless RUN_OPENCODE_RELOAD_TEST=1: needs the real opencode binary
// and several seconds. Reproduces a window reload against a live TUI —
// pre-reload WebSocket client goes away, a fresh client re-attaches, and the
// fresh terminal's initial same-size resize must make the TUI repaint its
// screen (mode prologue first, then content).
func TestReloadReattachWithRealOpenCode(t *testing.T) {
	if _, err := exec.LookPath("opencode"); err != nil {
		t.Skip("opencode binary not available")
	}
	if os.Getenv("RUN_OPENCODE_RELOAD_TEST") == "" {
		t.Skip("set RUN_OPENCODE_RELOAD_TEST=1 to run the real-opencode reload test")
	}

	emitter := newTestEmitter()
	mgr, err := session.NewManager(nil, emitter)
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	defer mgr.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	dial := func() *websocket.Conn {
		t.Helper()
		conn, _, err := websocket.Dial(ctx, mgr.PtyStreamURL(), nil)
		if err != nil {
			t.Fatalf("dial pty stream: %v", err)
		}
		return conn
	}

	tabID := mgr.GetWorkspace().ActiveTabID

	// --- Pre-reload: terminal mounted, sized, opencode running. ---
	connA := dial()
	defer func() { _ = connA.CloseNow() }()

	if err := connA.Write(ctx, websocket.MessageBinary, buildResizeFrame(tabID, 40, 120)); err != nil {
		t.Fatalf("write resize frame: %v", err)
	}
	time.Sleep(50 * time.Millisecond)

	block, err := mgr.RunCommand(tabID, "opencode")
	if err != nil {
		t.Fatalf("run opencode: %v", err)
	}

	// emulatedTerminal answers the capability probes (CPR, DECRQM) TUIs
	// block on before their first paint, the way xterm.js does in the app.
	term := &emulatedTerminal{modes: map[string]bool{}}

	// A persistent reader goroutine per connection. coder/websocket closes
	// the connection when a Read context is canceled, so per-read deadlines
	// must never be used — idle drains just select on a timer instead.
	startReader := func(conn *websocket.Conn) chan []byte {
		ch := make(chan []byte, 256)
		go func() {
			defer close(ch)
			for {
				conn.SetReadLimit(2 * 1024 * 1024)
				msgType, frame, err := conn.Read(ctx)
				if err != nil {
					return
				}
				if msgType != websocket.MessageBinary {
					continue
				}
				gotTab, gotBlock, data := parseOutputFrame(t, frame)
				if gotTab != tabID || gotBlock != block.ID {
					continue
				}
				term.respond(t, ctx, conn, tabID, data)
				select {
				case ch <- data:
				case <-ctx.Done():
					return
				}
			}
		}()
		return ch
	}

	framesA := startReader(connA)

	// readFor collects output for d, returning bytes and frame count.
	readFor := func(ch chan []byte, d time.Duration) (int, int) {
		var total, count int
		deadline := time.After(d)
		for {
			select {
			case <-deadline:
				return total, count
			case data, ok := <-ch:
				if !ok {
					return total, count
				}
				total += len(data)
				count++
			}
		}
	}
	waitFor := func(ch chan []byte, needle string, timeout time.Duration) []byte {
		var buf bytes.Buffer
		deadline := time.After(timeout)
		for !strings.Contains(buf.String(), needle) {
			select {
			case <-deadline:
				t.Fatalf("timed out waiting for %q (got: %q)", needle, buf.String())
			case data, ok := <-ch:
				if !ok {
					t.Fatalf("stream closed waiting for %q (got: %q)", needle, buf.String())
				}
				buf.Write(data)
			}
		}
		return buf.Bytes()
	}

	// Wait for opencode to paint its TUI (alt-screen + a substantive frame).
	painted := 0
	paintBuf := waitFor(framesA, "\x1b[?1049h", 20*time.Second)
	painted += len(paintBuf)
	for painted < 4096 {
		n, _ := readFor(framesA, 2*time.Second)
		painted += n
		if n == 0 {
			break
		}
	}
	t.Logf("opencode painted %d bytes before reload", painted)
	if painted < 4096 {
		t.Fatal("opencode never painted its TUI")
	}

	blockStatus := func() session.BlockStatus {
		for _, tab := range mgr.GetWorkspace().Tabs {
			for _, b := range tab.Blocks {
				if b.ID == block.ID {
					return b.Status
				}
			}
		}
		return session.BlockStatusPending
	}

	// Phase B: a REAL size change (what a user window resize does) — one
	// SIGWINCH. opencode must repaint and survive.
	if err := mgr.Resize(tabID, 41, 120); err != nil {
		t.Fatalf("real resize: %v", err)
	}
	n, count := readFor(framesA, 4*time.Second)
	st := blockStatus()
	t.Logf("after real resize 41x120: %d bytes / %d frames, block status=%v", n, count, st)
	if st == session.BlockStatusFinished {
		t.Fatalf("opencode exited on a real resize — output %q", emitterFinishedOutput(emitter))
	}
	if n < 3000 {
		t.Fatalf("opencode did not repaint on a real resize (only %d bytes)", n)
	}

	// Phase C: same-size resize (the reattach resync nudge) while still
	// attached. Must deliver the mode prologue and two repaints (one per
	// nudge step), and leave the app alive.
	if err := mgr.Resize(tabID, 41, 120); err != nil {
		t.Fatalf("resync resize: %v", err)
	}
	n, count = readFor(framesA, 4*time.Second)
	st = blockStatus()
	t.Logf("after same-size resync: %d bytes / %d frames, block status=%v", n, count, st)
	if st == session.BlockStatusFinished {
		t.Fatalf("opencode exited on the resync nudge — output %q", emitterFinishedOutput(emitter))
	}
	if n < 3000 {
		t.Fatalf("opencode did not repaint on the resync nudge (only %d bytes)", n)
	}

	// --- Reload: old page (and its WebSocket) dies; fresh page connects. ---
	_ = connA.CloseNow()
	connB := dial()
	defer func() { _ = connB.CloseNow() }()
	framesB := startReader(connB)
	time.Sleep(100 * time.Millisecond)

	// Fresh terminal's initial resize: same size the PTY already has.
	if err := mgr.Resize(tabID, 41, 120); err != nil {
		t.Fatalf("resize: %v", err)
	}

	// --- What the fresh terminal receives: prologue first, then a repaint. ---
	// A full-screen repaint is several KB; the idle border animation emits
	// only ~100 bytes per tick, so require a substantive burst after the
	// prologue to prove the SIGWINCH actually triggered a repaint.
	var framesList [][]byte
	deadline := time.After(6 * time.Second)
collect:
	for {
		select {
		case <-deadline:
			break collect
		case data, ok := <-framesB:
			if !ok {
				break collect
			}
			framesList = append(framesList, data)
		}
	}
	st = blockStatus()
	t.Logf("post-reload: %d frames, block status=%v", len(framesList), st)
	if st == session.BlockStatusFinished {
		t.Fatalf("opencode exited during the reload reattach — output %q", emitterFinishedOutput(emitter))
	}

	prologueIdx := -1
	for i, f := range framesList {
		if isModeOnlySequence(f) {
			prologueIdx = i
			break
		}
	}
	if prologueIdx < 0 {
		t.Fatalf("no mode prologue received after reattach resize (got %d frames: %q)", len(framesList), framesList)
	}
	t.Logf("mode prologue: %q", framesList[prologueIdx])
	repaintBytes := 0
	for _, f := range framesList[prologueIdx+1:] {
		repaintBytes += len(f)
	}
	if repaintBytes < 3000 {
		t.Fatalf("opencode did not repaint after forced SIGWINCH (only %d bytes after prologue)", repaintBytes)
	}
	t.Logf("opencode repainted with %d bytes after prologue", repaintBytes)
}

// isModeOnlySequence reports whether data consists purely of private-mode
// CSI sequences (the synthesized reattach prologue), e.g.
// "ESC [ ?1000;1049 h ESC [ ?1 l".
func isModeOnlySequence(data []byte) bool {
	s := string(data)
	if len(s) == 0 {
		return false
	}
	for len(s) > 0 {
		if !strings.HasPrefix(s, "\x1b[?") {
			return false
		}
		s = s[3:]
		i := 0
		for i < len(s) && ((s[i] >= '0' && s[i] <= '9') || s[i] == ';') {
			i++
		}
		if i == 0 || i >= len(s) || (s[i] != 'h' && s[i] != 'l') {
			return false
		}
		s = s[i+1:]
	}
	return true
}

// emulatedTerminal answers the subset of terminal queries xterm.js answers.
type emulatedTerminal struct {
	modes map[string]bool
}

var (
	cprQueryRe    = regexp.MustCompile(`\x1b\[6n`)
	decrqmQueryRe = regexp.MustCompile(`\x1b\[\?([0-9;]+)\$p`)
	modeSetRe     = regexp.MustCompile(`\x1b\[\?([0-9;]+)([hl])`)
)

func (e *emulatedTerminal) respond(t *testing.T, ctx context.Context, conn *websocket.Conn, tabID string, data []byte) {
	t.Helper()
	s := string(data)
	for _, m := range modeSetRe.FindAllStringSubmatch(s, -1) {
		for _, p := range strings.Split(m[1], ";") {
			e.modes[p] = m[2] == "h"
		}
	}
	var replies []string
	if cprQueryRe.MatchString(s) {
		replies = append(replies, "\x1b[1;1R")
	}
	for _, m := range decrqmQueryRe.FindAllStringSubmatch(s, -1) {
		for _, p := range strings.Split(m[1], ";") {
			status := 2 // reset
			if e.modes[p] {
				status = 1 // set
			}
			replies = append(replies, "\x1b[?"+p+";"+strconv.Itoa(status)+"$y")
		}
	}
	for _, r := range replies {
		if err := conn.Write(ctx, websocket.MessageBinary, buildInputFrame(tabID, []byte(r))); err != nil {
			t.Errorf("write query reply %q: %v", r, err)
			return
		}
	}
}

// emitterFinishedOutput returns the finished block's output from the emitter
// for crash diagnostics.
func emitterFinishedOutput(e *testEmitter) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, ev := range e.events {
		if ev.name == session.EventBlockUpdated {
			bu := ev.data.(session.BlockUpdatedEvent)
			if bu.Block.Status == session.BlockStatusFinished {
				return bu.Block.Output
			}
		}
	}
	return ""
}
