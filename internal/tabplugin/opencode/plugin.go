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
	var envelope struct {
		Type       string          `json:"type"`
		Properties json.RawMessage `json:"properties"`
		Payload    struct {
			Type       string          `json:"type"`
			Properties json.RawMessage `json:"properties"`
		} `json:"payload"`
	}
	if err := json.Unmarshal([]byte(payload), &envelope); err != nil {
		return
	}
	evType := envelope.Type
	props := envelope.Properties
	if evType == "" && envelope.Payload.Type != "" {
		evType = envelope.Payload.Type
		props = envelope.Payload.Properties
	}

	// session.created / session.renamed need no claim handling here: the
	// triggerRefresh call below makes every matched tab poll immediately, and
	// the resolveSession ladder sorts new sessions out (claims partition
	// them across tabs; generated titles re-point bindings via switchClaim
	// within seconds). Pre-claiming on creation was considered and rejected:
	// nothing in the event identifies which TUI created the session, so
	// attribution would be a guess that mis-binds in exactly the
	// simultaneous-creation cases it was meant to fix — for a root session
	// created while another tab in the directory is still on the landing
	// screen, the event cannot say whose it is, and the ladder's
	// active/newest fallback plus title self-correction already covers it.
	switch evType {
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
//  3. An OSC 0/2 terminal-title match (exact, then prefix/contains) — the
//     strongest evidence of which session this TUI currently displays. Binds
//     even when another tab holds the claim (two tabs can genuinely run the
//     same session, e.g. via `opencode continue`), but only takes over the
//     claim when it is free, so identical titles never ping-pong a claim
//     between tabs.
//  4. This tab's own surviving claim (sticky): keeps a tab bound to its
//     session even when newer sessions later appear in the directory.
//  5. The best unclaimed candidate — active first, otherwise the newest —
//     claimed for this tab. Claims partition a directory's sessions across
//     the tabs running there, so two tabs never mirror the same session by
//     accident.
//  6. Every candidate is claimed by another tab and nothing matches: the tab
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

	// 3. Match OSC 0/2 terminal title against session titles.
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

	// 4. Sticky claim: stay bound to the session this tab already owns.
	if sticky != nil {
		return sticky, matchedDir, nil
	}

	// 5. Claim the best unclaimed session in this directory (active first,
	// otherwise the newest; the API returns newest first).
	if s := p.claimBestUnclaimed(roots, activeMap, tab.TabID); s != nil {
		return s, matchedDir, nil
	}

	// 6. Every candidate is claimed by another tab and no title match: this
	// tab has no session of its own.
	return nil, tab.CWD, nil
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
			if t == "" {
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
