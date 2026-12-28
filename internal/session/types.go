package session

import "kitsune.com.br/terminal/internal/tabplugin"

// BlockStatus represents the lifecycle state of a command block.
type BlockStatus string

const (
	BlockStatusPending  BlockStatus = "pending"
	BlockStatusRunning  BlockStatus = "running"
	BlockStatusFinished BlockStatus = "finished"
)

// TabStatus represents the live runtime state of a tab's shell session.
type TabStatus string

const (
	TabStatusStarting TabStatus = "starting"
	TabStatusIdle     TabStatus = "idle"
	TabStatusRunning  TabStatus = "running"
	TabStatusExited   TabStatus = "exited"
)

// Block represents a single command execution and its captured output inside a tab.
type Block struct {
	ID          string      `json:"id"`
	TabID       string      `json:"tabId"`
	Seq         int64       `json:"seq"`
	Command     string      `json:"command"`
	CWD         string      `json:"cwd"`
	Output      string      `json:"output"`
	Truncated   bool        `json:"truncated"`
	ExitCode    *int        `json:"exitCode"`
	Status      BlockStatus `json:"status"`
	StartedAt   int64       `json:"startedAt"`
	FinishedAt  *int64      `json:"finishedAt"`
	DurationMs  int64       `json:"durationMs"`
	IsCollapsed bool        `json:"isCollapsed"`
	WasAltScr   bool        `json:"wasAltScreen"`
}

// Tab represents a vertical terminal tab backed by a persistent shell session.
type Tab struct {
	ID           string                  `json:"id"`
	Title        string                  `json:"title"`
	CustomTitle  bool                    `json:"customTitle"`
	Position     int                     `json:"position"`
	CWD          string                  `json:"cwd"`
	Shell        string                  `json:"shell"`
	IsActive     bool                    `json:"isActive"`
	Status       TabStatus               `json:"status"`
	AltScreen    bool                    `json:"altScreen"`
	LastExitCode *int                    `json:"lastExitCode"`
	Program      string                  `json:"program,omitempty"`
	Indicator    *tabplugin.TabIndicator `json:"indicator,omitempty"`
	CreatedAt    int64                   `json:"createdAt"`
	Blocks       []Block                 `json:"blocks"`
}

// WorkspaceState is returned to the frontend on initial hydration.
type WorkspaceState struct {
	Tabs        []Tab  `json:"tabs"`
	ActiveTabID string `json:"activeTabId"`
}

// --- Wails v3 Event Payloads ---

// PtyOutputEvent carries a batched chunk of live terminal output for a running block.
type PtyOutputEvent struct {
	TabID   string `json:"tabId"`
	BlockID string `json:"blockId"`
	Data    string `json:"data"`
}

// BlockCreatedEvent is emitted when a new command block is created.
type BlockCreatedEvent struct {
	TabID string `json:"tabId"`
	Block Block  `json:"block"`
}

// BlockUpdatedEvent is emitted when a block transitions state (e.g., pending->running or finished).
type BlockUpdatedEvent struct {
	TabID string `json:"tabId"`
	Block Block  `json:"block"`
}

// TabUpdatedEvent is emitted when a tab's status, cwd, title, or alt-screen mode changes.
type TabUpdatedEvent struct {
	TabID        string    `json:"tabId"`
	Title        string    `json:"title"`
	CustomTitle  bool      `json:"customTitle"`
	CWD          string    `json:"cwd"`
	Status       TabStatus `json:"status"`
	AltScreen    bool      `json:"altScreen"`
	LastExitCode *int      `json:"lastExitCode"`
	Program      string    `json:"program,omitempty"`
}

// TabIndicatorEvent is emitted when a tab plugin publishes or clears custom indicator data.
type TabIndicatorEvent struct {
	TabID     string                  `json:"tabId"`
	Indicator *tabplugin.TabIndicator `json:"indicator"`
}

// PathSuggestion represents a filesystem completion candidate for the command input bar.
type PathSuggestion struct {
	Label string `json:"label"`
	Value string `json:"value"`
	IsDir bool   `json:"isDir"`
}
