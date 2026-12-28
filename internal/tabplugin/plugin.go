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
