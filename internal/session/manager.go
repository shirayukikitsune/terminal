package session

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"kitsune.com.br/terminal/internal/pty"
	"kitsune.com.br/terminal/internal/shell"
	"kitsune.com.br/terminal/internal/tabplugin"
	"kitsune.com.br/terminal/internal/tabplugin/claudecode"
	"kitsune.com.br/terminal/internal/tabplugin/opencode"
	"kitsune.com.br/terminal/internal/vt"
)

const (
	EventPtyOutput    = "terminal:pty-output"
	EventBlockCreated = "terminal:block-created"
	EventBlockUpdated = "terminal:block-updated"
	EventTabUpdated   = "terminal:tab-updated"
	EventTabIndicator = "terminal:tab-indicator"

	maxBlockOutputBytes      = 512 * 1024 // 512 KB stored per block
	maxPendingCapture        = 16 * 1024
	ptyReadBufferBytes       = 32 * 1024
	outputFlushInterval      = 2 * time.Millisecond
	outputFlushChunkWS       = 64 * 1024
	outputFlushChunkFallback = 2048 // Fallback path raw chunk cap (see splitOutputChunks)

	// A same-size resize arriving this long (ms) after a block started marks
	// a fresh terminal re-attaching to a long-running block after a frontend
	// reload — not a normal block start, whose first resize lands within
	// milliseconds of block creation. See Manager.Resize.
	reattachResyncMinAgeMs int64 = 750

	// Dwell time of the intermediate one-column-narrower size during a
	// reattach resync nudge: long enough for full-screen apps to process the
	// first genuine size change and repaint (rapid-fire same-size flips can
	// wedge some TUI render loops, e.g. opencode/opentui), short enough to
	// read as a brief shimmer rather than a layout change.
	reattachNudgeDwellMs = 200 * time.Millisecond

	// Wails v3 splices event payloads up to maxInlineEventPayload bytes of
	// marshalled JSON directly into the webview eval; anything larger is
	// parked and fetched over HTTP (one extra round-trip per event, see
	// wails v3 event_payload_store.go). Fallback chunks must therefore keep
	// their FULL event JSON under this limit even under worst-case escaping.
	wailsInlineEventLimit = 8192
	// Envelope margin for the event wrapper, field names, and tab/block ids.
	ptyEventEnvelopeOverhead = 512
	// Worst-case budget for the JSON string encoding of one chunk's Data field.
	wailsEventJSONBudget = wailsInlineEventLimit - ptyEventEnvelopeOverhead
)

// Emitter dispatches real-time events to the frontend (Wails v3 app.Event.Emit).
type Emitter interface {
	Emit(eventName string, data any)
}

// Store persists tabs and blocks across restarts.
type Store interface {
	LoadTabs() ([]Tab, error)
	UpsertTab(t Tab) error
	SetActiveTab(tabID string) error
	UpdateTabTitle(tabID, title string, custom bool) error
	UpdateTabCWD(tabID, cwd string) error
	DeleteTab(tabID string) error
	UpsertBlock(b Block) error
	SetBlockCollapsed(blockID string, collapsed bool) error
	SetAllBlocksCollapsed(tabID string, collapsed bool) error
	DeleteBlock(blockID string) error
	ClearTabBlocks(tabID string) error
}

type tabRuntime struct {
	mu                sync.Mutex
	flushMu           sync.Mutex // Serializes flushBatch deliveries; lock order is always flushMu -> mu.
	tab               Tab
	proc              pty.PTY
	size              pty.Size
	scanner           *vt.Scanner
	activeBlock       *Block
	terminalTitle     string
	pendingBuf        bytes.Buffer
	outputBuf         bytes.Buffer
	batchBuf          bytes.Buffer
	batchBlockID      string
	flushTimer        *time.Timer
	fallbackUTF8Carry []byte // Guarded by flushMu; holds 1..3 trailing bytes of a split UTF-8 rune on fallback path.
	nextSeq           int64
	shellReady        bool
	readyCh           chan struct{}
	closed            bool
	generation        uint64
}

// Manager coordinates all terminal tabs, PTY processes, block state machines, and persistence.
type Manager struct {
	mu          sync.RWMutex
	tabs        map[string]*tabRuntime
	tabOrder    []string
	activeTabID string
	store       Store
	emitter     Emitter
	stream      *ptyStreamServer
	shellInt    *shell.Integration
	plugins     *tabplugin.Coordinator
	pluginsDir  string
	defaultSize pty.Size
	closed      bool
}

// NewManager creates a SessionManager, restores persisted tabs (or creates an initial tab),
// and starts their shell sessions.
func NewManager(store Store, emitter Emitter) (*Manager, error) {
	shInt, err := shell.NewIntegration()
	if err != nil {
		return nil, err
	}

	m := &Manager{
		tabs:        make(map[string]*tabRuntime),
		store:       store,
		emitter:     emitter,
		shellInt:    shInt,
		pluginsDir:  tabplugin.DefaultPluginsDir(),
		defaultSize: pty.Size{Rows: 30, Cols: 100},
	}

	m.plugins = tabplugin.NewCoordinator(
		[]tabplugin.Plugin{opencode.New(), claudecode.New()},
		m.handlePluginIndicator,
	)
	if m.pluginsDir != "" {
		_, _ = m.plugins.LoadExternalDir(m.pluginsDir)
	}

	if stream, err := newPtyStreamServer(m.WriteInputBytes, m.Resize); err == nil {
		m.stream = stream
	}

	if err := m.hydrate(); err != nil {
		if m.stream != nil {
			m.stream.Close()
		}
		m.plugins.Close()
		_ = shInt.Close()
		return nil, err
	}
	return m, nil
}

// PtyStreamURL returns the authenticated loopback WebSocket URL for binary PTY I/O,
// or an empty string if the stream server is unavailable.
func (m *Manager) PtyStreamURL() string {
	if m.stream == nil {
		return ""
	}
	return m.stream.URL()
}

// RegisterPlugin registers a built-in tab indicator plugin (also useful for tests).
func (m *Manager) RegisterPlugin(p tabplugin.Plugin) {
	if m.plugins != nil {
		m.plugins.RegisterBuiltin(p)
	}
}

// ListPlugins returns metadata about all active built-in and external tab plugins.
func (m *Manager) ListPlugins() []tabplugin.PluginInfo {
	if m.plugins == nil {
		return []tabplugin.PluginInfo{}
	}
	return m.plugins.ListPlugins()
}

// ReloadPlugins re-scans the external plugins directory and rebinds active tabs.
func (m *Manager) ReloadPlugins() ([]tabplugin.PluginInfo, error) {
	if m.plugins == nil {
		return []tabplugin.PluginInfo{}, nil
	}
	return m.plugins.LoadExternalDir(m.pluginsDir)
}

func (m *Manager) handlePluginIndicator(tabID string, ind *tabplugin.TabIndicator) {
	rt, err := m.getTab(tabID)
	if err != nil {
		return
	}

	rt.mu.Lock()
	if rt.closed {
		rt.mu.Unlock()
		return
	}
	// Drop stale non-nil indicators if the command already finished.
	if ind != nil && rt.activeBlock == nil {
		rt.mu.Unlock()
		return
	}
	if rt.tab.Indicator.EqualContent(ind) {
		rt.mu.Unlock()
		return
	}
	rt.tab.Indicator = ind.Clone()

	// Adopt a plugin-suggested dynamic title (e.g. the OpenCode session name)
	// unless the user named this tab themselves. An empty suggestion (no
	// session bound, or a placeholder title the plugin refuses to surface)
	// reverts the dynamic title to the running command's app name so a stale
	// session name cannot linger after the plugin rebinds elsewhere.
	var titleEv *TabUpdatedEvent
	if ind != nil && !rt.tab.CustomTitle {
		title := ind.SuggestedTitle
		if title == "" {
			title = dynamicAppTitleLocked(rt)
		}
		if title != "" && title != rt.tab.Title {
			rt.tab.Title = title
			ev := makeTabUpdatedEvent(rt.tab)
			titleEv = &ev
		}
	}
	rt.mu.Unlock()

	if titleEv != nil {
		if m.store != nil {
			_ = m.store.UpdateTabTitle(tabID, titleEv.Title, false)
		}
		m.emit(EventTabUpdated, *titleEv)
	}

	m.emit(EventTabIndicator, TabIndicatorEvent{
		TabID:     tabID,
		Indicator: ind.Clone(),
	})
}

// SetEmitter replaces the event emitter (useful when Wails app is initialized after services).
func (m *Manager) SetEmitter(emitter Emitter) {
	m.mu.Lock()
	m.emitter = emitter
	m.mu.Unlock()
}

func (m *Manager) emit(name string, payload any) {
	m.mu.RLock()
	em := m.emitter
	m.mu.RUnlock()
	if em != nil {
		em.Emit(name, payload)
	}
}

func (m *Manager) hydrate() error {
	var persisted []Tab
	if m.store != nil {
		var err error
		persisted, err = m.store.LoadTabs()
		if err != nil {
			return fmt.Errorf("load persisted tabs: %w", err)
		}
	}

	if len(persisted) == 0 {
		_, err := m.CreateTab("", "")
		return err
	}

	for i, t := range persisted {
		t.Position = i
		t.Status = TabStatusStarting
		t.AltScreen = false
		if t.CWD == "" {
			t.CWD = shell.DefaultDir()
		}
		if t.Shell == "" {
			t.Shell = shell.DefaultShell()
		}
		if t.Blocks == nil {
			t.Blocks = []Block{}
		}

		var maxSeq int64
		for _, b := range t.Blocks {
			if b.Seq > maxSeq {
				maxSeq = b.Seq
			}
		}

		rt := &tabRuntime{
			tab:     t,
			size:    m.defaultSize,
			scanner: vt.NewScanner(),
			nextSeq: maxSeq,
			readyCh: make(chan struct{}),
		}

		m.mu.Lock()
		m.tabs[t.ID] = rt
		m.tabOrder = append(m.tabOrder, t.ID)
		if t.IsActive || m.activeTabID == "" {
			m.activeTabID = t.ID
		}
		m.mu.Unlock()

		if err := m.startShell(rt); err != nil {
			rt.mu.Lock()
			rt.tab.Status = TabStatusExited
			rt.mu.Unlock()
		}
	}

	return nil
}

// GetWorkspace returns the current snapshot of all tabs and the active tab ID.
func (m *Manager) GetWorkspace() WorkspaceState {
	m.mu.RLock()
	order := append([]string(nil), m.tabOrder...)
	activeID := m.activeTabID
	runtimes := make([]*tabRuntime, 0, len(order))
	for _, id := range order {
		if rt, ok := m.tabs[id]; ok {
			runtimes = append(runtimes, rt)
		}
	}
	m.mu.RUnlock()

	tabs := make([]Tab, 0, len(runtimes))
	for _, rt := range runtimes {
		rt.mu.Lock()
		cp := cloneTab(rt.tab)
		cp.IsActive = cp.ID == activeID
		rt.mu.Unlock()
		tabs = append(tabs, cp)
	}

	return WorkspaceState{
		Tabs:        tabs,
		ActiveTabID: activeID,
	}
}

// CreateTab spawns a new vertical tab with a persistent login shell.
func (m *Manager) CreateTab(title, cwd string) (Tab, error) {
	if cwd == "" {
		// Inherit active tab's cwd when available for ergonomic tab opening.
		m.mu.RLock()
		if active, ok := m.tabs[m.activeTabID]; ok {
			active.mu.Lock()
			cwd = active.tab.CWD
			active.mu.Unlock()
		}
		m.mu.RUnlock()
	}
	if cwd == "" {
		cwd = shell.DefaultDir()
	}
	if _, err := os.Stat(cwd); err != nil {
		cwd = shell.DefaultDir()
	}

	m.mu.Lock()
	pos := len(m.tabOrder)
	customTitle := strings.TrimSpace(title) != ""
	if !customTitle {
		title = defaultTabTitle(cwd, pos+1)
	} else {
		title = strings.TrimSpace(title)
	}
	tab := Tab{
		ID:          uuid.NewString(),
		Title:       title,
		CustomTitle: customTitle,
		Position:    pos,
		CWD:         cwd,
		Shell:       shell.DefaultShell(),
		IsActive:    true,
		Status:      TabStatusStarting,
		CreatedAt:   time.Now().UnixMilli(),
		Blocks:      []Block{},
	}

	rt := &tabRuntime{
		tab:     tab,
		size:    m.defaultSize,
		scanner: vt.NewScanner(),
		readyCh: make(chan struct{}),
	}

	// Demote previous active tab in memory.
	if prev, ok := m.tabs[m.activeTabID]; ok {
		prev.mu.Lock()
		prev.tab.IsActive = false
		prev.mu.Unlock()
	}

	m.tabs[tab.ID] = rt
	m.tabOrder = append(m.tabOrder, tab.ID)
	m.activeTabID = tab.ID
	m.mu.Unlock()

	if m.store != nil {
		_ = m.store.UpsertTab(tab)
		_ = m.store.SetActiveTab(tab.ID)
	}

	if err := m.startShell(rt); err != nil {
		rt.mu.Lock()
		rt.tab.Status = TabStatusExited
		rt.mu.Unlock()
		return cloneTab(rt.tab), err
	}

	rt.mu.Lock()
	out := cloneTab(rt.tab)
	rt.mu.Unlock()
	return out, nil
}

// CloseTab terminates a tab's shell and removes it from persistence.
// Returns the updated WorkspaceState (if the last tab was closed, a fresh tab is created).
func (m *Manager) CloseTab(tabID string) (WorkspaceState, error) {
	m.mu.Lock()
	rt, ok := m.tabs[tabID]
	if !ok {
		m.mu.Unlock()
		return m.GetWorkspace(), nil
	}

	delete(m.tabs, tabID)
	idx := -1
	newOrder := make([]string, 0, len(m.tabOrder)-1)
	for i, id := range m.tabOrder {
		if id == tabID {
			idx = i
			continue
		}
		newOrder = append(newOrder, id)
	}
	m.tabOrder = newOrder

	if m.activeTabID == tabID {
		if len(newOrder) > 0 {
			nextIdx := idx
			if nextIdx >= len(newOrder) {
				nextIdx = len(newOrder) - 1
			}
			m.activeTabID = newOrder[nextIdx]
		} else {
			m.activeTabID = ""
		}
	}
	activeID := m.activeTabID
	m.mu.Unlock()

	// Shut down PTY cleanly outside manager lock.
	if m.plugins != nil {
		m.plugins.RemoveTab(tabID)
	}
	rt.mu.Lock()
	rt.closed = true
	if rt.flushTimer != nil {
		rt.flushTimer.Stop()
		rt.flushTimer = nil
	}
	rt.tab.Indicator = nil
	proc := rt.proc
	rt.proc = nil
	rt.mu.Unlock()
	if proc != nil {
		_ = proc.Close()
	}

	if m.store != nil {
		_ = m.store.DeleteTab(tabID)
		if activeID != "" {
			_ = m.store.SetActiveTab(activeID)
		}
	}

	// Ensure there is always at least one open tab.
	if activeID == "" {
		if _, err := m.CreateTab("", ""); err != nil {
			return m.GetWorkspace(), err
		}
	}

	return m.GetWorkspace(), nil
}

// SetActiveTab switches the active tab and persists selection.
func (m *Manager) SetActiveTab(tabID string) error {
	m.mu.Lock()
	if _, ok := m.tabs[tabID]; !ok {
		m.mu.Unlock()
		return fmt.Errorf("tab not found: %s", tabID)
	}
	for id, rt := range m.tabs {
		rt.mu.Lock()
		rt.tab.IsActive = (id == tabID)
		rt.mu.Unlock()
	}
	m.activeTabID = tabID
	m.mu.Unlock()

	if m.store != nil {
		return m.store.SetActiveTab(tabID)
	}
	return nil
}

// dynamicAppTitleLocked returns the fallback dynamic title for a tab: the
// most recent command's app name, or the positional default before any
// command ran. Caller must hold rt.mu.
func dynamicAppTitleLocked(rt *tabRuntime) string {
	for i := len(rt.tab.Blocks) - 1; i >= 0; i-- {
		if name := extractAppName(rt.tab.Blocks[i].Command); name != "" {
			return name
		}
	}
	return defaultTabTitle(rt.tab.CWD, rt.tab.Position+1)
}

// RenameTab sets a user-defined custom title on a vertical tab and persists it.
// Passing an empty (or whitespace-only) title clears the custom name and restores
// dynamic app-based naming.
func (m *Manager) RenameTab(tabID, title string) error {
	title = strings.TrimSpace(title)
	rt, err := m.getTab(tabID)
	if err != nil {
		return err
	}

	rt.mu.Lock()
	if title == "" {
		rt.tab.CustomTitle = false
		rt.tab.Title = dynamicAppTitleLocked(rt)
	} else {
		rt.tab.Title = title
		rt.tab.CustomTitle = true
	}
	newTitle := rt.tab.Title
	isCustom := rt.tab.CustomTitle
	ev := makeTabUpdatedEvent(rt.tab)
	// Refresh plugin context so plugins react to the custom-title flag (e.g.
	// OpenCode revealing the session name in its tooltip instead of as the
	// tab title).
	var pluginCtx tabplugin.TabContext
	hasActive := rt.activeBlock != nil
	if hasActive {
		pluginCtx = makePluginContextLocked(rt)
	}
	rt.mu.Unlock()

	if m.store != nil {
		_ = m.store.UpdateTabTitle(tabID, newTitle, isCustom)
	}
	m.emit(EventTabUpdated, ev)
	if m.plugins != nil && hasActive {
		m.plugins.UpdateTab(pluginCtx)
	}
	return nil
}

// RestartTab restarts the shell process for an exited (or stuck) tab while preserving its blocks and cwd.
func (m *Manager) RestartTab(tabID string) error {
	rt, err := m.getTab(tabID)
	if err != nil {
		return err
	}

	rt.flushMu.Lock()
	rt.fallbackUTF8Carry = nil
	rt.mu.Lock()
	oldProc := rt.proc
	rt.proc = nil
	rt.activeBlock = nil
	rt.terminalTitle = ""
	rt.pendingBuf.Reset()
	rt.outputBuf.Reset()
	rt.batchBuf.Reset()
	if rt.flushTimer != nil {
		rt.flushTimer.Stop()
		rt.flushTimer = nil
	}
	rt.scanner = vt.NewScanner()
	rt.shellReady = false
	rt.readyCh = make(chan struct{})
	rt.tab.Status = TabStatusStarting
	rt.tab.AltScreen = false
	rt.tab.Program = ""
	hadIndicator := rt.tab.Indicator != nil
	rt.tab.Indicator = nil
	ev := makeTabUpdatedEvent(rt.tab)
	rt.mu.Unlock()
	rt.flushMu.Unlock()

	if m.plugins != nil {
		m.plugins.ClearTab(tabID)
	}
	if oldProc != nil {
		_ = oldProc.Close()
	}

	if hadIndicator {
		m.emit(EventTabIndicator, TabIndicatorEvent{TabID: tabID, Indicator: nil})
	}
	m.emit(EventTabUpdated, ev)
	return m.startShell(rt)
}

// RunCommand submits a command from the dedicated input bar to the tab's persistent shell,
// creating a new collapsible command block.
func (m *Manager) RunCommand(tabID, command string) (Block, error) {
	trimmed := strings.TrimRight(command, "\r\n")
	if strings.TrimSpace(trimmed) == "" {
		return Block{}, fmt.Errorf("empty command")
	}

	rt, err := m.getTab(tabID)
	if err != nil {
		return Block{}, err
	}

	// Wait briefly if the shell is still finishing initial startup.
	rt.mu.Lock()
	if rt.tab.Status == TabStatusExited || rt.proc == nil {
		rt.mu.Unlock()
		return Block{}, fmt.Errorf("shell has exited; restart tab to run commands")
	}
	if rt.activeBlock != nil {
		rt.mu.Unlock()
		return Block{}, fmt.Errorf("a command is already running in this tab")
	}
	readyCh := rt.readyCh
	alreadyReady := rt.shellReady
	rt.mu.Unlock()

	if !alreadyReady {
		select {
		case <-readyCh:
		case <-time.After(4 * time.Second):
		}
	}

	rt.mu.Lock()
	if rt.proc == nil || rt.tab.Status == TabStatusExited {
		rt.mu.Unlock()
		return Block{}, fmt.Errorf("shell is not running")
	}
	if rt.activeBlock != nil {
		rt.mu.Unlock()
		return Block{}, fmt.Errorf("a command is already running in this tab")
	}

	rt.nextSeq++
	block := Block{
		ID:          uuid.NewString(),
		TabID:       tabID,
		Seq:         rt.nextSeq,
		Command:     trimmed,
		CWD:         rt.tab.CWD,
		Status:      BlockStatusPending,
		StartedAt:   time.Now().UnixMilli(),
		IsCollapsed: false,
	}
	rt.tab.Blocks = append(rt.tab.Blocks, block)
	rt.activeBlock = &rt.tab.Blocks[len(rt.tab.Blocks)-1]
	rt.pendingBuf.Reset()
	rt.outputBuf.Reset()
	rt.batchBuf.Reset()
	// Every block mounts a brand-new xterm with default modes; forget the
	// mode state tracked for the previous block's terminal.
	rt.scanner.ResetModes()
	rt.batchBlockID = block.ID
	rt.tab.Status = TabStatusRunning
	rt.tab.Program = extractExecutableName(trimmed)
	rt.terminalTitle = ""
	hadIndicator := rt.tab.Indicator != nil
	rt.tab.Indicator = nil

	// Dynamically update the tab name from the running app unless the user set a custom title.
	var updatedDynamicTitle string
	if !rt.tab.CustomTitle {
		if appName := extractAppName(trimmed); appName != "" && appName != rt.tab.Title {
			rt.tab.Title = appName
			updatedDynamicTitle = appName
		}
	}

	proc := rt.proc
	tabEv := makeTabUpdatedEvent(rt.tab)
	blockCopy := cloneBlock(block)
	pluginCtx := makePluginContextLocked(rt)
	rt.mu.Unlock()

	if m.store != nil {
		_ = m.store.UpsertBlock(blockCopy)
		if updatedDynamicTitle != "" {
			_ = m.store.UpdateTabTitle(tabID, updatedDynamicTitle, false)
		}
	}
	if hadIndicator {
		m.emit(EventTabIndicator, TabIndicatorEvent{TabID: tabID, Indicator: nil})
	}
	m.emit(EventBlockCreated, BlockCreatedEvent{TabID: tabID, Block: blockCopy})
	m.emit(EventTabUpdated, tabEv)
	if m.plugins != nil {
		m.plugins.UpdateTab(pluginCtx)
	}

	var payload string
	if strings.Contains(trimmed, "\n") {
		// Bracketed paste executes multi-line scripts as one command in zsh/bash.
		payload = "\x1b[200~" + trimmed + "\x1b[201~\r"
	} else {
		payload = trimmed + "\r"
	}

	if _, err := proc.Write([]byte(payload)); err != nil {
		return blockCopy, fmt.Errorf("write command to pty: %w", err)
	}

	return blockCopy, nil
}

// WriteInput sends raw keystrokes (e.g. interactive prompts, vim, htop, Ctrl+C) directly to the PTY.
func (m *Manager) WriteInput(tabID, data string) error {
	return m.WriteInputBytes(tabID, []byte(data))
}

// WriteInputBytes writes raw input bytes directly to the tab's PTY.
func (m *Manager) WriteInputBytes(tabID string, data []byte) error {
	if len(data) == 0 {
		return nil
	}
	rt, err := m.getTab(tabID)
	if err != nil {
		return err
	}
	rt.mu.Lock()
	proc := rt.proc
	rt.mu.Unlock()
	if proc == nil {
		return fmt.Errorf("shell is not running")
	}
	_, err = proc.Write(data)
	return err
}

// SendInterrupt sends Ctrl+C (ETX, 0x03) to the tab's running foreground process.
func (m *Manager) SendInterrupt(tabID string) error {
	return m.WriteInput(tabID, "\x03")
}

// Resize updates the PTY dimensions for a tab.
func (m *Manager) Resize(tabID string, rows, cols int) error {
	if rows <= 0 || cols <= 0 {
		return nil
	}
	rt, err := m.getTab(tabID)
	if err != nil {
		return err
	}
	sz := pty.Size{Rows: uint16(rows), Cols: uint16(cols)}

	rt.mu.Lock()
	// A same-size resize for a block that has been running for a while means
	// a brand-new xterm re-attached after a window reload: the previous
	// terminal's screen and private-mode state died with the page, and the
	// kernel delivers no SIGWINCH for an unchanged size, so full-screen TUI
	// apps would never repaint and the restored screen stays blank.
	resync := rt.activeBlock != nil && rt.proc != nil &&
		rt.size.Rows == sz.Rows && rt.size.Cols == sz.Cols &&
		time.Now().UnixMilli()-rt.activeBlock.StartedAt > reattachResyncMinAgeMs
	rt.size = sz
	proc := rt.proc
	blockID := ""
	var prologue []byte
	if resync {
		blockID = rt.activeBlock.ID
		prologue = modeRestorePrologue(rt.scanner.Modes())
	}
	rt.mu.Unlock()

	if proc == nil {
		return nil
	}

	if resync {
		// 1) Re-apply the private ANSI modes the running app had set
		//    (alternate buffer, mouse reporting, application cursor keys, ...)
		//    so its repaint below lands in the right buffer with input modes
		//    intact.
		m.deliverRawOutput(tabID, blockID, prologue)
		// 2) Force the SIGWINCH the kernel would suppress for an unchanged
		//    size. The nudge is delivered as two sequential REAL resizes —
		//    shift one column, dwell briefly so the app processes that
		//    genuine size change and repaints, then restore — because
		//    flipping the size back immediately produces two back-to-back
		//    SIGWINCHes with no net change, which wedges some TUI render
		//    loops (observed with opencode/opentui: the renderer freezes
		//    silently). Apps without a SIGWINCH handler (the default
		//    disposition) ignore both changes.
		nudgeCols := sz.Cols - 1
		if nudgeCols < 1 {
			nudgeCols = sz.Cols + 1
		}
		if err := proc.Resize(pty.Size{Rows: sz.Rows, Cols: nudgeCols}); err != nil {
			return proc.Resize(sz)
		}
		time.Sleep(reattachNudgeDwellMs)
		return proc.Resize(sz)
	}
	return proc.Resize(sz)
}

// deliverRawOutput sends synthesized terminal output for a running block to
// the frontend over the binary stream (or the Wails event fallback), without
// touching the block's output buffers or the VT scanner.
func (m *Manager) deliverRawOutput(tabID, blockID string, raw []byte) {
	if len(raw) == 0 {
		return
	}
	if m.stream != nil && m.stream.BroadcastOutput(tabID, blockID, raw) {
		return
	}
	for _, seg := range splitOutputChunks(raw, outputFlushChunkFallback, wailsEventJSONBudget) {
		m.emit(EventPtyOutput, PtyOutputEvent{
			TabID:   tabID,
			BlockID: blockID,
			Data:    sanitizeUTF8(string(seg)),
		})
	}
}

// modeRestorePrologue synthesizes ANSI control sequences that re-apply the
// last-known private modes onto a freshly attached terminal, which otherwise
// starts in default modes. Set and reset modes are each batched into one
// CSI sequence with deterministically ordered parameters.
func modeRestorePrologue(modes map[string]bool) []byte {
	if len(modes) == 0 {
		return nil
	}
	var set, reset []string
	for p, on := range modes {
		if on {
			set = append(set, p)
		} else {
			reset = append(reset, p)
		}
	}
	var out []byte
	appendCSI := func(params []string, final byte) {
		if len(params) == 0 {
			return
		}
		sort.Strings(params)
		out = append(out, 0x1b, '[', '?')
		out = append(out, strings.Join(params, ";")...)
		out = append(out, final)
	}
	appendCSI(set, 'h')
	appendCSI(reset, 'l')
	return out
}

// ToggleBlockCollapsed sets or toggles a single block's collapsed state and persists it.
func (m *Manager) ToggleBlockCollapsed(tabID, blockID string, collapsed bool) error {
	rt, err := m.getTab(tabID)
	if err != nil {
		return err
	}
	rt.mu.Lock()
	for i := range rt.tab.Blocks {
		if rt.tab.Blocks[i].ID == blockID {
			rt.tab.Blocks[i].IsCollapsed = collapsed
			break
		}
	}
	rt.mu.Unlock()

	if m.store != nil {
		return m.store.SetBlockCollapsed(blockID, collapsed)
	}
	return nil
}

// SetAllBlocksCollapsed collapses or expands every finished block in a tab.
func (m *Manager) SetAllBlocksCollapsed(tabID string, collapsed bool) error {
	rt, err := m.getTab(tabID)
	if err != nil {
		return err
	}
	rt.mu.Lock()
	for i := range rt.tab.Blocks {
		if rt.tab.Blocks[i].Status == BlockStatusFinished {
			rt.tab.Blocks[i].IsCollapsed = collapsed
		}
	}
	rt.mu.Unlock()

	if m.store != nil {
		return m.store.SetAllBlocksCollapsed(tabID, collapsed)
	}
	return nil
}

// DeleteBlock removes a completed block from a tab and storage.
func (m *Manager) DeleteBlock(tabID, blockID string) error {
	rt, err := m.getTab(tabID)
	if err != nil {
		return err
	}
	rt.mu.Lock()
	if rt.activeBlock != nil && rt.activeBlock.ID == blockID {
		rt.mu.Unlock()
		return fmt.Errorf("cannot delete a running block")
	}
	activeID := ""
	if rt.activeBlock != nil {
		activeID = rt.activeBlock.ID
	}
	filtered := make([]Block, 0, len(rt.tab.Blocks))
	for _, b := range rt.tab.Blocks {
		if b.ID == blockID {
			continue
		}
		filtered = append(filtered, b)
	}
	rt.tab.Blocks = filtered
	rt.activeBlock = nil
	if activeID != "" {
		for i := range rt.tab.Blocks {
			if rt.tab.Blocks[i].ID == activeID {
				rt.activeBlock = &rt.tab.Blocks[i]
				break
			}
		}
	}
	rt.mu.Unlock()

	if m.store != nil {
		return m.store.DeleteBlock(blockID)
	}
	return nil
}

// ClearTabBlocks removes all finished blocks in a tab.
func (m *Manager) ClearTabBlocks(tabID string) error {
	rt, err := m.getTab(tabID)
	if err != nil {
		return err
	}
	rt.mu.Lock()
	if rt.activeBlock != nil {
		active := *rt.activeBlock
		rt.tab.Blocks = []Block{active}
		rt.activeBlock = &rt.tab.Blocks[0]
	} else {
		rt.tab.Blocks = []Block{}
	}
	rt.mu.Unlock()

	if m.store != nil {
		return m.store.ClearTabBlocks(tabID)
	}
	return nil
}

// CompletePath returns basic filesystem path completions relative to the tab's current directory.
func (m *Manager) CompletePath(tabID, partial string) []PathSuggestion {
	cwd := shell.DefaultDir()
	if rt, err := m.getTab(tabID); err == nil {
		rt.mu.Lock()
		if rt.tab.CWD != "" {
			cwd = rt.tab.CWD
		}
		rt.mu.Unlock()
	}

	home := shell.DefaultDir()
	expanded := partial
	hasTilde := strings.HasPrefix(partial, "~")
	if hasTilde {
		if partial == "~" {
			expanded = home
		} else if strings.HasPrefix(partial, "~/") {
			expanded = filepath.Join(home, partial[2:])
		}
	}

	var searchDir, prefix, displayDir string
	if expanded == "" {
		searchDir = cwd
		prefix = ""
		displayDir = ""
	} else if strings.HasSuffix(expanded, "/") {
		if filepath.IsAbs(expanded) {
			searchDir = expanded
		} else {
			searchDir = filepath.Join(cwd, expanded)
		}
		prefix = ""
		displayDir = partial
	} else {
		dirPart := filepath.Dir(expanded)
		prefix = filepath.Base(expanded)
		if filepath.IsAbs(expanded) {
			searchDir = dirPart
		} else if dirPart == "." {
			searchDir = cwd
		} else {
			searchDir = filepath.Join(cwd, dirPart)
		}
		if idx := strings.LastIndex(partial, "/"); idx >= 0 {
			displayDir = partial[:idx+1]
		} else {
			displayDir = ""
		}
	}

	entries, err := os.ReadDir(searchDir)
	if err != nil {
		return []PathSuggestion{}
	}

	showHidden := strings.HasPrefix(prefix, ".")
	lowerPrefix := strings.ToLower(prefix)
	suggestions := make([]PathSuggestion, 0, 20)
	for _, entry := range entries {
		name := entry.Name()
		if !showHidden && strings.HasPrefix(name, ".") {
			continue
		}
		if lowerPrefix != "" && !strings.HasPrefix(strings.ToLower(name), lowerPrefix) {
			continue
		}
		isDir := entry.IsDir()
		val := displayDir + name
		if isDir {
			val += "/"
		}
		suggestions = append(suggestions, PathSuggestion{
			Label: name,
			Value: val,
			IsDir: isDir,
		})
	}

	sort.Slice(suggestions, func(i, j int) bool {
		if suggestions[i].IsDir != suggestions[j].IsDir {
			return suggestions[i].IsDir
		}
		return strings.ToLower(suggestions[i].Label) < strings.ToLower(suggestions[j].Label)
	})

	if len(suggestions) > 20 {
		suggestions = suggestions[:20]
	}
	return suggestions
}

// Close shuts down all running PTYs and removes temporary shell integration scripts.
func (m *Manager) Close() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	runtimes := make([]*tabRuntime, 0, len(m.tabs))
	for _, rt := range m.tabs {
		runtimes = append(runtimes, rt)
	}
	m.mu.Unlock()

	for _, rt := range runtimes {
		rt.mu.Lock()
		rt.closed = true
		if rt.flushTimer != nil {
			rt.flushTimer.Stop()
			rt.flushTimer = nil
		}
		proc := rt.proc
		rt.proc = nil
		rt.mu.Unlock()
		if proc != nil {
			_ = proc.Close()
		}
	}

	if m.stream != nil {
		m.stream.Close()
	}

	if m.plugins != nil {
		m.plugins.Close()
	}

	if m.shellInt != nil {
		_ = m.shellInt.Close()
	}
}

func (m *Manager) getTab(tabID string) (*tabRuntime, error) {
	m.mu.RLock()
	rt, ok := m.tabs[tabID]
	m.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("tab not found: %s", tabID)
	}
	return rt, nil
}

func (m *Manager) startShell(rt *tabRuntime) error {
	rt.mu.Lock()
	shellPath := rt.tab.Shell
	dir := rt.tab.CWD
	size := rt.size
	rt.generation++
	gen := rt.generation
	rt.mu.Unlock()

	opts := m.shellInt.BuildStartOptions(shellPath, dir, size)
	proc, err := pty.Start(opts)
	if err != nil {
		return err
	}

	rt.mu.Lock()
	if rt.closed || rt.generation != gen {
		rt.mu.Unlock()
		_ = proc.Close()
		return nil
	}
	rt.proc = proc
	rt.mu.Unlock()

	go m.readLoop(rt, proc, gen)
	return nil
}

func (m *Manager) readLoop(rt *tabRuntime, proc pty.PTY, gen uint64) {
	buf := make([]byte, ptyReadBufferBytes)
	for {
		n, err := proc.Read(buf)
		if n > 0 {
			m.handleChunk(rt, gen, buf[:n])
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				// On macOS, reading a closed PTY master often returns EIO.
			}
			break
		}
	}

	m.flushBatchFinal(rt)

	exitErr := proc.Wait()
	exitCode := 0
	var ee *exec.ExitError
	if errors.As(exitErr, &ee) {
		exitCode = ee.ExitCode()
	}

	rt.mu.Lock()
	if rt.closed || rt.generation != gen {
		rt.mu.Unlock()
		return
	}
	rt.proc = nil
	rt.tab.Status = TabStatusExited
	rt.tab.AltScreen = false
	rt.tab.Program = ""
	rt.terminalTitle = ""
	hadIndicator := rt.tab.Indicator != nil
	rt.tab.Indicator = nil

	var finishedBlock *Block
	if rt.activeBlock != nil {
		now := time.Now().UnixMilli()
		code := exitCode
		rt.activeBlock.Status = BlockStatusFinished
		rt.activeBlock.ExitCode = &code
		rt.activeBlock.FinishedAt = &now
		rt.activeBlock.DurationMs = now - rt.activeBlock.StartedAt
		rt.activeBlock.Output = sanitizeOutput(rt.outputBuf.String())
		cp := cloneBlock(*rt.activeBlock)
		finishedBlock = &cp
		rt.activeBlock = nil
		rt.tab.LastExitCode = &code
	}
	tabEv := makeTabUpdatedEvent(rt.tab)
	tabID := rt.tab.ID
	rt.mu.Unlock()

	if m.plugins != nil {
		m.plugins.ClearTab(tabID)
	}
	if finishedBlock != nil {
		if m.store != nil {
			_ = m.store.UpsertBlock(*finishedBlock)
		}
		m.emit(EventBlockUpdated, BlockUpdatedEvent{TabID: tabID, Block: *finishedBlock})
	}
	if hadIndicator {
		m.emit(EventTabIndicator, TabIndicatorEvent{TabID: tabID, Indicator: nil})
	}
	m.emit(EventTabUpdated, tabEv)
}

// handleChunk feeds one PTY read to the VT scanner and dispatches the decoded
// events. gen identifies the shell session the bytes came from; chunks from a
// shell that RestartTab replaced are dropped wholesale so their OSC markers
// never touch the fresh runtime state (e.g. a stale 133;A must not close the
// new session's readyCh).
func (m *Manager) handleChunk(rt *tabRuntime, gen uint64, chunk []byte) {
	rt.mu.Lock()
	if rt.generation != gen {
		rt.mu.Unlock()
		return
	}
	events := rt.scanner.Feed(chunk)
	rt.mu.Unlock()

	for _, ev := range events {
		switch ev.Kind {
		case vt.EventOutput:
			m.handleOutput(rt, gen, ev.Data)
		case vt.EventPromptStart:
			m.handlePromptStart(rt, gen)
		case vt.EventCommandExecuted:
			m.handleCommandExecuted(rt, gen)
		case vt.EventCommandFinished:
			m.handleCommandFinished(rt, gen, ev.ExitCode)
		case vt.EventCWD:
			m.handleCWD(rt, gen, ev.CWD)
		case vt.EventAltScreen:
			m.handleAltScreen(rt, gen, ev.AltScreen)
		case vt.EventTitle:
			m.handleTitle(rt, gen, ev.Title)
		}
	}
}

func (m *Manager) handleOutput(rt *tabRuntime, gen uint64, data []byte) {
	if len(data) == 0 {
		return
	}

	var immediateFlush bool
	rt.mu.Lock()
	if rt.generation != gen {
		rt.mu.Unlock()
		return
	}
	if rt.activeBlock == nil {
		// Idle shell output (prompt redraws, startup noise) is ignored.
		rt.mu.Unlock()
		return
	}

	if rt.activeBlock.Status == BlockStatusPending {
		// Buffer pre-exec output (in case of syntax error before preexec fires).
		if rt.pendingBuf.Len() < maxPendingCapture {
			rem := maxPendingCapture - rt.pendingBuf.Len()
			if len(data) > rem {
				rt.pendingBuf.Write(data[:rem])
			} else {
				rt.pendingBuf.Write(data)
			}
		}
		rt.mu.Unlock()
		return
	}

	// Active running block: record into stored output buffer (skip alt-screen cursor noise).
	if !rt.tab.AltScreen {
		if rt.outputBuf.Len() < maxBlockOutputBytes {
			rem := maxBlockOutputBytes - rt.outputBuf.Len()
			if len(data) > rem {
				rt.outputBuf.Write(data[:rem])
				rt.activeBlock.Truncated = true
			} else {
				rt.outputBuf.Write(data)
			}
		} else {
			rt.activeBlock.Truncated = true
		}
	}

	rt.batchBuf.Write(data)
	rt.batchBlockID = rt.activeBlock.ID
	chunkLimit := outputFlushChunkFallback
	if m.stream != nil && m.stream.HasClients() {
		chunkLimit = outputFlushChunkWS
	}
	if rt.batchBuf.Len() >= chunkLimit {
		if rt.flushTimer != nil {
			rt.flushTimer.Stop()
			rt.flushTimer = nil
		}
		immediateFlush = true
	} else if rt.flushTimer == nil && !rt.closed {
		rt.flushTimer = time.AfterFunc(outputFlushInterval, func() {
			m.flushBatch(rt)
		})
	}
	rt.mu.Unlock()

	if immediateFlush {
		m.flushBatch(rt)
	}
}

func (m *Manager) flushBatch(rt *tabRuntime) {
	m.flushBatchMode(rt, false)
}

func (m *Manager) flushBatchFinal(rt *tabRuntime) {
	m.flushBatchMode(rt, true)
}

func (m *Manager) flushBatchMode(rt *tabRuntime, final bool) {
	rt.flushMu.Lock()
	defer rt.flushMu.Unlock()

	rt.mu.Lock()
	if rt.flushTimer != nil {
		rt.flushTimer.Stop()
		rt.flushTimer = nil
	}
	if rt.batchBuf.Len() == 0 && (!final || len(rt.fallbackUTF8Carry) == 0) {
		rt.mu.Unlock()
		return
	}
	raw := append([]byte(nil), rt.batchBuf.Bytes()...)
	blockID := rt.batchBlockID
	tabID := rt.tab.ID
	rt.batchBuf.Reset()
	rt.mu.Unlock()

	if len(rt.fallbackUTF8Carry) > 0 {
		combined := make([]byte, len(rt.fallbackUTF8Carry)+len(raw))
		copy(combined, rt.fallbackUTF8Carry)
		copy(combined[len(rt.fallbackUTF8Carry):], raw)
		raw = combined
		rt.fallbackUTF8Carry = nil
	}

	if len(raw) == 0 {
		return
	}

	if m.stream != nil && m.stream.BroadcastOutput(tabID, blockID, raw) {
		return
	}

	// Fallback to Wails Events when no WebSocket client is connected.
	// Hold back any incomplete trailing UTF-8 sequence (unless final flush) and
	// chunk so each event's marshalled JSON stays below Wails v3's inline
	// limit even when escape-heavy TUI output inflates the encoding.
	if !final {
		var carry []byte
		raw, carry = splitTrailingIncompleteUTF8(raw)
		if len(carry) > 0 {
			rt.fallbackUTF8Carry = append([]byte(nil), carry...)
		}
	}

	for _, seg := range splitOutputChunks(raw, outputFlushChunkFallback, wailsEventJSONBudget) {
		m.emit(EventPtyOutput, PtyOutputEvent{
			TabID:   tabID,
			BlockID: blockID,
			Data:    sanitizeUTF8(string(seg)),
		})
	}
}

func splitTrailingIncompleteUTF8(b []byte) (complete, carry []byte) {
	if len(b) == 0 {
		return b, nil
	}
	start := len(b) - 1
	limit := len(b) - utf8.UTFMax
	if limit < 0 {
		limit = 0
	}
	for start > limit && !utf8.RuneStart(b[start]) {
		start--
	}
	tail := b[start:]
	if utf8.RuneStart(tail[0]) && !utf8.FullRune(tail) {
		return b[:start], tail
	}
	return b, nil
}

// jsonByteExpansion returns the worst-case number of JSON string bytes that
// encoding a single raw byte produces (Go's encoding/json escapes control
// characters as \u00XX and HTML-escapes <, >, & by default; DEL is not
// escaped). Used to size fallback event chunks under the Wails inline limit.
func jsonByteExpansion(b byte) int {
	switch {
	case b < 0x20:
		return 6 // \u00XX (or 2-byte \n/\r/\t; 6 is the safe bound)
	case b == '"' || b == '\\':
		return 2 // \" or \\
	case b == '<' || b == '>' || b == '&':
		return 6 // \u003c-style HTML escaping
	default:
		return 1
	}
}

// splitOutputChunks splits data into segments that are at most maxRaw bytes
// and whose worst-case JSON string encoding fits within jsonBudget bytes.
// Split points never fall inside a multi-byte UTF-8 sequence; an invalid byte
// is budgeted as its post-sanitization replacement (U+FFFD, 3 bytes).
func splitOutputChunks(data []byte, maxRaw, jsonBudget int) [][]byte {
	if len(data) == 0 {
		return nil
	}
	var chunks [][]byte
	start, cost := 0, 0
	i := 0
	for i < len(data) {
		r, size := utf8.DecodeRune(data[i:])
		runeCost := 3
		if !(r == utf8.RuneError && size == 1) {
			runeCost = 0
			for j := 0; j < size; j++ {
				runeCost += jsonByteExpansion(data[i+j])
			}
		}

		// Cut before this rune when the raw cap or the JSON budget would be
		// exceeded; i is always a rune boundary, so segments never split a
		// UTF-8 sequence. A single rune larger than both caps (impossible
		// with the constants above) becomes its own segment.
		if i > start && (i+size-start > maxRaw || cost+runeCost > jsonBudget) {
			chunks = append(chunks, data[start:i])
			start = i
			cost = 0
		}
		cost += runeCost
		i += size
	}
	if start < len(data) {
		chunks = append(chunks, data[start:])
	}
	return chunks
}

func (m *Manager) handlePromptStart(rt *tabRuntime, gen uint64) {
	rt.mu.Lock()
	if rt.generation != gen {
		rt.mu.Unlock()
		return
	}
	firstReady := !rt.shellReady
	if firstReady {
		rt.shellReady = true
		close(rt.readyCh)
	}
	changed := false
	if rt.activeBlock == nil && rt.tab.Status != TabStatusIdle {
		rt.tab.Status = TabStatusIdle
		changed = true
	}
	tabEv := makeTabUpdatedEvent(rt.tab)
	rt.mu.Unlock()

	if firstReady || changed {
		m.emit(EventTabUpdated, tabEv)
	}
}

func (m *Manager) handleCommandExecuted(rt *tabRuntime, gen uint64) {
	rt.mu.Lock()
	if rt.generation != gen {
		rt.mu.Unlock()
		return
	}
	if rt.activeBlock == nil {
		rt.mu.Unlock()
		return
	}
	rt.activeBlock.Status = BlockStatusRunning
	rt.pendingBuf.Reset()
	rt.tab.Status = TabStatusRunning
	blockCopy := cloneBlock(*rt.activeBlock)
	tabID := rt.tab.ID
	pluginCtx := makePluginContextLocked(rt)
	rt.mu.Unlock()

	m.emit(EventBlockUpdated, BlockUpdatedEvent{TabID: tabID, Block: blockCopy})
	if m.plugins != nil {
		m.plugins.UpdateTab(pluginCtx)
	}
}

func (m *Manager) handleCommandFinished(rt *tabRuntime, gen uint64, exitCode int) {
	rt.mu.Lock()
	if rt.generation != gen {
		rt.mu.Unlock()
		return
	}
	rt.mu.Unlock()

	// Flush any remaining live output before marking block finished.
	m.flushBatchFinal(rt)

	rt.mu.Lock()
	if rt.generation != gen || rt.activeBlock == nil {
		rt.mu.Unlock()
		return
	}

	now := time.Now().UnixMilli()
	code := exitCode
	var finalOutput string
	if rt.activeBlock.Status == BlockStatusPending {
		// preexec never ran (e.g., syntax error). Strip echoed first line if present.
		finalOutput = stripEchoedCommandLine(rt.pendingBuf.String())
	} else {
		finalOutput = rt.outputBuf.String()
	}

	rt.activeBlock.Status = BlockStatusFinished
	rt.activeBlock.ExitCode = &code
	rt.activeBlock.FinishedAt = &now
	rt.activeBlock.DurationMs = now - rt.activeBlock.StartedAt
	if rt.activeBlock.DurationMs < 0 {
		rt.activeBlock.DurationMs = 0
	}
	rt.activeBlock.Output = sanitizeOutput(finalOutput)

	blockCopy := cloneBlock(*rt.activeBlock)
	rt.activeBlock = nil
	rt.terminalTitle = ""
	rt.pendingBuf.Reset()
	rt.outputBuf.Reset()

	rt.tab.Status = TabStatusIdle
	rt.tab.AltScreen = false
	rt.tab.Program = ""
	rt.tab.LastExitCode = &code
	hadIndicator := rt.tab.Indicator != nil
	rt.tab.Indicator = nil
	tabEv := makeTabUpdatedEvent(rt.tab)
	tabID := rt.tab.ID
	rt.mu.Unlock()

	if m.plugins != nil {
		m.plugins.ClearTab(tabID)
	}
	if m.store != nil {
		_ = m.store.UpsertBlock(blockCopy)
	}
	if hadIndicator {
		m.emit(EventTabIndicator, TabIndicatorEvent{TabID: tabID, Indicator: nil})
	}
	m.emit(EventBlockUpdated, BlockUpdatedEvent{TabID: tabID, Block: blockCopy})
	m.emit(EventTabUpdated, tabEv)
}

func (m *Manager) handleCWD(rt *tabRuntime, gen uint64, cwd string) {
	if cwd == "" {
		return
	}
	rt.mu.Lock()
	if rt.generation != gen {
		rt.mu.Unlock()
		return
	}
	if rt.tab.CWD == cwd {
		rt.mu.Unlock()
		return
	}
	rt.tab.CWD = cwd
	tabID := rt.tab.ID
	tabEv := makeTabUpdatedEvent(rt.tab)
	hasActive := rt.activeBlock != nil
	var pluginCtx tabplugin.TabContext
	if hasActive {
		pluginCtx = makePluginContextLocked(rt)
	}
	rt.mu.Unlock()

	if m.store != nil {
		_ = m.store.UpdateTabCWD(tabID, cwd)
	}
	m.emit(EventTabUpdated, tabEv)
	if hasActive && m.plugins != nil {
		m.plugins.UpdateTab(pluginCtx)
	}
}

func (m *Manager) handleAltScreen(rt *tabRuntime, gen uint64, active bool) {
	rt.mu.Lock()
	if rt.generation != gen {
		rt.mu.Unlock()
		return
	}
	rt.mu.Unlock()

	m.flushBatch(rt)

	rt.mu.Lock()
	if rt.generation != gen || rt.tab.AltScreen == active {
		rt.mu.Unlock()
		return
	}
	rt.tab.AltScreen = active
	if active && rt.activeBlock != nil {
		rt.activeBlock.WasAltScr = true
	}
	tabEv := makeTabUpdatedEvent(rt.tab)
	hasActive := rt.activeBlock != nil
	var pluginCtx tabplugin.TabContext
	if hasActive {
		pluginCtx = makePluginContextLocked(rt)
	}
	rt.mu.Unlock()

	m.emit(EventTabUpdated, tabEv)
	if hasActive && m.plugins != nil {
		m.plugins.UpdateTab(pluginCtx)
	}
}

func (m *Manager) handleTitle(rt *tabRuntime, gen uint64, title string) {
	rt.mu.Lock()
	if rt.generation != gen {
		rt.mu.Unlock()
		return
	}
	if rt.terminalTitle == title {
		rt.mu.Unlock()
		return
	}
	rt.terminalTitle = title
	hasActive := rt.activeBlock != nil
	var pluginCtx tabplugin.TabContext
	if hasActive {
		pluginCtx = makePluginContextLocked(rt)
	}
	rt.mu.Unlock()

	if hasActive && m.plugins != nil {
		m.plugins.UpdateTab(pluginCtx)
	}
}

func makePluginContextLocked(rt *tabRuntime) tabplugin.TabContext {
	ctx := tabplugin.TabContext{
		TabID:         rt.tab.ID,
		Program:       rt.tab.Program,
		CWD:           rt.tab.CWD,
		TerminalTitle: rt.terminalTitle,
		AltScreen:     rt.tab.AltScreen,
		CustomTitle:   rt.tab.CustomTitle,
	}
	if rt.activeBlock != nil {
		ctx.Command = rt.activeBlock.Command
		ctx.StartedAt = rt.activeBlock.StartedAt
	}
	if rt.proc != nil {
		ctx.ShellPID = rt.proc.PID()
		ctx.ForegroundPGID = rt.proc.ForegroundPGID()
	}
	return ctx
}

func makeTabUpdatedEvent(t Tab) TabUpdatedEvent {
	var codeCopy *int
	if t.LastExitCode != nil {
		v := *t.LastExitCode
		codeCopy = &v
	}
	return TabUpdatedEvent{
		TabID:        t.ID,
		Title:        t.Title,
		CustomTitle:  t.CustomTitle,
		CWD:          t.CWD,
		Status:       t.Status,
		AltScreen:    t.AltScreen,
		LastExitCode: codeCopy,
		Program:      t.Program,
	}
}

func cloneTab(t Tab) Tab {
	cp := t
	if t.LastExitCode != nil {
		v := *t.LastExitCode
		cp.LastExitCode = &v
	}
	cp.Indicator = t.Indicator.Clone()
	cp.Blocks = make([]Block, len(t.Blocks))
	for i := range t.Blocks {
		cp.Blocks[i] = cloneBlock(t.Blocks[i])
	}
	return cp
}

func cloneBlock(b Block) Block {
	cp := b
	if b.ExitCode != nil {
		v := *b.ExitCode
		cp.ExitCode = &v
	}
	if b.FinishedAt != nil {
		v := *b.FinishedAt
		cp.FinishedAt = &v
	}
	return cp
}

func defaultTabTitle(cwd string, index int) string {
	home := shell.DefaultDir()
	if cwd == home {
		return "~"
	}
	base := filepath.Base(cwd)
	if base != "" && base != "/" && base != "." {
		return base
	}
	return fmt.Sprintf("Tab %d", index)
}

var (
	commandWrappers = map[string]struct{}{
		"sudo":       {},
		"env":        {},
		"time":       {},
		"command":    {},
		"builtin":    {},
		"nohup":      {},
		"nice":       {},
		"exec":       {},
		"caffeinate": {},
	}
	subcommandTools = map[string]struct{}{
		"git":       {},
		"docker":    {},
		"kubectl":   {},
		"npm":       {},
		"pnpm":      {},
		"yarn":      {},
		"bun":       {},
		"cargo":     {},
		"go":        {},
		"brew":      {},
		"make":      {},
		"ssh":       {},
		"aws":       {},
		"gcloud":    {},
		"terraform": {},
		"helm":      {},
		"gh":        {},
	}
)

// extractExecutableName derives the normalized base executable name (without subcommands)
// from a shell command, used for matching tab indicator plugins.
func extractExecutableName(command string) string {
	fields, idx := firstCommandFields(command)
	if idx < 0 || idx >= len(fields) {
		return ""
	}
	return cleanCommandToken(fields[idx])
}

// extractAppName derives a concise display name for a tab from a shell command.
func extractAppName(command string) string {
	fields, idx := firstCommandFields(command)
	if idx < 0 || idx >= len(fields) {
		return ""
	}

	app := cleanCommandToken(fields[idx])
	if app == "" {
		return ""
	}

	if _, wantsSub := subcommandTools[app]; wantsSub && idx+1 < len(fields) {
		next := fields[idx+1]
		if !isShellOperator(next) && !strings.HasPrefix(next, "-") {
			sub := strings.Trim(next, `"'`)
			sub = strings.TrimRight(sub, ";|&")
			if sub != "" {
				return app + " " + sub
			}
		}
	}

	return app
}

func firstCommandFields(command string) ([]string, int) {
	var firstLine string
	for _, line := range strings.Split(command, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		firstLine = trimmed
		break
	}
	if firstLine == "" {
		return nil, -1
	}

	fields := strings.Fields(firstLine)
	idx := 0
	for idx < len(fields) {
		tok := fields[idx]
		if isShellOperator(tok) {
			break
		}
		if isEnvAssignment(tok) {
			idx++
			continue
		}
		clean := cleanCommandToken(tok)
		if _, isWrap := commandWrappers[clean]; isWrap {
			idx++
			// Skip flags passed to wrappers (e.g. sudo -E vim, env -i go test).
			for idx < len(fields) && strings.HasPrefix(fields[idx], "-") {
				idx++
			}
			continue
		}
		break
	}

	if idx >= len(fields) || isShellOperator(fields[idx]) {
		return nil, -1
	}
	return fields, idx
}

func cleanCommandToken(tok string) string {
	tok = strings.Trim(tok, `"'()`)
	tok = strings.TrimRight(tok, ";|&")
	if tok == "" {
		return ""
	}
	base := filepath.Base(tok)
	if base == "." || base == "/" {
		return ""
	}
	return base
}

func isEnvAssignment(tok string) bool {
	eq := strings.IndexByte(tok, '=')
	if eq <= 0 {
		return false
	}
	for i := 0; i < eq; i++ {
		c := tok[i]
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if i == 0 && !isLetter {
			return false
		}
		if !isLetter && !isDigit {
			return false
		}
	}
	return true
}

func isShellOperator(tok string) bool {
	switch tok {
	case "|", "||", "&", "&&", ";", ";;":
		return true
	}
	return false
}

func stripEchoedCommandLine(s string) string {
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		return strings.TrimLeft(s[idx+1:], "\r\n")
	}
	return ""
}

func sanitizeUTF8(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	return strings.ToValidUTF8(s, "\uFFFD")
}

func sanitizeOutput(s string) string {
	s = sanitizeUTF8(s)
	// Trim trailing single CR/LF noise while preserving intentional internal newlines.
	s = strings.TrimRight(s, "\r\n")
	return s
}
