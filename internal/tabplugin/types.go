package tabplugin

// IndicatorState represents the semantic runtime status reported by a tab plugin.
// When non-empty, it overrides the tab's default shell status dot/spinner in the sidebar.
type IndicatorState string

const (
	IndicatorStateNone      IndicatorState = ""
	IndicatorStateIdle      IndicatorState = "idle"
	IndicatorStateWorking   IndicatorState = "working"
	IndicatorStateAttention IndicatorState = "attention"
	IndicatorStateWarning   IndicatorState = "warning"
	IndicatorStateError     IndicatorState = "error"
)

// BadgeTone controls the visual color semantics of an indicator badge in the sidebar.
type BadgeTone string

const (
	BadgeToneNeutral BadgeTone = "neutral"
	BadgeToneAccent  BadgeTone = "accent"
	BadgeToneSuccess BadgeTone = "success"
	BadgeToneWarning BadgeTone = "warning"
	BadgeToneDanger  BadgeTone = "danger"
	BadgeToneInfo    BadgeTone = "info"
)

// IndicatorBadge is a compact pill displayed beneath the tab's title/cwd.
type IndicatorBadge struct {
	ID      string    `json:"id"`
	Icon    string    `json:"icon,omitempty"`
	Label   string    `json:"label"`
	Tone    BadgeTone `json:"tone,omitempty"`
	Tooltip string    `json:"tooltip,omitempty"`
}

// TabIndicator holds plugin-provided custom status and metadata for a vertical tab.
type TabIndicator struct {
	PluginID       string           `json:"pluginId"`
	State          IndicatorState   `json:"state,omitempty"`
	Summary        string           `json:"summary,omitempty"`
	Badges         []IndicatorBadge `json:"badges,omitempty"`
	CollapsedBadge string           `json:"collapsedBadge,omitempty"`
	Tooltip        string           `json:"tooltip,omitempty"`
	UpdatedAt      int64            `json:"updatedAt"`
}

// TabContext describes the running command and runtime environment of a tab passed to plugins.
type TabContext struct {
	TabID          string `json:"tabId"`
	Program        string `json:"program"`
	Command        string `json:"command"`
	CWD            string `json:"cwd"`
	ShellPID       int    `json:"shellPid"`
	ForegroundPGID int    `json:"foregroundPgid"`
	TerminalTitle  string `json:"terminalTitle"`
	AltScreen      bool   `json:"altScreen"`
	StartedAt      int64  `json:"startedAt"`
}

// PluginInfo describes a registered built-in or external tab plugin.
type PluginInfo struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Source   string   `json:"source"` // "builtin" or "external"
	Path     string   `json:"path,omitempty"`
	Enabled  bool     `json:"enabled"`
	Programs []string `json:"programs,omitempty"`
}

// Clone returns a deep copy of TabIndicator (safe for cross-goroutine sharing).
func (ind *TabIndicator) Clone() *TabIndicator {
	if ind == nil {
		return nil
	}
	cp := *ind
	if ind.Badges != nil {
		cp.Badges = make([]IndicatorBadge, len(ind.Badges))
		copy(cp.Badges, ind.Badges)
	}
	return &cp
}

// EqualContent reports whether two indicators carry identical visual content, ignoring UpdatedAt.
func (ind *TabIndicator) EqualContent(other *TabIndicator) bool {
	if ind == nil && other == nil {
		return true
	}
	if ind == nil || other == nil {
		return false
	}
	if ind.PluginID != other.PluginID ||
		ind.State != other.State ||
		ind.Summary != other.Summary ||
		ind.CollapsedBadge != other.CollapsedBadge ||
		ind.Tooltip != other.Tooltip ||
		len(ind.Badges) != len(other.Badges) {
		return false
	}
	for i := range ind.Badges {
		if ind.Badges[i] != other.Badges[i] {
			return false
		}
	}
	return true
}
