package opencode

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"kitsune.com.br/terminal/internal/tabplugin"
)

const (
	pluginID            = "opencode"
	defaultPollInterval = 3 * time.Second
	httpClientTimeout   = 2 * time.Second
	// switchHintTTL is how long a session.created / tui.session.select hint
	// stays actionable; the SSE trigger makes the owning tab poll well within
	// it, so the TTL only bounds staleness when polls are delayed.
	switchHintTTL = 15 * time.Second
)

// serviceConfig mirrors ~/.local/state/opencode/service.json.
type serviceConfig struct {
	URL      string `json:"url"`
	Password string `json:"password"`
}

type sessionInfo struct {
	ID       string  `json:"id"`
	ParentID string  `json:"parentID"`
	Agent    string  `json:"agent"`
	Title    string  `json:"title"`
	Cost     float64 `json:"cost"`
	Model    struct {
		ID         string `json:"id"`
		ProviderID string `json:"providerID"`
	} `json:"model"`
	Tokens struct {
		Input     int64 `json:"input"`
		Output    int64 `json:"output"`
		Reasoning int64 `json:"reasoning"`
		Cache     struct {
			Read  int64 `json:"read"`
			Write int64 `json:"write"`
		} `json:"cache"`
	} `json:"tokens"`
	Time struct {
		Created int64 `json:"created"`
		Updated int64 `json:"updated"`
		Busy    int64 `json:"busy"`
		Idle    int64 `json:"idle"`
	} `json:"time"`
	Location struct {
		Directory string `json:"directory"`
	} `json:"location"`
}

type activeSessionsResponse struct {
	Data map[string]struct {
		Type string `json:"type"`
	} `json:"data"`
}

type sessionsListResponse struct {
	Data []sessionInfo `json:"data"`
}

type sessionSingleResponse struct {
	Data sessionInfo `json:"data"`
}

type permissionRequest struct {
	ID        string `json:"id"`
	SessionID string `json:"sessionID"`
	Action    string `json:"action"`
	Message   string `json:"message"`
}

type permissionsResponse struct {
	Data []permissionRequest `json:"data"`
}

type formInfo struct {
	ID        string `json:"id"`
	SessionID string `json:"sessionID"`
	Title     string `json:"title"`
}

type formsResponse struct {
	Data []formInfo `json:"data"`
}

// Plugin provides live vertical tab indicators for tabs running OpenCode.
type Plugin struct {
	servicePath string
	httpClient  *http.Client
	sseClient   *http.Client

	mu            sync.Mutex
	cachedService *serviceConfig
	retrySessions map[string]bool
	// claims maps a root session ID to the tab that resolved it, so tabs
	// running OpenCode in the same working directory bind different sessions
	// instead of all mirroring the newest one. Guarded by mu. Each tab holds
	// at most one claim; claims are released via OnTabUnbind and when the
	// session disappears from its directory listing.
	claims map[string]string
	// tabTitles tracks the last-seen terminal-title kind per tab, so a
	// specific→generic transition ("OC | <title>" → "OpenCode") is recognized
	// as the TUI navigating off its titled session. Guarded by mu.
	tabTitles map[string]titleKind
	// tabDirs remembers each bound tab's working directory, to attribute SSE
	// switch hints to a tab when only one runs OpenCode in that directory.
	// Guarded by mu.
	tabDirs map[string]string
	// switchHints records when session.created / tui.session.select /
	// session-activation events named each session, so the owning tab's next
	// poll can rebind to it. Guarded by mu.
	switchHints map[string]switchHint
	// tabOverrides records, per tab, a session outside the tab's own
	// directory that a switch hint bound it to (the TUI switched its
	// location to another project, e.g. an opencode worktree). Display-only:
	// claims stay directory-scoped. Cleared when the session disappears or a
	// later switch supersedes it. Guarded by mu.
	tabOverrides map[string]string
}

// New creates the built-in OpenCode tab plugin using the default service discovery path.
func New() *Plugin {
	return NewWithServicePath(DefaultServicePath())
}

// NewWithServicePath creates an OpenCode plugin pointing at a custom service.json path (for testing).
func NewWithServicePath(servicePath string) *Plugin {
	return &Plugin{
		servicePath: servicePath,
		httpClient: &http.Client{
			Timeout: httpClientTimeout,
		},
		sseClient: &http.Client{
			// No overall timeout for long-lived SSE connections; cancelled via request context.
			Timeout: 0,
		},
		retrySessions: make(map[string]bool),
		claims:        make(map[string]string),
		tabTitles:     make(map[string]titleKind),
		tabDirs:       make(map[string]string),
		switchHints:   make(map[string]switchHint),
		tabOverrides:  make(map[string]string),
	}
}

// DefaultServicePath returns $XDG_STATE_HOME/opencode/service.json or ~/.local/state/opencode/service.json.
func DefaultServicePath() string {
	if xdg := strings.TrimSpace(os.Getenv("XDG_STATE_HOME")); xdg != "" {
		return filepath.Join(xdg, "opencode", "service.json")
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".local", "state", "opencode", "service.json")
}

func (p *Plugin) ID() string {
	return pluginID
}

func (p *Plugin) Info() tabplugin.PluginInfo {
	return tabplugin.PluginInfo{
		ID:       pluginID,
		Name:     "OpenCode",
		Source:   "builtin",
		Enabled:  true,
		Programs: []string{"opencode"},
	}
}

func (p *Plugin) Match(tab tabplugin.TabContext) bool {
	prog := strings.ToLower(strings.TrimSpace(tab.Program))
	return prog == "opencode" || prog == "oc"
}

func (p *Plugin) PollInterval() time.Duration {
	return defaultPollInterval
}

// Poll queries the local OpenCode background service for the session corresponding to tab.
func (p *Plugin) Poll(ctx context.Context, tab tabplugin.TabContext) (*tabplugin.TabIndicator, error) {
	cfg, err := p.loadServiceConfig(false)
	if err != nil || cfg == nil || cfg.URL == "" {
		// Service not running or unavailable — fall back gracefully to default tab status.
		return nil, nil
	}

	p.rememberTabDir(tab.TabID, tab.CWD)

	activeMap, err := p.fetchActiveSessions(ctx, cfg)
	if err != nil {
		// Retry once after reloading service.json in case OpenCode restarted on a new port.
		cfg, reloadErr := p.loadServiceConfig(true)
		if reloadErr != nil || cfg == nil || cfg.URL == "" {
			return nil, nil
		}
		activeMap, err = p.fetchActiveSessions(ctx, cfg)
		if err != nil {
			return nil, err
		}
	}

	root, dirUsed, err := p.resolveSession(ctx, cfg, tab, activeMap)
	if err != nil {
		return nil, err
	}
	if root == nil {
		// OpenCode is running in this tab, but no session exists yet (e.g., landing screen).
		return &tabplugin.TabIndicator{
			PluginID: pluginID,
			State:    tabplugin.IndicatorStateIdle,
			Summary:  "Ready",
			Badges: []tabplugin.IndicatorBadge{
				{
					ID:    "status",
					Icon:  "sparkles",
					Label: "Ready",
					Tone:  tabplugin.BadgeToneNeutral,
				},
			},
			Tooltip:   "OpenCode — Ready",
			UpdatedAt: time.Now().UnixMilli(),
		}, nil
	}

	children, _ := p.fetchChildSessions(ctx, cfg, root.ID)
	sessionIDs := make(map[string]struct{}, 1+len(children))
	sessionIDs[root.ID] = struct{}{}

	var runningSubagents []sessionInfo
	totalCost := root.Cost
	totalIn := root.Tokens.Input
	totalOut := root.Tokens.Output
	totalReason := root.Tokens.Reasoning
	totalCacheRead := root.Tokens.Cache.Read

	for _, ch := range children {
		sessionIDs[ch.ID] = struct{}{}
		if activeMap[ch.ID] {
			runningSubagents = append(runningSubagents, ch)
		}
		totalCost += ch.Cost
		totalIn += ch.Tokens.Input
		totalOut += ch.Tokens.Output
		totalReason += ch.Tokens.Reasoning
		totalCacheRead += ch.Tokens.Cache.Read
	}

	perms, _ := p.fetchPendingPermissions(ctx, cfg, dirUsed, sessionIDs)
	forms, _ := p.fetchPendingForms(ctx, cfg, dirUsed, sessionIDs)

	rootActive := activeMap[root.ID]
	retrying := p.isRetrying(root.ID)
	if !rootActive {
		p.setRetrying(root.ID, false)
		retrying = false
	}

	return buildIndicator(
		*root,
		children,
		runningSubagents,
		rootActive,
		retrying,
		len(perms),
		len(forms),
		totalCost,
		totalIn,
		totalOut,
		totalReason,
		totalCacheRead,
		tab.CustomTitle,
	), nil
}

// StartWatch maintains a shared SSE subscription to OpenCode's /api/event endpoint
// while at least one tab runs opencode, triggering near-instant refreshes.
func (p *Plugin) StartWatch(ctx context.Context, triggerRefresh func()) error {
	backoff := 500 * time.Millisecond
	const maxBackoff = 5 * time.Second

	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		cfg, err := p.loadServiceConfig(true)
		if err != nil || cfg == nil || cfg.URL == "" {
			if !sleepContext(ctx, backoff) {
				return ctx.Err()
			}
			backoff = nextBackoff(backoff, maxBackoff)
			continue
		}

		connected, streamErr := p.streamEvents(ctx, cfg, triggerRefresh)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if connected {
			backoff = 500 * time.Millisecond
		} else {
			backoff = nextBackoff(backoff, maxBackoff)
		}
		_ = streamErr
		if !sleepContext(ctx, backoff) {
			return ctx.Err()
		}
	}
}

func (p *Plugin) streamEvents(ctx context.Context, cfg *serviceConfig, triggerRefresh func()) (bool, error) {
	eventTypes := []string{
		"session.status",
		"session.idle",
		"session.execution.started",
		"session.execution.succeeded",
		"session.execution.failed",
		"session.execution.interrupted",
		"session.retry.scheduled",
		"session.created",
		"session.renamed",
		"session.deleted",
		"tui.session.select",
		"session.step.started",
		"session.viewed",
		"session.usage.updated",
		"permission.asked",
		"permission.replied",
		"form.created",
		"form.replied",
		"form.cancelled",
	}

	q := url.Values{}
	for _, et := range eventTypes {
		q.Add("types", et)
	}
	endpoint := strings.TrimRight(cfg.URL, "/") + "/api/event?" + q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Accept", "text/event-stream")
	applyAuth(req, cfg)

	resp, err := p.sseClient.Do(req)
	if err != nil {
		return false, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("sse status %d", resp.StatusCode)
	}

	scanner := bufio.NewScanner(resp.Body)
	// Allow moderately large SSE JSON lines.
	scanner.Buffer(make([]byte, 0, 64*1024), 512*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" {
			continue
		}
		p.observeSSEPayload(payload)
		triggerRefresh()
	}
	return true, scanner.Err()
}

func (p *Plugin) observeSSEPayload(payload string) {
	// OpenCode has carried the event payload under "properties" (older
	// servers), under "data" (current protocol), and once nested as
	// {"type","payload":{"type","properties"}} — accept all three shapes.
	var envelope struct {
		Type       string          `json:"type"`
		Properties json.RawMessage `json:"properties"`
		Data       json.RawMessage `json:"data"`
		Payload    struct {
			Type       string          `json:"type"`
			Properties json.RawMessage `json:"properties"`
			Data       json.RawMessage `json:"data"`
		} `json:"payload"`
	}
	if err := json.Unmarshal([]byte(payload), &envelope); err != nil {
		return
	}
	props := envelope.Properties
	if len(props) == 0 {
		props = envelope.Data
	}
	evType := envelope.Type
	if evType == "" && envelope.Payload.Type != "" {
		evType = envelope.Payload.Type
		props = envelope.Payload.Properties
		if len(props) == 0 {
			props = envelope.Payload.Data
		}
	}

	// session.renamed needs no claim handling here: the triggerRefresh call
	// below makes every matched tab poll immediately, and generated titles
	// re-point bindings via switchClaim within seconds. session.created,
	// tui.session.select, and session activations (session.status busy,
	// session.execution.started, session.step.started — a prompt or step
	// running, i.e. the user typing in that session — or session.viewed, the
	// session the TUI is displaying) feed switchHints instead of claiming
	// directly: nothing in the events identifies which TUI switched, so
	// claiming at event time would be a guess that mis-binds in exactly the
	// simultaneous cases it was meant to fix. The hints defer attribution to
	// each tab's poll, where the tab's own terminal title, claim state, and
	// directory disambiguate — see resolveSession step 3.
	switch evType {
	case "session.created", "tui.session.select":
		var info struct {
			SessionID string `json:"sessionID"`
		}
		if json.Unmarshal(props, &info) == nil && info.SessionID != "" {
			p.noteSwitchHint(info.SessionID, false)
		}
	case "session.execution.started", "session.step.started", "session.viewed":
		var info struct {
			SessionID string `json:"sessionID"`
		}
		if json.Unmarshal(props, &info) == nil && info.SessionID != "" {
			p.noteSwitchHint(info.SessionID, true)
		}
	case "session.retry.scheduled":
		var info struct {
			SessionID string `json:"sessionID"`
		}
		if json.Unmarshal(props, &info) == nil && info.SessionID != "" {
			p.setRetrying(info.SessionID, true)
		}
	case "session.status":
		var info struct {
			SessionID string `json:"sessionID"`
			Status    struct {
				Type string `json:"type"`
			} `json:"status"`
		}
		if json.Unmarshal(props, &info) == nil && info.SessionID != "" {
			p.setRetrying(info.SessionID, info.Status.Type == "retry")
			if info.Status.Type == "busy" {
				p.noteSwitchHint(info.SessionID, true)
			}
		}
	case "session.idle", "session.execution.succeeded", "session.execution.failed", "session.execution.interrupted":
		var info struct {
			SessionID string `json:"sessionID"`
		}
		if json.Unmarshal(props, &info) == nil && info.SessionID != "" {
			p.setRetrying(info.SessionID, false)
		}
	case "session.deleted":
		var info struct {
			SessionID string `json:"sessionID"`
		}
		if json.Unmarshal(props, &info) == nil && info.SessionID != "" {
			// Release the claim immediately instead of waiting for the
			// owner's next poll to notice the session vanished from the
			// directory listing.
			p.releaseSessionClaim(info.SessionID)
		}
	}
}

func (p *Plugin) setRetrying(sessionID string, retrying bool) {
	p.mu.Lock()
	if retrying {
		p.retrySessions[sessionID] = true
	} else {
		delete(p.retrySessions, sessionID)
	}
	p.mu.Unlock()
}

func (p *Plugin) isRetrying(sessionID string) bool {
	p.mu.Lock()
	v := p.retrySessions[sessionID]
	p.mu.Unlock()
	return v
}

func (p *Plugin) loadServiceConfig(forceReload bool) (*serviceConfig, error) {
	p.mu.Lock()
	if !forceReload && p.cachedService != nil {
		cp := *p.cachedService
		p.mu.Unlock()
		return &cp, nil
	}
	p.mu.Unlock()

	if p.servicePath == "" {
		return nil, errors.New("opencode service path unknown")
	}
	data, err := os.ReadFile(p.servicePath)
	if err != nil {
		p.mu.Lock()
		p.cachedService = nil
		p.mu.Unlock()
		return nil, err
	}
	var cfg serviceConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, err
	}
	cfg.URL = strings.TrimRight(strings.TrimSpace(cfg.URL), "/")
	if cfg.URL == "" {
		return nil, errors.New("empty service url")
	}

	p.mu.Lock()
	p.cachedService = &cfg
	p.mu.Unlock()
	return &cfg, nil
}

func (p *Plugin) doJSON(ctx context.Context, cfg *serviceConfig, endpoint string, dst any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	applyAuth(req, cfg)

	resp, err := p.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("opencode api %s returned status %d", endpoint, resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 2*1024*1024)).Decode(dst)
}

func (p *Plugin) fetchActiveSessions(ctx context.Context, cfg *serviceConfig) (map[string]bool, error) {
	var resp activeSessionsResponse
	if err := p.doJSON(ctx, cfg, cfg.URL+"/api/session/active", &resp); err != nil {
		return nil, err
	}
	active := make(map[string]bool, len(resp.Data))
	for id, st := range resp.Data {
		if st.Type == "running" {
			active[id] = true
		}
	}
	return active, nil
}

// resolveSession maps a tab to the OpenCode root session it is running.
//
// Resolution ladder (first hit wins):
//  1. An explicit --session/-s flag on the tab's command line (authoritative;
//     may deliberately share a session also running in another tab, so it
//     bypasses claims entirely).
//  2. Sessions located in the tab's working directory — raw path first, then
//     the symlink-resolved path — filtered to root sessions (ParentID empty;
//     subagents never match directly).
//  3. A switch hint: a session.created, tui.session.select, or
//     session-activation (session.status busy, session.execution.started,
//     session.step.started — a prompt or step running — or session.viewed,
//     the session the TUI is displaying) SSE event recently named a session,
//     and this tab is the only OpenCode tab that could own it — the hinted
//     session is the one this tab's TUI just switched to. An activation
//     hint may override even a specific terminal title, because the TUIs do
//     not retitle when switching internal session tabs and a cached title
//     can name a session the TUI left; creation and control hints yield to
//     a specific title, which is fresh evidence the TUI did not switch. A
//     hint naming a session in another directory means the TUI switched its
//     location to another project: the session is displayed without a
//     claim (claims stay directory-scoped) and remembered as the tab's
//     override until a later switch supersedes it.
//  4. An OSC 0/2 terminal-title match (exact, then prefix/contains) — the
//     strongest evidence of which session this TUI currently displays. Binds
//     even when another tab holds the claim (two tabs can genuinely run the
//     same session, e.g. via `opencode continue`), but only takes over the
//     claim when it is free, so identical titles never ping-pong a claim
//     between tabs.
//  5. This tab's own surviving claim (sticky): keeps a tab bound to its
//     session even when newer sessions later appear in the directory —
//     unless the terminal title just went from specific to generic, which
//     means the TUI navigated off its titled session (typically to a freshly
//     created one); the claim is released and resolution continues instead.
//  6. The best unclaimed candidate — active first, otherwise the newest —
//     claimed for this tab. Claims partition a directory's sessions across
//     the tabs running there, so two tabs never mirror the same session by
//     accident.
//  7. Every candidate is claimed by another tab and nothing matches: the tab
//     has no session of its own (fresh instance on the landing screen, or
//     its session was deleted) — resolve to nil so the tab shows "Ready"
//     instead of another tab's session.
//
// Claims are released when the tab unbinds (OnTabUnbind), when its session
// disappears from the directory listing, and immediately when the service
// emits a session.deleted SSE event, so abandoned sessions do not stay
// reserved forever.
func (p *Plugin) resolveSession(
	ctx context.Context,
	cfg *serviceConfig,
	tab tabplugin.TabContext,
	activeMap map[string]bool,
) (*sessionInfo, string, error) {
	// Track the title kind on every resolve — whichever step wins below — so
	// a specific→generic transition is never missed.
	titleSwitched := p.observeTabTitle(tab.TabID, tab.TerminalTitle)

	// 1. Explicit --session / -s flag in command line.
	if explicitID := extractSessionFlag(tab.Command); explicitID != "" {
		var resp sessionSingleResponse
		if err := p.doJSON(ctx, cfg, cfg.URL+"/api/session/"+url.PathEscape(explicitID), &resp); err == nil && resp.Data.ID != "" {
			s := resp.Data
			dir := s.Location.Directory
			if dir == "" {
				dir = tab.CWD
			}
			return &s, dir, nil
		}
	}

	// 2. Query sessions for the tab's working directory (trying symlink-resolved path as fallback).
	candidates := candidateDirectories(tab.CWD)
	var sessions []sessionInfo
	var matchedDir string
	for _, dir := range candidates {
		q := url.Values{}
		q.Set("directory", dir)
		q.Set("limit", "30")
		var list sessionsListResponse
		if err := p.doJSON(ctx, cfg, cfg.URL+"/api/session?"+q.Encode(), &list); err != nil {
			continue
		}
		if len(list.Data) > 0 {
			sessions = list.Data
			matchedDir = dir
			break
		}
	}
	if len(sessions) == 0 {
		// No sessions in this directory at all — release this tab's claims,
		// which can only point at sessions that no longer exist here.
		p.reconcileClaims(tab.TabID, nil)
		return nil, tab.CWD, nil
	}

	// Keep root sessions only (subagents have ParentID set).
	roots := make([]sessionInfo, 0, len(sessions))
	for _, s := range sessions {
		if s.ParentID == "" {
			roots = append(roots, s)
		}
	}
	if len(roots) == 0 {
		roots = sessions
	}

	// Release this tab's claims whose sessions vanished from the directory
	// (deleted or moved) and find its surviving claim for sticky binding.
	sticky := p.reconcileClaims(tab.TabID, roots)

	// 3. Switch hint from a session.created / tui.session.select /
	// session-activation SSE event: the hinted session is the one this tab's
	// TUI just switched to. An activation hint (a prompt or step running, or
	// the session being viewed) may override even a specific terminal title,
	// because the TUIs do not retitle when switching internal session tabs,
	// so a cached title can name a session the TUI has already left. A hint
	// naming a session outside this directory means the TUI switched its
	// location to another project (e.g. an opencode worktree): display it
	// without claiming and keep it via the tab override until a later switch
	// supersedes it.
	if hinted, inDirectory := p.switchHintSession(ctx, cfg, roots, tab); hinted != nil {
		switch {
		case inDirectory && p.switchClaim(hinted.ID, tab.TabID):
			p.setTabOverride(tab.TabID, "")
			return hinted, matchedDir, nil
		case !inDirectory:
			p.setTabOverride(tab.TabID, hinted.ID)
			return hinted, hinted.Location.Directory, nil
		}
	}

	// 3.5 An established out-of-directory binding: keep displaying the
	// session the TUI switched to while it exists.
	if s := p.tabOverrideSession(ctx, cfg, tab); s != nil {
		return s, s.Location.Directory, nil
	}

	// 4. Match OSC 0/2 terminal title against session titles.
	if cleanTitle := normalizeOpenCodeTitle(tab.TerminalTitle); cleanTitle != "" {
		// Prefer exact case-insensitive title match first.
		for i := range roots {
			if strings.EqualFold(strings.TrimSpace(roots[i].Title), cleanTitle) {
				p.switchClaim(roots[i].ID, tab.TabID)
				return &roots[i], matchedDir, nil
			}
		}
		// Fallback to prefix/contains match (in case terminal title is truncated).
		lowerTitle := strings.ToLower(cleanTitle)
		for i := range roots {
			rt := strings.ToLower(strings.TrimSpace(roots[i].Title))
			if rt != "" && (strings.HasPrefix(rt, lowerTitle) || strings.HasPrefix(lowerTitle, rt)) {
				p.switchClaim(roots[i].ID, tab.TabID)
				return &roots[i], matchedDir, nil
			}
		}
	}

	// 5. Sticky claim: stay bound to the session this tab already owns —
	// unless the TUI's title just went generic ("OC | <title>" → "OpenCode"),
	// meaning it navigated off its titled session (typically to a freshly
	// created one). Release the claim and let the fallback below re-resolve
	// instead of showing a stale session.
	if sticky != nil {
		if titleSwitched {
			p.releaseTabClaims(tab.TabID)
		} else {
			return sticky, matchedDir, nil
		}
	}

	// 6. Claim the best unclaimed session in this directory (active first,
	// otherwise the newest; the API returns newest first).
	if s := p.claimBestUnclaimed(roots, activeMap, tab.TabID); s != nil {
		return s, matchedDir, nil
	}

	// 7. Every candidate is claimed by another tab and no title match: this
	// tab has no session of its own.
	return nil, tab.CWD, nil
}

// titleKind classifies a tab's terminal title for switch detection.
type titleKind int

const (
	// titleKindNone: no title set (fresh TUI, or suspended for $EDITOR, which
	// clears it).
	titleKindNone titleKind = iota
	// titleKindGeneric: "OpenCode"/"OC" — the TUI is on the home route or a
	// fallback-titled session, so the title carries no session identity.
	titleKindGeneric
	// titleKindSpecific: "OC | <session title>" — identifies the session the
	// TUI currently displays.
	titleKindSpecific
)

// classifyTerminalTitle maps a raw OSC 0/2 title onto titleKind. The OpenCode
// TUI sends "OC | <title>" while a titled session is displayed, and the
// generic "OpenCode" on the home route and for fallback-titled sessions
// ("New session - <stamp>"), so a generic title means "not on a titled
// session" rather than "no information".
func classifyTerminalTitle(raw string) titleKind {
	t := strings.TrimSpace(raw)
	if t == "" {
		return titleKindNone
	}
	if normalizeOpenCodeTitle(t) == "" {
		return titleKindGeneric
	}
	return titleKindSpecific
}

// observeTabTitle records the tab's current title kind and reports whether the
// TUI just switched from a titled session to an untitled one (specific →
// generic) — typically a freshly created session, which keeps its fallback
// title until the first prompt generates a real one. Generic → generic is
// deliberately not a switch: without a positive signal the sticky claim
// holds, so bindings never flap between polls while a TUI sits on an
// untitled session.
func (p *Plugin) observeTabTitle(tabID, rawTitle string) bool {
	kind := classifyTerminalTitle(rawTitle)
	p.mu.Lock()
	prev := p.tabTitles[tabID]
	p.tabTitles[tabID] = kind
	p.mu.Unlock()
	return prev == titleKindSpecific && kind == titleKindGeneric
}

// rememberTabDir records a bound tab's working directory for switch-hint
// attribution; cleared by OnTabUnbind.
func (p *Plugin) rememberTabDir(tabID, cwd string) {
	p.mu.Lock()
	p.tabDirs[tabID] = cwd
	p.mu.Unlock()
}

// switchHint records when an SSE event named a session as the one a TUI
// switched to, and whether that came from user activity (a prompt starting
// in the session) rather than a creation or control event.
type switchHint struct {
	at         time.Time
	activation bool
}

// noteSwitchHint records that an event named this session, so the owning
// tab's next poll can rebind to it.
func (p *Plugin) noteSwitchHint(sessionID string, activation bool) {
	p.mu.Lock()
	p.switchHints[sessionID] = switchHint{at: time.Now(), activation: activation}
	for sid, hint := range p.switchHints {
		if time.Since(hint.at) > switchHintTTL {
			delete(p.switchHints, sid)
		}
	}
	p.mu.Unlock()
}

// switchHintSession returns the session a recent switch-hint event pointed
// at, when it is actionable for this tab, and whether that session lives in
// the tab's own directory listing. In-directory hints need this tab to be
// the sole OpenCode tab in that directory. Hints naming a session elsewhere
// — the TUI switched its location to another project, e.g. an opencode
// worktree — cannot be directory-scoped, so they need this tab to be the
// only OpenCode tab at all. Activation hints (a prompt or step running, or
// the session being viewed) override even a specific terminal title, because
// the TUIs do not retitle when switching internal session tabs, so a cached
// title can name a session the TUI left; creation and control hints yield to
// a specific title, which is fresh evidence this TUI did not switch.
func (p *Plugin) switchHintSession(
	ctx context.Context,
	cfg *serviceConfig,
	roots []sessionInfo,
	tab tabplugin.TabContext,
) (*sessionInfo, bool) {
	specificTitle := classifyTerminalTitle(tab.TerminalTitle) == titleKindSpecific

	p.mu.Lock()
	// Sole-tab attribution: how many OpenCode-bound tabs share this tab's
	// working directory, and is this the only OpenCode tab at all.
	candidates := candidateDirectories(tab.CWD)
	inDirTabs := 0
	for _, dir := range p.tabDirs {
		for _, c := range candidates {
			if dir == c {
				inDirTabs++
				break
			}
		}
	}
	soleInDir := inDirTabs <= 1
	soleAnywhere := len(p.tabDirs) <= 1

	// Several sessions can carry fresh hints (e.g. a viewed mark from one
	// switch, then a prompt starting after switching back) — the most recent
	// hint names the session the TUI switched to last, across both scopes.
	inRoots := make(map[string]int, len(roots))
	for i := range roots {
		inRoots[roots[i].ID] = i
	}
	var inDirBest *sessionInfo
	var inDirAt time.Time
	var outID string
	var outAt time.Time
	for sid, hint := range p.switchHints {
		if time.Since(hint.at) > switchHintTTL {
			continue
		}
		if !hint.activation && specificTitle {
			continue
		}
		if idx, ok := inRoots[sid]; ok {
			if !soleInDir {
				continue
			}
			if owner, claimed := p.claims[sid]; claimed && owner != tab.TabID {
				continue
			}
			if inDirBest == nil || hint.at.After(inDirAt) {
				s := roots[idx]
				inDirBest = &s
				inDirAt = hint.at
			}
		} else {
			if !soleAnywhere {
				continue
			}
			if outID == "" || hint.at.After(outAt) {
				outID = sid
				outAt = hint.at
			}
		}
	}
	p.mu.Unlock()

	// The newest hint wins across both scopes: a switch away followed by a
	// switch back within the TTL must end on the later one.
	if outID != "" && (inDirBest == nil || outAt.After(inDirAt)) {
		if s, err := p.fetchSessionByID(ctx, cfg, outID); err == nil && s != nil && s.ParentID == "" {
			return s, false
		}
		// Unknown, deleted, or subagent session (or a transient fetch
		// failure): fall back to the in-directory candidate, if any.
	}
	if inDirBest != nil {
		return inDirBest, true
	}
	return nil, false
}

// setTabOverride records or clears a tab's out-of-directory display binding.
func (p *Plugin) setTabOverride(tabID, sessionID string) {
	p.mu.Lock()
	if sessionID == "" {
		delete(p.tabOverrides, tabID)
	} else {
		p.tabOverrides[tabID] = sessionID
	}
	p.mu.Unlock()
}

// tabOverrideSession returns the out-of-directory session a previous switch
// hint bound the tab to, re-fetched live for the indicator; nil when none is
// active. A deleted session clears the override and lets the normal ladder
// take over; transient fetch errors keep it for the next poll.
func (p *Plugin) tabOverrideSession(ctx context.Context, cfg *serviceConfig, tab tabplugin.TabContext) *sessionInfo {
	p.mu.Lock()
	sid := p.tabOverrides[tab.TabID]
	p.mu.Unlock()
	if sid == "" {
		return nil
	}
	s, err := p.fetchSessionByID(ctx, cfg, sid)
	if err != nil {
		return nil
	}
	if s == nil {
		p.setTabOverride(tab.TabID, "")
		return nil
	}
	return s
}

// fetchSessionByID fetches a single session by ID; (nil, nil) when it does
// not exist.
func (p *Plugin) fetchSessionByID(ctx context.Context, cfg *serviceConfig, sessionID string) (*sessionInfo, error) {
	var resp sessionSingleResponse
	if err := p.doJSON(ctx, cfg, cfg.URL+"/api/session/"+url.PathEscape(sessionID), &resp); err != nil {
		return nil, err
	}
	if resp.Data.ID == "" {
		return nil, nil
	}
	s := resp.Data
	return &s, nil
}

// isFallbackSessionTitle reports whether title is OpenCode's generated

// isFallbackSessionTitle reports whether title is OpenCode's generated
// placeholder ("New session - <ISO stamp>" or "Child session - …"), which
// exists only until the first prompt generates a real title. Mirrors the
// TUI's own check so such titles are never surfaced as tab titles or
// tooltips.
func isFallbackSessionTitle(title string) bool {
	var stamp string
	if s, ok := strings.CutPrefix(title, "New session - "); ok {
		stamp = s
	} else if s, ok := strings.CutPrefix(title, "Child session - "); ok {
		stamp = s
	} else {
		return false
	}
	const shape = "dddd-dd-ddTdd:dd:dd.dddZ"
	if len(stamp) != len(shape) {
		return false
	}
	for i := range stamp {
		if shape[i] == 'd' {
			if stamp[i] < '0' || stamp[i] > '9' {
				return false
			}
		} else if stamp[i] != shape[i] {
			return false
		}
	}
	return true
}

// switchClaim atomically releases every claim held by tabID and claims
// sessionID in its place, unless another tab holds it. Returns false when the
// session is claimed elsewhere; the caller may still display it (an OSC-title
// match is genuine evidence the tab is running it) — it just may not own the
// fallback slot.
func (p *Plugin) switchClaim(sessionID, tabID string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for sid, owner := range p.claims {
		if owner == tabID {
			delete(p.claims, sid)
		}
	}
	if owner, ok := p.claims[sessionID]; ok && owner != tabID {
		return false
	}
	p.claims[sessionID] = tabID
	return true
}

// releaseTabClaims drops every claim held by tabID.
func (p *Plugin) releaseTabClaims(tabID string) {
	p.mu.Lock()
	for sid, owner := range p.claims {
		if owner == tabID {
			delete(p.claims, sid)
		}
	}
	p.mu.Unlock()
}

// releaseSessionClaim drops the claim on a deleted session the moment its
// session.deleted SSE event arrives, instead of waiting for the owner tab's
// next poll to reconcile the directory listing.
func (p *Plugin) releaseSessionClaim(sessionID string) {
	p.mu.Lock()
	delete(p.claims, sessionID)
	p.mu.Unlock()
}

// reconcileClaims releases this tab's claims whose sessions no longer appear
// among the directory candidates (deleted or moved) and returns the tab's
// surviving claimed session for sticky binding, if any.
func (p *Plugin) reconcileClaims(tabID string, candidates []sessionInfo) *sessionInfo {
	p.mu.Lock()
	defer p.mu.Unlock()

	present := make(map[string]bool, len(candidates))
	for i := range candidates {
		present[candidates[i].ID] = true
	}

	var sticky *sessionInfo
	for sid, owner := range p.claims {
		if owner != tabID {
			continue
		}
		if !present[sid] {
			delete(p.claims, sid)
			continue
		}
		for i := range candidates {
			if candidates[i].ID == sid {
				sticky = &candidates[i]
			}
		}
	}
	return sticky
}

// claimBestUnclaimed claims the best unclaimed candidate for tabID — an
// active one first, otherwise the newest (the API returns newest first) —
// and returns it, or nil when every candidate is claimed by another tab.
func (p *Plugin) claimBestUnclaimed(candidates []sessionInfo, activeMap map[string]bool, tabID string) *sessionInfo {
	p.mu.Lock()
	defer p.mu.Unlock()

	unclaimed := func(s *sessionInfo) bool {
		owner, ok := p.claims[s.ID]
		return !ok || owner == tabID
	}
	for i := range candidates {
		if activeMap[candidates[i].ID] && unclaimed(&candidates[i]) {
			s := candidates[i]
			p.claims[s.ID] = tabID
			return &s
		}
	}
	for i := range candidates {
		if unclaimed(&candidates[i]) {
			s := candidates[i]
			p.claims[s.ID] = tabID
			return &s
		}
	}
	return nil
}

// OnTabUnbind releases the tab's session claims when it stops matching this
// plugin (command finished, tab closed, or rebound to another plugin), so its
// sessions become claimable by other tabs in the same directory.
func (p *Plugin) OnTabUnbind(tabID string) {
	p.mu.Lock()
	delete(p.tabTitles, tabID)
	delete(p.tabDirs, tabID)
	delete(p.tabOverrides, tabID)
	p.mu.Unlock()
	p.releaseTabClaims(tabID)
}

func (p *Plugin) fetchChildSessions(ctx context.Context, cfg *serviceConfig, parentID string) ([]sessionInfo, error) {
	q := url.Values{}
	q.Set("parentID", parentID)
	q.Set("limit", "50")
	var list sessionsListResponse
	if err := p.doJSON(ctx, cfg, cfg.URL+"/api/session?"+q.Encode(), &list); err != nil {
		return nil, err
	}
	return list.Data, nil
}

func (p *Plugin) fetchPendingPermissions(
	ctx context.Context,
	cfg *serviceConfig,
	dir string,
	sessionIDs map[string]struct{},
) ([]permissionRequest, error) {
	q := url.Values{}
	if dir != "" {
		q.Set("location[directory]", dir)
	}
	var resp permissionsResponse
	if err := p.doJSON(ctx, cfg, cfg.URL+"/api/permission/request?"+q.Encode(), &resp); err != nil {
		return nil, err
	}
	matched := make([]permissionRequest, 0)
	for _, r := range resp.Data {
		if _, ok := sessionIDs[r.SessionID]; ok {
			matched = append(matched, r)
		}
	}
	return matched, nil
}

func (p *Plugin) fetchPendingForms(
	ctx context.Context,
	cfg *serviceConfig,
	dir string,
	sessionIDs map[string]struct{},
) ([]formInfo, error) {
	q := url.Values{}
	if dir != "" {
		q.Set("location[directory]", dir)
	}
	var resp formsResponse
	if err := p.doJSON(ctx, cfg, cfg.URL+"/api/form?"+q.Encode(), &resp); err != nil {
		return nil, err
	}
	matched := make([]formInfo, 0)
	for _, f := range resp.Data {
		if _, ok := sessionIDs[f.SessionID]; ok {
			matched = append(matched, f)
		}
	}
	return matched, nil
}

func buildIndicator(
	root sessionInfo,
	allChildren []sessionInfo,
	runningSubagents []sessionInfo,
	rootActive bool,
	retrying bool,
	permCount int,
	formCount int,
	totalCost float64,
	totalIn int64,
	totalOut int64,
	totalReason int64,
	totalCacheRead int64,
	customTabTitle bool,
) *tabplugin.TabIndicator {
	attentionCount := permCount + formCount
	working := rootActive || len(runningSubagents) > 0

	var state tabplugin.IndicatorState
	var summary string
	var statusBadge tabplugin.IndicatorBadge

	switch {
	case attentionCount > 0:
		state = tabplugin.IndicatorStateAttention
		switch {
		case permCount > 0 && formCount == 0:
			summary = "Permission needed"
			statusBadge = tabplugin.IndicatorBadge{
				ID:      "status",
				Icon:    "alert",
				Label:   "Permission",
				Tone:    tabplugin.BadgeToneWarning,
				Tooltip: fmt.Sprintf("%d pending permission request(s)", permCount),
			}
		case formCount > 0 && permCount == 0:
			summary = "Question waiting"
			statusBadge = tabplugin.IndicatorBadge{
				ID:      "status",
				Icon:    "alert",
				Label:   "Question",
				Tone:    tabplugin.BadgeToneWarning,
				Tooltip: fmt.Sprintf("%d pending question(s)", formCount),
			}
		default:
			summary = "Needs input"
			statusBadge = tabplugin.IndicatorBadge{
				ID:      "status",
				Icon:    "alert",
				Label:   "Needs input",
				Tone:    tabplugin.BadgeToneWarning,
				Tooltip: fmt.Sprintf("%d permission(s), %d question(s) waiting", permCount, formCount),
			}
		}
	case retrying:
		state = tabplugin.IndicatorStateWarning
		summary = "Retrying"
		statusBadge = tabplugin.IndicatorBadge{
			ID:    "status",
			Icon:  "refresh",
			Label: "Retrying",
			Tone:  tabplugin.BadgeToneWarning,
		}
	case working:
		state = tabplugin.IndicatorStateWorking
		summary = "Working"
		statusBadge = tabplugin.IndicatorBadge{
			ID:    "status",
			Icon:  "activity",
			Label: "Working",
			Tone:  tabplugin.BadgeToneAccent,
		}
	default:
		state = tabplugin.IndicatorStateIdle
		summary = "Idle"
		statusBadge = tabplugin.IndicatorBadge{
			ID:    "status",
			Icon:  "check",
			Label: "Idle",
			Tone:  tabplugin.BadgeToneSuccess,
		}
	}

	badges := []tabplugin.IndicatorBadge{statusBadge}

	if len(runningSubagents) > 0 {
		names := make([]string, 0, len(runningSubagents))
		for _, sub := range runningSubagents {
			t := strings.TrimSpace(sub.Title)
			if t == "" || isFallbackSessionTitle(t) {
				t = sub.Agent
			}
			if t == "" {
				t = sub.ID
			}
			names = append(names, t)
		}
		badges = append(badges, tabplugin.IndicatorBadge{
			ID:      "subagents",
			Icon:    "bot",
			Label:   fmt.Sprintf("%d sub", len(runningSubagents)),
			Tone:    tabplugin.BadgeToneInfo,
			Tooltip: "Running subagents: " + strings.Join(names, ", "),
		})
	}

	totalTokens := totalIn + totalOut + totalReason
	usageDetail := formatUsageDetail(totalCost, totalIn, totalOut, totalReason, totalCacheRead)
	if totalCost > 0 {
		badges = append(badges, tabplugin.IndicatorBadge{
			ID:      "usage",
			Icon:    "coins",
			Label:   formatCost(totalCost),
			Tone:    tabplugin.BadgeToneNeutral,
			Tooltip: usageDetail,
		})
	} else if totalTokens > 0 {
		badges = append(badges, tabplugin.IndicatorBadge{
			ID:      "usage",
			Icon:    "gauge",
			Label:   formatTokens(totalTokens),
			Tone:    tabplugin.BadgeToneNeutral,
			Tooltip: usageDetail,
		})
	}

	collapsedBadge := ""
	if state == tabplugin.IndicatorStateAttention {
		collapsedBadge = "!"
	} else if len(runningSubagents) > 0 {
		collapsedBadge = strconv.Itoa(len(runningSubagents))
	}

	sessionTitle := strings.TrimSpace(root.Title)
	if isFallbackSessionTitle(sessionTitle) {
		// Placeholder titles ("New session - <stamp>") exist only until the
		// first prompt generates a real one; never surface them as tab
		// titles or in tooltips.
		sessionTitle = ""
	}

	var tipLines []string
	tipLines = append(tipLines, "OpenCode")
	// Without a custom tab title the session name becomes the tab title
	// itself (see SuggestedTitle below), so only spell it out here when the
	// user named the tab and it would otherwise be invisible.
	if sessionTitle != "" && customTabTitle {
		tipLines = append(tipLines, "Session: "+sessionTitle)
	}
	tipLines = append(tipLines, "Status: "+summary)
	if len(runningSubagents) > 0 || len(allChildren) > 0 {
		tipLines = append(tipLines, fmt.Sprintf("Subagents: %d active (%d total)", len(runningSubagents), len(allChildren)))
	}
	if root.Agent != "" || root.Model.ID != "" {
		parts := make([]string, 0, 2)
		if root.Agent != "" {
			parts = append(parts, root.Agent)
		}
		if root.Model.ID != "" {
			parts = append(parts, root.Model.ID)
		}
		tipLines = append(tipLines, "Agent: "+strings.Join(parts, " · "))
	}
	if usageDetail != "" {
		tipLines = append(tipLines, usageDetail)
	}

	return &tabplugin.TabIndicator{
		PluginID:       pluginID,
		State:          state,
		Summary:        summary,
		Badges:         badges,
		CollapsedBadge: collapsedBadge,
		Tooltip:        strings.Join(tipLines, "\n"),
		SuggestedTitle: sessionTitle,
		UpdatedAt:      time.Now().UnixMilli(),
	}
}

func applyAuth(req *http.Request, cfg *serviceConfig) {
	if cfg != nil && cfg.Password != "" {
		req.SetBasicAuth("opencode", cfg.Password)
	}
}

func extractSessionFlag(command string) string {
	fields := strings.Fields(command)
	for i := 0; i < len(fields); i++ {
		tok := fields[i]
		if (tok == "--session" || tok == "-s") && i+1 < len(fields) {
			return strings.Trim(fields[i+1], `"'`)
		}
		if strings.HasPrefix(tok, "--session=") {
			return strings.Trim(strings.TrimPrefix(tok, "--session="), `"'`)
		}
		if strings.HasPrefix(tok, "-s=") {
			return strings.Trim(strings.TrimPrefix(tok, "-s="), `"'`)
		}
	}
	return ""
}

func normalizeOpenCodeTitle(raw string) string {
	t := strings.TrimSpace(raw)
	if t == "" {
		return ""
	}
	for _, prefix := range []string{"OC | ", "OpenCode | ", "OpenCode - ", "opencode | ", "opencode - "} {
		if strings.HasPrefix(t, prefix) {
			t = strings.TrimSpace(strings.TrimPrefix(t, prefix))
			break
		}
	}
	// Ignore generic non-session titles.
	lower := strings.ToLower(t)
	if lower == "opencode" || lower == "oc" {
		return ""
	}
	return t
}

func candidateDirectories(cwd string) []string {
	if cwd == "" {
		return nil
	}
	out := []string{cwd}
	if resolved, err := filepath.EvalSymlinks(cwd); err == nil && resolved != "" && resolved != cwd {
		out = append(out, resolved)
	}
	return out
}

func formatCost(cost float64) string {
	if cost <= 0 {
		return "$0.00"
	}
	if cost < 0.01 {
		return "<$0.01"
	}
	if cost < 10 {
		return fmt.Sprintf("$%.2f", cost)
	}
	if cost < 100 {
		return fmt.Sprintf("$%.1f", cost)
	}
	return fmt.Sprintf("$%.0f", cost)
}

func formatTokens(n int64) string {
	if n < 1000 {
		return strconv.FormatInt(n, 10)
	}
	if n < 10_000 {
		return fmt.Sprintf("%.1fk", float64(n)/1000)
	}
	if n < 1_000_000 {
		return fmt.Sprintf("%dk", n/1000)
	}
	return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
}

func formatUsageDetail(cost float64, inTok, outTok, reasonTok, cacheRead int64) string {
	var parts []string
	if cost > 0 {
		parts = append(parts, fmt.Sprintf("Cost: $%.4f", cost))
	}
	total := inTok + outTok + reasonTok
	if total > 0 || cacheRead > 0 {
		tokStr := fmt.Sprintf("Tokens: %s in / %s out", formatTokens(inTok), formatTokens(outTok))
		if reasonTok > 0 {
			tokStr += fmt.Sprintf(" / %s reasoning", formatTokens(reasonTok))
		}
		if cacheRead > 0 {
			tokStr += fmt.Sprintf(" (%s cached)", formatTokens(cacheRead))
		}
		parts = append(parts, tokStr)
	}
	return strings.Join(parts, " · ")
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func nextBackoff(cur, max time.Duration) time.Duration {
	next := cur * 2
	if next > max {
		return max
	}
	return next
}
