package tabplugin

import (
	"context"
	"time"
)

// Plugin provides custom vertical tab indicator data for matching running programs.
type Plugin interface {
	// ID returns a unique stable identifier for the plugin (e.g., "opencode").
	ID() string
	// Info returns metadata describing the plugin.
	Info() PluginInfo
	// Match reports whether this plugin should handle the given tab's running program.
	Match(tab TabContext) bool
	// PollInterval returns how frequently the coordinator should poll this plugin while active.
	PollInterval() time.Duration
	// Poll collects current indicator data for a matched tab. Returning (nil, nil) clears the indicator.
	Poll(ctx context.Context, tab TabContext) (*TabIndicator, error)
}

// WatchPlugin is an optional interface that plugins can implement to push immediate refresh
// signals (for example, via SSE, filesystem watches, or sockets) instead of waiting for PollInterval.
// StartWatch runs in a dedicated goroutine only while at least one tab matches the plugin,
// and must exit cleanly when ctx is cancelled.
type WatchPlugin interface {
	Plugin
	StartWatch(ctx context.Context, triggerRefresh func()) error
}

// UnbindPlugin is an optional interface plugins can implement to be notified
// when a tab stops matching them — the command finished, the tab was closed,
// the tab rebound to a different plugin, or the coordinator shut down. It
// lets stateful plugins release per-tab resources (e.g. OpenCode session
// claims). OnTabUnbind is invoked synchronously while the Coordinator's
// internal lock is held and must never call back into the Coordinator.
type UnbindPlugin interface {
	Plugin
	OnTabUnbind(tabID string)
}
