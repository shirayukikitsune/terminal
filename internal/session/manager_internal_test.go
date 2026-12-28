package session

import (
	"bytes"
	"testing"
	"unicode/utf8"

	"kitsune.com.br/terminal/internal/vt"
)

// TestHandleChunkDropsStaleGeneration protects the restart invariant: PTY
// bytes from a shell that RestartTab replaced must never touch the fresh
// runtime state. A stale OSC 133;A would otherwise close the new session's
// readyCh and let RunCommand skip the readiness wait.
func TestHandleChunkDropsStaleGeneration(t *testing.T) {
	m := &Manager{}
	rt := &tabRuntime{
		tab:        Tab{ID: "tab-stale", Status: TabStatusRunning, CWD: "/original"},
		scanner:    vt.NewScanner(),
		readyCh:    make(chan struct{}),
		generation: 2,
	}
	rt.mu.Lock()
	rt.activeBlock = &Block{ID: "blk-stale", Status: BlockStatusRunning}
	rt.mu.Unlock()

	const staleGen = 1
	m.handleChunk(rt, staleGen, []byte(
		"stale-out\x1b]133;A\x07\x1b]7;file://host/stale-dir\x07\x1b]0;Stale Title\x07tail"))

	rt.mu.Lock()
	shellReady := rt.shellReady
	title := rt.terminalTitle
	cwd := rt.tab.CWD
	batchLen := rt.batchBuf.Len()
	rt.mu.Unlock()

	if shellReady {
		t.Fatal("stale OSC 133;A must not mark the replaced shell ready")
	}
	select {
	case <-rt.readyCh:
		t.Fatal("stale OSC 133;A must not close the fresh readyCh")
	default:
	}
	if title != "" {
		t.Fatalf("stale OSC 0 title must be ignored, got %q", title)
	}
	if cwd != "/original" {
		t.Fatalf("stale OSC 7 cwd must be ignored, got %q", cwd)
	}
	if batchLen != 0 {
		t.Fatalf("stale output must not be buffered, got %d bytes", batchLen)
	}

	// Current-generation events must still apply.
	m.handleChunk(rt, 2, []byte("\x1b]133;A\x07"))
	rt.mu.Lock()
	shellReady = rt.shellReady
	rt.mu.Unlock()
	if !shellReady {
		t.Fatal("current-generation prompt must mark the shell ready")
	}
	select {
	case <-rt.readyCh:
	default:
		t.Fatal("current-generation prompt must close readyCh")
	}
}

// TestSplitOutputChunks guards the fallback event chunk contract: segments
// never exceed the raw cap, never split a UTF-8 rune, reassemble to the
// input, and keep their worst-case JSON encoding under the Wails inline
// event budget (escape-heavy output expands up to 6x under encoding/json).
func TestSplitOutputChunks(t *testing.T) {
	cases := []struct {
		name string
		data []byte
	}{
		{"plain ascii", bytes.Repeat([]byte("hello world "), 400)},
		{"utf8 runes", bytes.Repeat([]byte("│▮→"), 900)},
		{"mixed sgr", bytes.Repeat([]byte("\x1b[38;2;255;120;70m█\x1b[0m"), 300)},
		{"pure escapes", bytes.Repeat([]byte{0x1b}, 3000)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			segs := splitOutputChunks(tc.data, outputFlushChunkFallback, wailsEventJSONBudget)
			if len(segs) == 0 {
				t.Fatal("expected at least one segment")
			}
			var rejoined bytes.Buffer
			for _, seg := range segs {
				if len(seg) > outputFlushChunkFallback {
					t.Fatalf("segment of %d bytes exceeds raw cap %d", len(seg), outputFlushChunkFallback)
				}
				if !utf8.Valid(seg) {
					t.Fatalf("segment splits a UTF-8 rune: %q", seg)
				}
				cost := 0
				for _, b := range seg {
					cost += jsonByteExpansion(b)
				}
				if cost > wailsEventJSONBudget {
					t.Fatalf("segment worst-case JSON cost %d exceeds budget %d", cost, wailsEventJSONBudget)
				}
				rejoined.Write(seg)
			}
			if !bytes.Equal(rejoined.Bytes(), tc.data) {
				t.Fatal("segments must reassemble to the original input")
			}
		})
	}
}
