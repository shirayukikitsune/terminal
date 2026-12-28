package tabplugin_test

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"kitsune.com.br/terminal/internal/tabplugin"
)

type stubPlugin struct {
	id           string
	program      string
	pollInterval time.Duration
	pollFn       func(ctx context.Context, tab tabplugin.TabContext) (*tabplugin.TabIndicator, error)
}

func (s *stubPlugin) ID() string { return s.id }
func (s *stubPlugin) Info() tabplugin.PluginInfo {
	return tabplugin.PluginInfo{
		ID:       s.id,
		Name:     s.id,
		Source:   "builtin",
		Enabled:  true,
		Programs: []string{s.program},
	}
}
func (s *stubPlugin) Match(tab tabplugin.TabContext) bool {
	return tab.Program == s.program
}
func (s *stubPlugin) PollInterval() time.Duration {
	return s.pollInterval
}
func (s *stubPlugin) Poll(ctx context.Context, tab tabplugin.TabContext) (*tabplugin.TabIndicator, error) {
	return s.pollFn(ctx, tab)
}

type watchStubPlugin struct {
	stubPlugin
	watchStarted atomic.Int32
	watchStopped atomic.Int32
	triggerCh    chan func()
}

func (w *watchStubPlugin) StartWatch(ctx context.Context, triggerRefresh func()) error {
	w.watchStarted.Add(1)
	defer w.watchStopped.Add(1)
	select {
	case w.triggerCh <- triggerRefresh:
	case <-ctx.Done():
		return ctx.Err()
	}
	<-ctx.Done()
	return ctx.Err()
}

type indicatorUpdate struct {
	tabID string
	ind   *tabplugin.TabIndicator
}

func TestCoordinatorDeduplicatesAndClears(t *testing.T) {
	var stateMu sync.Mutex
	curLabel := "Working"

	var updatesMu sync.Mutex
	var updates []indicatorUpdate
	notify := make(chan struct{}, 16)

	plug := &stubPlugin{
		id:           "demo",
		program:      "demo",
		pollInterval: 250 * time.Millisecond,
		pollFn: func(_ context.Context, tab tabplugin.TabContext) (*tabplugin.TabIndicator, error) {
			stateMu.Lock()
			lbl := curLabel
			stateMu.Unlock()
			return &tabplugin.TabIndicator{
				State:   tabplugin.IndicatorStateWorking,
				Summary: lbl,
				Badges: []tabplugin.IndicatorBadge{
					{ID: "s", Label: lbl, Tone: tabplugin.BadgeToneAccent},
				},
			}, nil
		},
	}

	coord := tabplugin.NewCoordinator([]tabplugin.Plugin{plug}, func(tabID string, ind *tabplugin.TabIndicator) {
		updatesMu.Lock()
		updates = append(updates, indicatorUpdate{tabID: tabID, ind: ind})
		updatesMu.Unlock()
		select {
		case notify <- struct{}{}:
		default:
		}
	})
	defer coord.Close()

	waitCount := func(want int) []indicatorUpdate {
		t.Helper()
		deadline := time.After(3 * time.Second)
		for {
			updatesMu.Lock()
			n := len(updates)
			cp := append([]indicatorUpdate(nil), updates...)
			updatesMu.Unlock()
			if n >= want {
				return cp
			}
			select {
			case <-notify:
			case <-deadline:
				t.Fatalf("timed out waiting for %d updates, got %d", want, n)
			}
		}
	}

	coord.UpdateTab(tabplugin.TabContext{TabID: "t1", Program: "demo", Command: "demo run"})
	got := waitCount(1)
	if got[0].ind == nil || got[0].ind.PluginID != "demo" || got[0].ind.Summary != "Working" {
		t.Fatalf("unexpected first update: %+v", got[0].ind)
	}

	// Wait across multiple poll ticks — identical indicator must not re-emit.
	time.Sleep(600 * time.Millisecond)
	updatesMu.Lock()
	countAfterStable := len(updates)
	updatesMu.Unlock()
	if countAfterStable != 1 {
		t.Fatalf("expected deduplicated count 1, got %d", countAfterStable)
	}

	// Change state and trigger context change -> should emit update #2.
	stateMu.Lock()
	curLabel = "Done"
	stateMu.Unlock()
	coord.UpdateTab(tabplugin.TabContext{TabID: "t1", Program: "demo", Command: "demo run", TerminalTitle: "updated"})
	got = waitCount(2)
	if got[1].ind == nil || got[1].ind.Summary != "Done" {
		t.Fatalf("unexpected second update: %+v", got[1].ind)
	}

	// ClearTab should emit nil indicator.
	coord.ClearTab("t1")
	got = waitCount(3)
	if got[2].ind != nil {
		t.Fatalf("expected nil clear update, got %+v", got[2].ind)
	}
}

func TestCoordinatorWatchPluginLifecycle(t *testing.T) {
	var polls atomic.Int32
	updates := make(chan *tabplugin.TabIndicator, 16)

	wp := &watchStubPlugin{
		stubPlugin: stubPlugin{
			id:           "watcher",
			program:      "watchapp",
			pollInterval: 10 * time.Second,
			pollFn: func(_ context.Context, _ tabplugin.TabContext) (*tabplugin.TabIndicator, error) {
				n := polls.Add(1)
				return &tabplugin.TabIndicator{
					State:   tabplugin.IndicatorStateWorking,
					Summary: string(rune('A' + n - 1)),
				}, nil
			},
		},
		triggerCh: make(chan func(), 1),
	}

	coord := tabplugin.NewCoordinator([]tabplugin.Plugin{wp}, func(_ string, ind *tabplugin.TabIndicator) {
		updates <- ind
	})
	defer coord.Close()

	// Watcher must not start when no tab matches.
	if wp.watchStarted.Load() != 0 {
		t.Fatalf("watcher should not start before a tab matches")
	}

	coord.UpdateTab(tabplugin.TabContext{TabID: "t1", Program: "watchapp"})

	var trigger func()
	select {
	case trigger = <-wp.triggerCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for StartWatch")
	}

	// First poll emits "A".
	select {
	case ind := <-updates:
		if ind == nil || ind.Summary != "A" {
			t.Fatalf("unexpected initial indicator: %+v", ind)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for initial poll")
	}

	// Triggering watcher causes immediate second poll ("B") without waiting 10s.
	trigger()
	select {
	case ind := <-updates:
		if ind == nil || ind.Summary != "B" {
			t.Fatalf("unexpected watched indicator: %+v", ind)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for watched poll")
	}

	// Clearing the last matching tab stops the watcher.
	coord.ClearTab("t1")
	deadline := time.After(2 * time.Second)
	for wp.watchStopped.Load() == 0 {
		select {
		case <-deadline:
			t.Fatal("expected watcher to stop after last matching tab cleared")
		default:
			time.Sleep(20 * time.Millisecond)
		}
	}
}

func TestCoordinatorPluginSwitchClearsBeforeNewIndicator(t *testing.T) {
	pluginA := &stubPlugin{
		id:           "alpha",
		program:      "alpha",
		pollInterval: 10 * time.Second,
		pollFn: func(_ context.Context, _ tabplugin.TabContext) (*tabplugin.TabIndicator, error) {
			return &tabplugin.TabIndicator{PluginID: "alpha", Summary: "A"}, nil
		},
	}
	pluginB := &stubPlugin{
		id:           "beta",
		program:      "beta",
		pollInterval: 10 * time.Second,
		pollFn: func(_ context.Context, _ tabplugin.TabContext) (*tabplugin.TabIndicator, error) {
			return &tabplugin.TabIndicator{PluginID: "beta", Summary: "B"}, nil
		},
	}

	var mu sync.Mutex
	var seq []*tabplugin.TabIndicator
	notify := make(chan struct{}, 8)
	coord := tabplugin.NewCoordinator([]tabplugin.Plugin{pluginA, pluginB}, func(_ string, ind *tabplugin.TabIndicator) {
		mu.Lock()
		seq = append(seq, ind)
		mu.Unlock()
		select {
		case notify <- struct{}{}:
		default:
		}
	})
	defer coord.Close()

	waitFor := func(n int) {
		t.Helper()
		deadline := time.After(3 * time.Second)
		for {
			mu.Lock()
			count := len(seq)
			mu.Unlock()
			if count >= n {
				return
			}
			select {
			case <-notify:
			case <-deadline:
				t.Fatalf("timed out waiting for %d updates, got %d", n, count)
			}
		}
	}

	// Bind the tab to plugin A and wait for its indicator.
	coord.UpdateTab(tabplugin.TabContext{TabID: "t1", Program: "alpha"})
	waitFor(1)

	// Rebind the tab to plugin B.
	coord.UpdateTab(tabplugin.TabContext{TabID: "t1", Program: "beta"})
	waitFor(3) // A's clear, then B's first indicator.

	mu.Lock()
	defer mu.Unlock()
	if len(seq) < 3 {
		t.Fatalf("expected [A-indicator, clear, B-indicator], got %d updates", len(seq))
	}
	if seq[1] != nil {
		t.Fatalf("expected nil clear at position 1, got %+v", seq[1])
	}
	if seq[2] == nil || seq[2].PluginID != "beta" || seq[2].Summary != "B" {
		t.Fatalf("expected beta indicator at position 2, got %+v", seq[2])
	}
	// A late clear would blank the fresh indicator until the next poll tick.
	for i := 3; i < len(seq); i++ {
		if seq[i] == nil {
			t.Fatalf("unexpected clear after the new indicator at position %d", i)
		}
	}
}

type unbindStubPlugin struct {
	stubPlugin
	mu      sync.Mutex
	unbound []string
}

func (u *unbindStubPlugin) OnTabUnbind(tabID string) {
	u.mu.Lock()
	u.unbound = append(u.unbound, tabID)
	u.mu.Unlock()
}

func (u *unbindStubPlugin) unbinds() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string(nil), u.unbound...)
}

// TestCoordinatorNotifiesUnbindPlugin guards the dispatch contract: every
// binding stop path (ClearTab, plugin switch via UpdateTab, and Close) must
// synchronously notify UnbindPlugin so stateful plugins can release per-tab
// resources like OpenCode session claims.
func TestCoordinatorNotifiesUnbindPlugin(t *testing.T) {
	ub := &unbindStubPlugin{
		stubPlugin: stubPlugin{
			id:           "claimy",
			program:      "claimy",
			pollInterval: 10 * time.Second,
			pollFn: func(_ context.Context, _ tabplugin.TabContext) (*tabplugin.TabIndicator, error) {
				return &tabplugin.TabIndicator{Summary: "bound"}, nil
			},
		},
	}
	other := &stubPlugin{
		id:           "other",
		program:      "otherapp",
		pollInterval: 10 * time.Second,
		pollFn: func(_ context.Context, _ tabplugin.TabContext) (*tabplugin.TabIndicator, error) {
			return &tabplugin.TabIndicator{Summary: "other"}, nil
		},
	}

	coord := tabplugin.NewCoordinator([]tabplugin.Plugin{ub, other}, func(string, *tabplugin.TabIndicator) {})
	defer coord.Close()

	// Bind, then clear: unbind fires for the cleared tab.
	coord.UpdateTab(tabplugin.TabContext{TabID: "t1", Program: "claimy"})
	coord.ClearTab("t1")
	if got := ub.unbinds(); len(got) != 1 || got[0] != "t1" {
		t.Fatalf("expected unbind(t1) after ClearTab, got %v", got)
	}

	// Rebind, then switch the tab to another plugin: unbind fires again.
	coord.UpdateTab(tabplugin.TabContext{TabID: "t1", Program: "claimy"})
	coord.UpdateTab(tabplugin.TabContext{TabID: "t1", Program: "otherapp"})
	if got := ub.unbinds(); len(got) != 2 || got[1] != "t1" {
		t.Fatalf("expected second unbind(t1) on plugin switch, got %v", got)
	}

	// Close with a live binding: unbind fires on shutdown too.
	coord.UpdateTab(tabplugin.TabContext{TabID: "t2", Program: "claimy"})
	coord.Close()
	if got := ub.unbinds(); len(got) != 3 || got[2] != "t2" {
		t.Fatalf("expected unbind(t2) on Close, got %v", got)
	}
}

func TestExternalScriptPluginLoadAndOverride(t *testing.T) {
	dir := t.TempDir()

	// Create a valid external plugin that overrides a builtin with id "mytool".
	plugDir := filepath.Join(dir, "mytool")
	if err := os.MkdirAll(plugDir, 0o755); err != nil {
		t.Fatal(err)
	}
	scriptPath := filepath.Join(plugDir, "poll.sh")
	script := `#!/bin/sh
cat >/dev/null
printf '{"state":"attention","summary":"From script","collapsedBadge":"3","badges":[{"id":"b1","icon":"bot","label":"3 jobs","tone":"info"}]}'
`
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `{
  "id": "mytool",
  "name": "My External Tool",
  "match": {
    "programs": ["mytool"]
  },
  "command": ["./poll.sh"],
  "pollIntervalMs": 500,
  "timeoutMs": 1500
}`
	if err := os.WriteFile(filepath.Join(plugDir, "plugin.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}

	// Also add an invalid manifest directory to confirm it's skipped cleanly.
	badDir := filepath.Join(dir, "broken")
	if err := os.MkdirAll(badDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(badDir, "plugin.json"), []byte(`{not valid json`), 0o644); err != nil {
		t.Fatal(err)
	}

	builtin := &stubPlugin{
		id:           "mytool",
		program:      "mytool",
		pollInterval: time.Second,
		pollFn: func(_ context.Context, _ tabplugin.TabContext) (*tabplugin.TabIndicator, error) {
			return &tabplugin.TabIndicator{Summary: "From builtin"}, nil
		},
	}

	updates := make(chan *tabplugin.TabIndicator, 8)
	coord := tabplugin.NewCoordinator([]tabplugin.Plugin{builtin}, func(_ string, ind *tabplugin.TabIndicator) {
		updates <- ind
	})
	defer coord.Close()

	infos, err := coord.LoadExternalDir(dir)
	if err != nil {
		t.Fatalf("LoadExternalDir: %v", err)
	}
	if len(infos) != 1 || infos[0].Source != "external" || infos[0].ID != "mytool" {
		t.Fatalf("expected external plugin to override builtin, got %+v", infos)
	}

	coord.UpdateTab(tabplugin.TabContext{
		TabID:   "tab-ext",
		Program: "mytool",
		Command: "mytool start",
		CWD:     dir,
	})

	select {
	case ind := <-updates:
		if ind == nil {
			t.Fatal("expected non-nil indicator from external plugin")
		}
		if ind.PluginID != "mytool" || ind.State != tabplugin.IndicatorStateAttention ||
			ind.Summary != "From script" || ind.CollapsedBadge != "3" || len(ind.Badges) != 1 {
			t.Fatalf("unexpected external indicator: %+v", ind)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for external plugin indicator")
	}
}
