package services

import (
	"context"
	"fmt"
	"sync"

	"github.com/wailsapp/wails/v3/pkg/application"

	"kitsune.com.br/terminal/internal/session"
	"kitsune.com.br/terminal/internal/storage"
	"kitsune.com.br/terminal/internal/tabplugin"
)

type wailsEmitter struct {
	app *application.App
}

func (e *wailsEmitter) Emit(eventName string, data any) {
	if e.app == nil {
		return
	}
	e.app.Event.Emit(eventName, data)
}

// TerminalService exposes terminal session, tab, and block operations to the Wails v3 frontend.
type TerminalService struct {
	mu      sync.Mutex
	store   *storage.Store
	manager *session.Manager
}

// NewTerminalService constructs an unstarted TerminalService.
func NewTerminalService() *TerminalService {
	return &TerminalService{}
}

// ServiceStartup is called by Wails v3 during application boot.
func (s *TerminalService) ServiceStartup(_ context.Context, _ application.ServiceOptions) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.manager != nil {
		return nil
	}

	dbPath, err := storage.DefaultDBPath()
	if err != nil {
		return fmt.Errorf("resolve sqlite db path: %w", err)
	}
	store, err := storage.Open(dbPath)
	if err != nil {
		return fmt.Errorf("open session store: %w", err)
	}

	mgr, err := session.NewManager(store, &wailsEmitter{app: application.Get()})
	if err != nil {
		_ = store.Close()
		return fmt.Errorf("init session manager: %w", err)
	}

	s.store = store
	s.manager = mgr
	return nil
}

// ServiceShutdown is called by Wails v3 when the application exits.
func (s *TerminalService) ServiceShutdown() error {
	s.mu.Lock()
	mgr := s.manager
	store := s.store
	s.manager = nil
	s.store = nil
	s.mu.Unlock()

	if mgr != nil {
		mgr.Close()
	}
	if store != nil {
		return store.Close()
	}
	return nil
}

func (s *TerminalService) getManager() (*session.Manager, error) {
	s.mu.Lock()
	mgr := s.manager
	s.mu.Unlock()
	if mgr == nil {
		return nil, fmt.Errorf("terminal service not initialized")
	}
	return mgr, nil
}

// GetWorkspace returns all open vertical tabs, their blocks, and the active tab ID.
func (s *TerminalService) GetWorkspace() (session.WorkspaceState, error) {
	mgr, err := s.getManager()
	if err != nil {
		return session.WorkspaceState{}, err
	}
	return mgr.GetWorkspace(), nil
}

// GetPtyStreamURL returns the authenticated loopback WebSocket URL for binary PTY I/O.
func (s *TerminalService) GetPtyStreamURL() (string, error) {
	mgr, err := s.getManager()
	if err != nil {
		return "", err
	}
	return mgr.PtyStreamURL(), nil
}

// CreateTab creates a new vertical tab with a persistent shell session.
func (s *TerminalService) CreateTab(title, cwd string) (session.Tab, error) {
	mgr, err := s.getManager()
	if err != nil {
		return session.Tab{}, err
	}
	return mgr.CreateTab(title, cwd)
}

// CloseTab closes a tab and terminates its shell, returning the updated workspace state.
func (s *TerminalService) CloseTab(tabID string) (session.WorkspaceState, error) {
	mgr, err := s.getManager()
	if err != nil {
		return session.WorkspaceState{}, err
	}
	return mgr.CloseTab(tabID)
}

// SetActiveTab switches the active vertical tab.
func (s *TerminalService) SetActiveTab(tabID string) error {
	mgr, err := s.getManager()
	if err != nil {
		return err
	}
	return mgr.SetActiveTab(tabID)
}

// RenameTab renames a vertical tab.
func (s *TerminalService) RenameTab(tabID, title string) error {
	mgr, err := s.getManager()
	if err != nil {
		return err
	}
	return mgr.RenameTab(tabID, title)
}

// RestartTab restarts the shell process for a tab whose shell has exited.
func (s *TerminalService) RestartTab(tabID string) error {
	mgr, err := s.getManager()
	if err != nil {
		return err
	}
	return mgr.RestartTab(tabID)
}

// RunCommand submits a command from the dedicated input bar to the tab's shell.
func (s *TerminalService) RunCommand(tabID, command string) (session.Block, error) {
	mgr, err := s.getManager()
	if err != nil {
		return session.Block{}, err
	}
	return mgr.RunCommand(tabID, command)
}

// WriteInput sends raw input directly to the tab's PTY (for interactive prompts & TUI apps).
func (s *TerminalService) WriteInput(tabID, data string) error {
	mgr, err := s.getManager()
	if err != nil {
		return err
	}
	return mgr.WriteInput(tabID, data)
}

// SendInterrupt sends Ctrl+C (0x03) to the tab's running command.
func (s *TerminalService) SendInterrupt(tabID string) error {
	mgr, err := s.getManager()
	if err != nil {
		return err
	}
	return mgr.SendInterrupt(tabID)
}

// Resize updates the PTY dimensions for a tab.
func (s *TerminalService) Resize(tabID string, rows, cols int) error {
	mgr, err := s.getManager()
	if err != nil {
		return err
	}
	return mgr.Resize(tabID, rows, cols)
}

// ToggleBlockCollapsed sets a single block's collapsed state.
func (s *TerminalService) ToggleBlockCollapsed(tabID, blockID string, collapsed bool) error {
	mgr, err := s.getManager()
	if err != nil {
		return err
	}
	return mgr.ToggleBlockCollapsed(tabID, blockID, collapsed)
}

// SetAllBlocksCollapsed collapses or expands all finished blocks in a tab.
func (s *TerminalService) SetAllBlocksCollapsed(tabID string, collapsed bool) error {
	mgr, err := s.getManager()
	if err != nil {
		return err
	}
	return mgr.SetAllBlocksCollapsed(tabID, collapsed)
}

// DeleteBlock removes a finished block from a tab.
func (s *TerminalService) DeleteBlock(tabID, blockID string) error {
	mgr, err := s.getManager()
	if err != nil {
		return err
	}
	return mgr.DeleteBlock(tabID, blockID)
}

// ClearTabBlocks clears all finished blocks in a tab.
func (s *TerminalService) ClearTabBlocks(tabID string) error {
	mgr, err := s.getManager()
	if err != nil {
		return err
	}
	return mgr.ClearTabBlocks(tabID)
}

// CompletePath returns filesystem path suggestions relative to the tab's working directory.
func (s *TerminalService) CompletePath(tabID, partial string) ([]session.PathSuggestion, error) {
	mgr, err := s.getManager()
	if err != nil {
		return nil, err
	}
	return mgr.CompletePath(tabID, partial), nil
}

// ListPlugins returns all registered built-in and external tab indicator plugins.
func (s *TerminalService) ListPlugins() ([]tabplugin.PluginInfo, error) {
	mgr, err := s.getManager()
	if err != nil {
		return nil, err
	}
	return mgr.ListPlugins(), nil
}

// ReloadPlugins reloads external tab indicator plugins from the user plugins directory.
func (s *TerminalService) ReloadPlugins() ([]tabplugin.PluginInfo, error) {
	mgr, err := s.getManager()
	if err != nil {
		return nil, err
	}
	return mgr.ReloadPlugins()
}
