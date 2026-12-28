package tabplugin

import (
	"context"
	"log"
	"sync"
	"time"
)

const (
	defaultPollInterval = 2 * time.Second
	minPollInterval     = 250 * time.Millisecond
	defaultPollTimeout  = 2500 * time.Millisecond
	watchDebounceWindow = 100 * time.Millisecond
)

// UpdateFunc is called whenever a tab's indicator changes (or is cleared with nil).
// It is invoked synchronously from inside the Coordinator (including while its
// internal lock is held) and must never call back into the Coordinator — doing
// so deadlocks.
type UpdateFunc func(tabID string, indicator *TabIndicator)

type tabBinding struct {
	mu           sync.Mutex
	ctx          TabContext
	plugin       Plugin
	pluginID     string
	lastEmitted  *TabIndicator
	hasEmitted   bool
	cancel       context.CancelFunc
	triggerCh    chan struct{}
	polling      bool
	pollFinished chan struct{}
}

type watcherRuntime struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// Coordinator matches active tabs to registered plugins, runs asynchronous polls and watchers,
// deduplicates indicator payloads, and emits changes through onUpdate.
type Coordinator struct {
	mu          sync.Mutex
	builtins    []Plugin
	externals   []Plugin
	plugins     []Plugin // effective order: externals first (can override builtins), then remaining builtins
	tabs        map[string]*tabBinding
	watchers    map[string]*watcherRuntime
	onUpdate    UpdateFunc
	pollTimeout time.Duration
	closed      bool
}

// NewCoordinator constructs a Coordinator with the given built-in plugins and update callback.
func NewCoordinator(builtins []Plugin, onUpdate UpdateFunc) *Coordinator {
	c := &Coordinator{
		builtins:    append([]Plugin(nil), builtins...),
		tabs:        make(map[string]*tabBinding),
		watchers:    make(map[string]*watcherRuntime),
		onUpdate:    onUpdate,
		pollTimeout: defaultPollTimeout,
	}
	c.rebuildEffectivePluginsLocked()
	return c
}

// SetPollTimeout overrides the maximum duration of a single Poll call (useful in tests).
func (c *Coordinator) SetPollTimeout(d time.Duration) {
	if d <= 0 {
		return
	}
	c.mu.Lock()
	c.pollTimeout = d
	c.mu.Unlock()
}

// RegisterBuiltin adds a built-in plugin and re-evaluates active tabs.
func (c *Coordinator) RegisterBuiltin(p Plugin) {
	if p == nil {
		return
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	// Replace existing builtin with the same ID if present.
	replaced := false
	for i, existing := range c.builtins {
		if existing.ID() == p.ID() {
			c.builtins[i] = p
			replaced = true
			break
		}
	}
	if !replaced {
		c.builtins = append(c.builtins, p)
	}
	c.rebuildEffectivePluginsLocked()
	c.rebindAllTabsLocked()
	c.mu.Unlock()
}

// LoadExternalDir discovers and loads external manifest/script plugins from dir,
// replacing any previously loaded external plugins and rebinding active tabs.
func (c *Coordinator) LoadExternalDir(dir string) ([]PluginInfo, error) {
	loaded, err := LoadExternalPlugins(dir)
	if err != nil {
		return nil, err
	}

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, nil
	}
	c.externals = loaded
	c.rebuildEffectivePluginsLocked()
	c.rebindAllTabsLocked()
	infos := c.listPluginsLocked()
	c.mu.Unlock()
	return infos, nil
}

// ListPlugins returns metadata for all currently registered plugins.
func (c *Coordinator) ListPlugins() []PluginInfo {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.listPluginsLocked()
}

func (c *Coordinator) listPluginsLocked() []PluginInfo {
	out := make([]PluginInfo, 0, len(c.plugins))
	for _, p := range c.plugins {
		out = append(out, p.Info())
	}
	return out
}

func (c *Coordinator) rebuildEffectivePluginsLocked() {
	seen := make(map[string]struct{}, len(c.externals)+len(c.builtins))
	plugins := make([]Plugin, 0, len(c.externals)+len(c.builtins))
	// External plugins take precedence over built-in plugins with the same ID.
	for _, p := range c.externals {
		if p == nil || !p.Info().Enabled {
			continue
		}
		if _, dup := seen[p.ID()]; dup {
			continue
		}
		seen[p.ID()] = struct{}{}
		plugins = append(plugins, p)
	}
	for _, p := range c.builtins {
		if p == nil || !p.Info().Enabled {
			continue
		}
		if _, dup := seen[p.ID()]; dup {
			continue
		}
		seen[p.ID()] = struct{}{}
		plugins = append(plugins, p)
	}
	c.plugins = plugins
}

// UpdateTab informs the coordinator about a running command or metadata change in a tab.
// If no plugin matches, any active indicator for the tab is cleared.
func (c *Coordinator) UpdateTab(tabCtx TabContext) {
	if tabCtx.TabID == "" {
		return
	}

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}

	matched := c.matchPluginLocked(tabCtx)
	binding, exists := c.tabs[tabCtx.TabID]

	if matched == nil {
		if exists {
			delete(c.tabs, tabCtx.TabID)
			c.stopBindingLocked(binding, true)
			c.syncWatchersLocked()
		}
		c.mu.Unlock()
		return
	}

	if exists && binding.plugin == matched {
		binding.mu.Lock()
		changed := binding.ctx != tabCtx
		binding.ctx = tabCtx
		triggerCh := binding.triggerCh
		binding.mu.Unlock()
		c.mu.Unlock()
		if changed {
			signalNonBlocking(triggerCh)
		}
		return
	}

	// Either new binding or switching to a different plugin.
	if exists {
		c.stopBindingLocked(binding, true)
	}

	b := c.startBindingLocked(tabCtx, matched)
	c.tabs[tabCtx.TabID] = b
	c.syncWatchersLocked()
	c.mu.Unlock()
}

// ClearTab stops any active plugin polling for tabID and clears its indicator.
func (c *Coordinator) ClearTab(tabID string) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	binding, ok := c.tabs[tabID]
	if !ok {
		c.mu.Unlock()
		return
	}
	delete(c.tabs, tabID)
	c.stopBindingLocked(binding, true)
	c.syncWatchersLocked()
	c.mu.Unlock()
}

// RemoveTab stops polling for a closed tab without emitting a redundant clear event.
func (c *Coordinator) RemoveTab(tabID string) {
	c.mu.Lock()
	binding, ok := c.tabs[tabID]
	if !ok {
		c.mu.Unlock()
		return
	}
	delete(c.tabs, tabID)
	c.stopBindingLocked(binding, false)
	c.syncWatchersLocked()
	c.mu.Unlock()
}

// Close shuts down all tab pollers and plugin watchers.
func (c *Coordinator) Close() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	tabs := c.tabs
	c.tabs = make(map[string]*tabBinding)
	watchers := c.watchers
	c.watchers = make(map[string]*watcherRuntime)
	c.mu.Unlock()

	for _, b := range tabs {
		b.mu.Lock()
		plugin := b.plugin
		tabID := b.ctx.TabID
		cancel := b.cancel
		b.cancel = nil
		b.mu.Unlock()
		if unbindable, ok := plugin.(UnbindPlugin); ok {
			unbindable.OnTabUnbind(tabID)
		}
		if cancel != nil {
			cancel()
		}
	}
	for _, w := range watchers {
		w.cancel()
	}
	for _, w := range watchers {
		<-w.done
	}
}

func (c *Coordinator) matchPluginLocked(tabCtx TabContext) Plugin {
	if tabCtx.Program == "" && tabCtx.Command == "" {
		return nil
	}
	for _, p := range c.plugins {
		if safeMatch(p, tabCtx) {
			return p
		}
	}
	return nil
}

func safeMatch(p Plugin, tabCtx TabContext) (matched bool) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("tabplugin %q panic in Match: %v", p.ID(), r)
			matched = false
		}
	}()
	return p.Match(tabCtx)
}

func (c *Coordinator) rebindAllTabsLocked() {
	for tabID, old := range c.tabs {
		old.mu.Lock()
		tabCtx := old.ctx
		old.mu.Unlock()

		matched := c.matchPluginLocked(tabCtx)
		if matched == old.plugin {
			continue
		}
		c.stopBindingLocked(old, matched == nil)
		if matched == nil {
			delete(c.tabs, tabID)
			continue
		}
		c.tabs[tabID] = c.startBindingLocked(tabCtx, matched)
	}
	c.syncWatchersLocked()
}

func (c *Coordinator) startBindingLocked(tabCtx TabContext, p Plugin) *tabBinding {
	ctx, cancel := context.WithCancel(context.Background())
	b := &tabBinding{
		ctx:       tabCtx,
		plugin:    p,
		pluginID:  p.ID(),
		cancel:    cancel,
		triggerCh: make(chan struct{}, 1),
	}

	interval := p.PollInterval()
	if interval <= 0 {
		interval = defaultPollInterval
	}
	if interval < minPollInterval {
		interval = minPollInterval
	}

	go c.pollLoop(ctx, b, interval)
	return b
}

func (c *Coordinator) stopBindingLocked(b *tabBinding, emitClear bool) {
	plugin := b.plugin
	tabID := b.ctx.TabID
	b.mu.Lock()
	cancel := b.cancel
	b.cancel = nil
	hadIndicator := b.hasEmitted && b.lastEmitted != nil
	b.lastEmitted = nil
	b.hasEmitted = true
	b.mu.Unlock()

	// Notify stateful plugins (e.g. OpenCode session claims) that the tab no
	// longer matches them. Synchronous under c.mu: OnTabUnbind must not call
	// back into the Coordinator (same contract as onUpdate).
	if unbindable, ok := plugin.(UnbindPlugin); ok {
		unbindable.OnTabUnbind(tabID)
	}

	if cancel != nil {
		cancel()
	}
	if emitClear && hadIndicator && c.onUpdate != nil {
		// Emit the clear synchronously so it is always delivered BEFORE a
		// replacement binding's first poll result: an async `go` here can
		// land after the new indicator and blank it until the next poll
		// tick. Safe under c.mu because onUpdate (the manager's indicator
		// handler) never calls back into the Coordinator.
		c.onUpdate(tabID, nil)
	}
}

func (c *Coordinator) pollLoop(ctx context.Context, b *tabBinding, interval time.Duration) {
	// Poll immediately on match so indicators appear promptly.
	c.runSinglePoll(ctx, b)

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.runSinglePoll(ctx, b)
		case <-b.triggerCh:
			c.runSinglePoll(ctx, b)
		}
	}
}

func (c *Coordinator) runSinglePoll(parentCtx context.Context, b *tabBinding) {
	b.mu.Lock()
	if parentCtx.Err() != nil {
		b.mu.Unlock()
		return
	}
	tabCtx := b.ctx
	plugin := b.plugin
	b.mu.Unlock()

	c.mu.Lock()
	timeout := c.pollTimeout
	onUpdate := c.onUpdate
	c.mu.Unlock()

	pollCtx, cancel := context.WithTimeout(parentCtx, timeout)
	defer cancel()

	ind, err := safePoll(pollCtx, plugin, tabCtx)
	if parentCtx.Err() != nil {
		return
	}
	if err != nil {
		// Keep previous indicator on transient poll errors rather than flickering.
		return
	}

	if ind != nil {
		if ind.PluginID == "" {
			ind.PluginID = plugin.ID()
		}
		if ind.UpdatedAt == 0 {
			ind.UpdatedAt = time.Now().UnixMilli()
		}
	}

	b.mu.Lock()
	if parentCtx.Err() != nil {
		b.mu.Unlock()
		return
	}
	if b.hasEmitted && b.lastEmitted.EqualContent(ind) {
		b.mu.Unlock()
		return
	}
	b.lastEmitted = ind.Clone()
	b.hasEmitted = true
	b.mu.Unlock()

	if onUpdate != nil {
		onUpdate(tabCtx.TabID, ind.Clone())
	}
}

func safePoll(ctx context.Context, p Plugin, tab TabContext) (ind *TabIndicator, err error) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("tabplugin %q panic in Poll: %v", p.ID(), r)
			ind = nil
			err = nil
		}
	}()
	return p.Poll(ctx, tab)
}

// syncWatchersLocked starts WatchPlugin goroutines for plugins with >=1 active tab
// and stops watchers whose plugins have 0 active tabs.
func (c *Coordinator) syncWatchersLocked() {
	activeWatchPlugins := make(map[string]WatchPlugin)
	for _, b := range c.tabs {
		if wp, ok := b.plugin.(WatchPlugin); ok {
			activeWatchPlugins[wp.ID()] = wp
		}
	}

	// Stop watchers no longer needed.
	for id, wr := range c.watchers {
		if _, needed := activeWatchPlugins[id]; !needed {
			wr.cancel()
			delete(c.watchers, id)
		}
	}

	// Start watchers for newly active watch plugins.
	for id, wp := range activeWatchPlugins {
		if _, running := c.watchers[id]; running {
			continue
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		wr := &watcherRuntime{cancel: cancel, done: done}
		c.watchers[id] = wr

		pluginID := id
		plugin := wp
		go func() {
			defer close(done)
			defer func() {
				if r := recover(); r != nil {
					log.Printf("tabplugin %q panic in StartWatch: %v", pluginID, r)
				}
			}()

			// Debounce bursts of watch events so we don't stampede polls.
			var debounceMu sync.Mutex
			var debounceTimer *time.Timer
			trigger := func() {
				debounceMu.Lock()
				if debounceTimer == nil {
					debounceTimer = time.AfterFunc(watchDebounceWindow, func() {
						c.triggerPluginTabs(pluginID)
					})
				} else {
					debounceTimer.Reset(watchDebounceWindow)
				}
				debounceMu.Unlock()
			}
			defer func() {
				debounceMu.Lock()
				if debounceTimer != nil {
					debounceTimer.Stop()
				}
				debounceMu.Unlock()
			}()

			if err := plugin.StartWatch(ctx, trigger); err != nil && ctx.Err() == nil {
				log.Printf("tabplugin %q watcher exited: %v", pluginID, err)
			}
		}()
	}
}

func (c *Coordinator) triggerPluginTabs(pluginID string) {
	c.mu.Lock()
	var channels []chan struct{}
	for _, b := range c.tabs {
		if b.pluginID == pluginID {
			channels = append(channels, b.triggerCh)
		}
	}
	c.mu.Unlock()

	for _, ch := range channels {
		signalNonBlocking(ch)
	}
}

func signalNonBlocking(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}
