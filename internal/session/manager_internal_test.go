package session

import (
	"bytes"
	"testing"
	"unicode/utf8"

	"kitsune.com.br/terminal/internal/tabplugin"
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

// TestHandlePluginIndicatorAppliesSuggestedTitle covers the plugin-suggested
// dynamic title contract: adopted while the tab has no custom name, updated
// as the session title evolves, and never overriding a user-defined name.
func TestHandlePluginIndicatorAppliesSuggestedTitle(t *testing.T) {
	m := &Manager{tabs: map[string]*tabRuntime{}}
	rt := &tabRuntime{
		tab: Tab{ID: "tab-t", Title: "opencode", Program: "opencode", CWD: "/work", Status: TabStatusRunning},
	}
	rt.activeBlock = &Block{ID: "blk-1", Status: BlockStatusRunning}
	m.tabs["tab-t"] = rt

	m.handlePluginIndicator("tab-t", &tabplugin.TabIndicator{
		PluginID:       "opencode",
		SuggestedTitle: "Custom tab title tooltips",
	})
	rt.mu.Lock()
	title, custom := rt.tab.Title, rt.tab.CustomTitle
	rt.mu.Unlock()
	if title != "Custom tab title tooltips" || custom {
		t.Fatalf("expected suggested title adopted with custom=false, got %q custom=%v", title, custom)
	}

	// Session titles evolve; a later suggestion renames the tab again.
	m.handlePluginIndicator("tab-t", &tabplugin.TabIndicator{
		PluginID:       "opencode",
		SuggestedTitle: "Refactor toolbar",
	})
	rt.mu.Lock()
	title = rt.tab.Title
	rt.mu.Unlock()
	if title != "Refactor toolbar" {
		t.Fatalf("expected evolved suggested title, got %q", title)
	}

	// A user-defined name always wins over plugin suggestions.
	rt.mu.Lock()
	rt.tab.CustomTitle = true
	rt.mu.Unlock()
	m.handlePluginIndicator("tab-t", &tabplugin.TabIndicator{
		PluginID:       "opencode",
		SuggestedTitle: "Must be ignored",
		Tooltip:        "OpenCode\nStatus: Working",
	})
	rt.mu.Lock()
	title, custom = rt.tab.Title, rt.tab.CustomTitle
	rt.mu.Unlock()
	if title != "Refactor toolbar" || !custom {
		t.Fatalf("custom title must not be overridden, got %q custom=%v", title, custom)
	}

	// Clearing the custom name and then receiving no suggestion (the plugin
	// rebound to a fallback-titled session) reverts the dynamic title to the
	// command's app name instead of leaving the stale session name.
	rt.mu.Lock()
	rt.tab.CustomTitle = false
	rt.tab.Blocks = []Block{{ID: "blk-1", Status: BlockStatusRunning, Command: "opencode"}}
	rt.mu.Unlock()
	m.handlePluginIndicator("tab-t", &tabplugin.TabIndicator{
		PluginID: "opencode",
		Summary:  "Working",
	})
	rt.mu.Lock()
	title = rt.tab.Title
	rt.mu.Unlock()
	if title != "opencode" {
		t.Fatalf("empty suggestion must revert the dynamic title to the app name, got %q", title)
	}
}
