package session_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"kitsune.com.br/terminal/internal/session"
	"kitsune.com.br/terminal/internal/storage"
	"kitsune.com.br/terminal/internal/tabplugin"
)

type testEmitter struct {
	mu     sync.Mutex
	events []emittedEvent
	notify chan struct{}
}

type emittedEvent struct {
	name string
	data any
}

func newTestEmitter() *testEmitter {
	return &testEmitter{notify: make(chan struct{}, 64)}
}

func (e *testEmitter) Emit(name string, data any) {
	e.mu.Lock()
	e.events = append(e.events, emittedEvent{name: name, data: data})
	e.mu.Unlock()
	select {
	case e.notify <- struct{}{}:
	default:
	}
}

func (e *testEmitter) waitForFinishedBlock(t *testing.T, blockID string, timeout time.Duration) session.Block {
	t.Helper()
	deadline := time.After(timeout)
	for {
		e.mu.Lock()
		for _, ev := range e.events {
			if ev.name == session.EventBlockUpdated {
				bu := ev.data.(session.BlockUpdatedEvent)
				if bu.Block.ID == blockID && bu.Block.Status == session.BlockStatusFinished {
					e.mu.Unlock()
					return bu.Block
				}
			}
		}
		e.mu.Unlock()

		select {
		case <-e.notify:
		case <-deadline:
			t.Fatalf("timed out waiting for block %s to finish", blockID)
		}
	}
}

func TestManagerEndToEndShellBlocksAndPersistence(t *testing.T) {
	tmpDir := t.TempDir()
	subDir := filepath.Join(tmpDir, "sub")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(tmpDir, "state.db")

	store, err := storage.Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	emitter := newTestEmitter()
	mgr, err := session.NewManager(store, emitter)
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}

	ws := mgr.GetWorkspace()
	if len(ws.Tabs) != 1 {
		t.Fatalf("expected 1 initial tab, got %d", len(ws.Tabs))
	}
	tabID := ws.ActiveTabID

	// 1. Run simple echo command
	b1, err := mgr.RunCommand(tabID, "echo kitsune_hello")
	if err != nil {
		t.Fatalf("run command 1: %v", err)
	}
	fin1 := emitter.waitForFinishedBlock(t, b1.ID, 6*time.Second)
	if fin1.ExitCode == nil || *fin1.ExitCode != 0 {
		t.Fatalf("expected exit 0, got %+v", fin1.ExitCode)
	}
	if !strings.Contains(fin1.Output, "kitsune_hello") {
		t.Fatalf("expected output to contain kitsune_hello, got %q", fin1.Output)
	}
	if strings.Contains(fin1.Output, "echo kitsune_hello") {
		t.Fatalf("did not expect echoed command in block output, got %q", fin1.Output)
	}

	// 2. Run cd and verify persistent shell state + OSC 7 cwd tracking
	b2, err := mgr.RunCommand(tabID, "cd "+subDir+" && pwd")
	if err != nil {
		t.Fatalf("run command 2: %v", err)
	}
	fin2 := emitter.waitForFinishedBlock(t, b2.ID, 6*time.Second)
	if fin2.ExitCode == nil || *fin2.ExitCode != 0 {
		t.Fatalf("expected exit 0 for cd, got %+v", fin2.ExitCode)
	}
	if !strings.Contains(fin2.Output, "sub") {
		t.Fatalf("expected pwd output to contain sub, got %q", fin2.Output)
	}

	// 3. Run failing command and verify non-zero exit code
	b3, err := mgr.RunCommand(tabID, "(exit 7)")
	if err != nil {
		t.Fatalf("run command 3: %v", err)
	}
	fin3 := emitter.waitForFinishedBlock(t, b3.ID, 6*time.Second)
	if fin3.ExitCode == nil || *fin3.ExitCode != 7 {
		t.Fatalf("expected exit 7, got %+v", fin3.ExitCode)
	}

	// 4. Collapse block 1 and verify persistence across restart
	if err := mgr.ToggleBlockCollapsed(tabID, b1.ID, true); err != nil {
		t.Fatalf("toggle collapsed: %v", err)
	}

	mgr.Close()
	_ = store.Close()

	// Re-open store & manager
	store2, err := storage.Open(dbPath)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	defer func() { _ = store2.Close() }()

	mgr2, err := session.NewManager(store2, newTestEmitter())
	if err != nil {
		t.Fatalf("recreate manager: %v", err)
	}
	defer mgr2.Close()

	ws2 := mgr2.GetWorkspace()
	if len(ws2.Tabs) != 1 {
		t.Fatalf("expected 1 persisted tab, got %d", len(ws2.Tabs))
	}
	if len(ws2.Tabs[0].Blocks) != 3 {
		t.Fatalf("expected 3 persisted blocks, got %d", len(ws2.Tabs[0].Blocks))
	}
	if !ws2.Tabs[0].Blocks[0].IsCollapsed {
		t.Fatalf("expected block 1 to remain collapsed after reload")
	}
}

func TestManagerInterruptAltScreenAndPathCompletion(t *testing.T) {
	tmpDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tmpDir, "alpha_dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "alpha_file.txt"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}

	emitter := newTestEmitter()
	mgr, err := session.NewManager(nil, emitter)
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	defer mgr.Close()

	tab, err := mgr.CreateTab("Test", tmpDir)
	if err != nil {
		t.Fatalf("create tab: %v", err)
	}

	// Path completion: directories should be sorted first
	sugs := mgr.CompletePath(tab.ID, "alpha")
	if len(sugs) != 2 || !sugs[0].IsDir || sugs[0].Label != "alpha_dir" {
		t.Fatalf("unexpected path suggestions: %+v", sugs)
	}

	// Alternate screen sequence detection
	bAlt, err := mgr.RunCommand(tab.ID, `printf '\033[?1049hinside\033[?1049l'`)
	if err != nil {
		t.Fatalf("run alt screen cmd: %v", err)
	}
	finAlt := emitter.waitForFinishedBlock(t, bAlt.ID, 6*time.Second)
	if !finAlt.WasAltScr {
		t.Fatalf("expected WasAltScr=true, got false")
	}

	// Interrupt running command with Ctrl+C
	bSleep, err := mgr.RunCommand(tab.ID, "sleep 15")
	if err != nil {
		t.Fatalf("run sleep: %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	if err := mgr.SendInterrupt(tab.ID); err != nil {
		t.Fatalf("send interrupt: %v", err)
	}
	finSleep := emitter.waitForFinishedBlock(t, bSleep.ID, 6*time.Second)
	if finSleep.ExitCode == nil || *finSleep.ExitCode == 0 {
		t.Fatalf("expected non-zero exit code after Ctrl+C, got %+v", finSleep.ExitCode)
	}
}

func TestManagerDynamicAndCustomTabTitles(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "state.db")
	store, err := storage.Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	emitter := newTestEmitter()
	mgr, err := session.NewManager(store, emitter)
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}

	tabID := mgr.GetWorkspace().ActiveTabID

	// 1. Dynamic title updates to the running/last-run app (skipping env vars & wrappers)
	b1, err := mgr.RunCommand(tabID, "FOO=bar env echo hello")
	if err != nil {
		t.Fatalf("run command 1: %v", err)
	}
	emitter.waitForFinishedBlock(t, b1.ID, 6*time.Second)

	ws := mgr.GetWorkspace()
	if ws.Tabs[0].Title != "echo" || ws.Tabs[0].CustomTitle {
		t.Fatalf("expected dynamic title 'echo' (custom=false), got %q (custom=%v)", ws.Tabs[0].Title, ws.Tabs[0].CustomTitle)
	}

	// 2. Subcommand tools include their subcommand
	b2, err := mgr.RunCommand(tabID, "go version")
	if err != nil {
		t.Fatalf("run command 2: %v", err)
	}
	emitter.waitForFinishedBlock(t, b2.ID, 6*time.Second)

	ws = mgr.GetWorkspace()
	if ws.Tabs[0].Title != "go version" {
		t.Fatalf("expected dynamic title 'go version', got %q", ws.Tabs[0].Title)
	}

	// 3. Setting a custom title locks the tab name against subsequent commands
	if err := mgr.RenameTab(tabID, "Backend API"); err != nil {
		t.Fatalf("rename tab: %v", err)
	}
	b3, err := mgr.RunCommand(tabID, "pwd")
	if err != nil {
		t.Fatalf("run command 3: %v", err)
	}
	emitter.waitForFinishedBlock(t, b3.ID, 6*time.Second)

	ws = mgr.GetWorkspace()
	if ws.Tabs[0].Title != "Backend API" || !ws.Tabs[0].CustomTitle {
		t.Fatalf("expected custom title 'Backend API' preserved, got %q (custom=%v)", ws.Tabs[0].Title, ws.Tabs[0].CustomTitle)
	}

	mgr.Close()
	_ = store.Close()

	// 4. Custom title flag persists across restart
	store2, err := storage.Open(dbPath)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	defer func() { _ = store2.Close() }()

	mgr2, err := session.NewManager(store2, newTestEmitter())
	if err != nil {
		t.Fatalf("recreate manager: %v", err)
	}
	defer mgr2.Close()

	ws2 := mgr2.GetWorkspace()
	if ws2.Tabs[0].Title != "Backend API" || !ws2.Tabs[0].CustomTitle {
		t.Fatalf("expected persisted custom title 'Backend API', got %q (custom=%v)", ws2.Tabs[0].Title, ws2.Tabs[0].CustomTitle)
	}

	// 5. Clearing the custom title restores dynamic naming (from last run command)
	if err := mgr2.RenameTab(tabID, ""); err != nil {
		t.Fatalf("clear custom title: %v", err)
	}
	ws3 := mgr2.GetWorkspace()
	if ws3.Tabs[0].Title != "pwd" || ws3.Tabs[0].CustomTitle {
		t.Fatalf("expected restored dynamic title 'pwd' (custom=false), got %q (custom=%v)", ws3.Tabs[0].Title, ws3.Tabs[0].CustomTitle)
	}
}

type testSleepPlugin struct{}

func (testSleepPlugin) ID() string { return "test-sleep" }
func (testSleepPlugin) Info() tabplugin.PluginInfo {
	return tabplugin.PluginInfo{
		ID:       "test-sleep",
		Name:     "Test Sleep",
		Source:   "builtin",
		Enabled:  true,
		Programs: []string{"sh"},
	}
}
func (testSleepPlugin) Match(tab tabplugin.TabContext) bool {
	return tab.Program == "sh" && strings.Contains(tab.Command, "kitsune_plugin_test")
}
func (testSleepPlugin) PollInterval() time.Duration { return 250 * time.Millisecond }
func (testSleepPlugin) Poll(_ context.Context, tab tabplugin.TabContext) (*tabplugin.TabIndicator, error) {
	label := "Running"
	if tab.TerminalTitle != "" {
		label = tab.TerminalTitle
	}
	return &tabplugin.TabIndicator{
		PluginID: "test-sleep",
		State:    tabplugin.IndicatorStateWorking,
		Summary:  label,
		Badges: []tabplugin.IndicatorBadge{
			{ID: "status", Icon: "activity", Label: label, Tone: tabplugin.BadgeToneAccent},
		},
	}, nil
}

func TestManagerTabIndicatorLifecycle(t *testing.T) {
	emitter := newTestEmitter()
	mgr, err := session.NewManager(nil, emitter)
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	defer mgr.Close()

	mgr.RegisterPlugin(testSleepPlugin{})

	tabID := mgr.GetWorkspace().ActiveTabID

	// Run a short command that emits an OSC 2 title, sleeps briefly, and exits.
	b, err := mgr.RunCommand(tabID, `sh -c 'printf "\033]2;kitsune_plugin_test\007"; sleep 0.6'`)
	if err != nil {
		t.Fatalf("run command: %v", err)
	}

	// Wait for plugin indicator event carrying the OSC 2 terminal title.
	deadline := time.After(5 * time.Second)
	sawTitleIndicator := false
	for !sawTitleIndicator {
		emitter.mu.Lock()
		for _, ev := range emitter.events {
			if ev.name == session.EventTabIndicator {
				ie := ev.data.(session.TabIndicatorEvent)
				if ie.TabID == tabID && ie.Indicator != nil && ie.Indicator.Summary == "kitsune_plugin_test" {
					sawTitleIndicator = true
					break
				}
			}
		}
		emitter.mu.Unlock()
		if sawTitleIndicator {
			break
		}
		select {
		case <-emitter.notify:
		case <-deadline:
			t.Fatal("timed out waiting for tab indicator with OSC 2 title")
		}
	}

	// Wait for command to finish and verify indicator is cleared.
	emitter.waitForFinishedBlock(t, b.ID, 6*time.Second)

	ws := mgr.GetWorkspace()
	if ws.Tabs[0].Indicator != nil {
		t.Fatalf("expected indicator cleared after command finish, got %+v", ws.Tabs[0].Indicator)
	}
	if ws.Tabs[0].Program != "" {
		t.Fatalf("expected program cleared after command finish, got %q", ws.Tabs[0].Program)
	}
}
