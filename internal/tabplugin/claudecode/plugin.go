// Package claudecode implements the built-in tab indicator plugin for tabs
// running the Claude Code CLI (`claude`).
//
// Unlike OpenCode, Claude Code exposes no local service API to query, but it
// appends a JSONL transcript per session under:
//
//	$CLAUDE_CONFIG_DIR/projects/<cwd with every non-alphanumeric char
//	encoded as '-'>/<session-id>.jsonl
//
// The plugin resolves each tab to the transcript of the session it runs and
// derives its indicator purely from the trailing window of that transcript.
// The entry shapes below (user, assistant, call-started, cost-state,
// custom-title, agent-name, last-prompt, mode, queue-operation) mirror what
// Claude Code 2.x actually writes; older versions without the bookkeeping
// entries still work, just with leaner tooltips.
package claudecode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"kitsune.com.br/terminal/internal/tabplugin"
)

const (
	pluginID            = "claudecode"
	defaultPollInterval = 3 * time.Second

	// tailReadBudget caps how many trailing bytes of a transcript are parsed
	// per poll. Transcripts grow without bound and a single api-request-blob
	// entry can exceed 1 MiB, but everything the indicator needs (state,
	// title, cost, mode) lives in the most recent turn, so only the tail
	// matters.
	tailReadBudget = 4 << 20 // 4 MiB

	// recentSessionWindow is the liveness window for claiming: only
	// transcripts modified this recently are claimable by a fresh tab.
	// Claude Code appends entries at least once per turn, so a file
	// modified this recently is very likely a live session; sticky claims
	// keep tabs bound beyond it while they sit idle between turns.
	recentSessionWindow = 90 * time.Second

	// maxSessionsPerDir caps how many transcripts per project directory are
	// considered binding candidates (the listing is newest-first).
	maxSessionsPerDir = 30

	// titleMatchCandidates limits how many candidates get their transcript
	// parsed for OSC-title matching, to bound per-poll work.
	titleMatchCandidates = 5

	// watchInterval is how often StartWatch stats tracked project
	// directories for transcript changes, giving near-instant indicator
	// refreshes between polls without filesystem-watch dependencies.
	watchInterval = 500 * time.Millisecond

	// tailCacheTTL prunes cached transcript parses untouched for this long.
	tailCacheTTL = 10 * time.Minute
)

// contentBlock is a message content block; only the fields used for state
// detection are decoded. tool_use blocks carry ID (and Name); tool_result
// blocks carry ToolUseID.
type contentBlock struct {
	Type      string `json:"type"`
	ID        string `json:"id"`
	Name      string `json:"name"`
	ToolUseID string `json:"tool_use_id"`
}

// message is the Anthropic-style message embedded in user/assistant entries.
type message struct {
	Role       string          `json:"role"`
	Model      string          `json:"model"`
	StopReason string          `json:"stop_reason"`
	Usage      *messageUsage   `json:"usage"`
	Content    json.RawMessage `json:"content"`
}

type messageUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
}

type modelUsage struct {
	InputTokens              int64   `json:"inputTokens"`
	OutputTokens             int64   `json:"outputTokens"`
	ThinkingTokens           int64   `json:"thinkingTokens"`
	CacheReadInputTokens     int64   `json:"cacheReadInputTokens"`
	CacheCreationInputTokens int64   `json:"cacheCreationInputTokens"`
	CostUSD                  float64 `json:"costUSD"`
}

// costState mirrors the cumulative cost-state transcript entries Claude Code
// writes at the end of each turn (and at session close).
type costState struct {
	TotalCostUSD      float64                `json:"totalCostUSD"`
	TotalLinesAdded   int64                  `json:"totalLinesAdded"`
	TotalLinesRemoved int64                  `json:"totalLinesRemoved"`
	TotalDurationMS   int64                  `json:"totalDuration"`
	ModelUsage        map[string]*modelUsage `json:"modelUsage"`
}

// transcriptEntry decodes one JSONL line; unknown entry types simply leave
// Type set and contribute nothing.
type transcriptEntry struct {
	Type        string   `json:"type"`
	Operation   string   `json:"operation"`   // queue-operation: enqueue/dequeue
	Mode        string   `json:"mode"`        // mode: normal/plan/...
	CustomTitle string   `json:"customTitle"` // custom-title
	AgentName   string   `json:"agentName"`   // agent-name
	LastPrompt  string   `json:"lastPrompt"`  // last-prompt
	ToolUseID   string   `json:"toolUseId"`   // call-started
	ToolName    string   `json:"name"`        // call-started
	Message     *message `json:"message"`
}

// sessionFile is a candidate transcript for binding.
type sessionFile struct {
	id      string // session UUID (filename without .jsonl)
	path    string
	modTime time.Time
}

// sessionTail is the distilled trailing state of one transcript.
type sessionTail struct {
	title string
	mode  string
	model string

	cost          *costState
	fallbackUsage messageUsage // summed assistant usage when no cost-state exists

	hasConversation      bool
	lastIsAssistant      bool // last conversation entry is an assistant entry
	lastAssistantToolUse bool // last assistant entry contains tool_use blocks
	lastAssistantStop    string
	lastToolUseIDs       []string
	lastToolUseName      string
	toolResultIDs        map[string]bool
	callStartedIDs       map[string]bool
	queuedPrompt         bool // an enqueue with no later dequeue/user/assistant entry
}

// Plugin provides live vertical tab indicators for tabs running Claude Code.
type Plugin struct {
	configDir string

	mu        sync.Mutex
	claims    map[string]string // sessionID -> tabID (see resolveSession)
	tailCache map[string]*tailCacheEntry
	tabDirs   map[string]string // tabID -> project dir (for StartWatch)
}

type tailCacheEntry struct {
	modTime  time.Time
	tail     *sessionTail
	lastUsed time.Time
}

// New creates the built-in Claude Code tab plugin using default config discovery.
func New() *Plugin {
	return NewWithConfigDir(DefaultConfigDir())
}

// NewWithConfigDir creates a Claude Code plugin pointing at a custom Claude
// config directory (for testing).
func NewWithConfigDir(configDir string) *Plugin {
	return &Plugin{
		configDir: configDir,
		claims:    make(map[string]string),
		tailCache: make(map[string]*tailCacheEntry),
		tabDirs:   make(map[string]string),
	}
}

// DefaultConfigDir returns $CLAUDE_CONFIG_DIR or ~/.claude.
func DefaultConfigDir() string {
	if dir := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")); dir != "" {
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".claude")
}

func (p *Plugin) ID() string { return pluginID }

func (p *Plugin) Info() tabplugin.PluginInfo {
	return tabplugin.PluginInfo{
		ID:       pluginID,
		Name:     "Claude Code",
		Source:   "builtin",
		Enabled:  true,
		Programs: []string{"claude"},
	}
}

func (p *Plugin) Match(tab tabplugin.TabContext) bool {
	prog := strings.ToLower(strings.TrimSpace(tab.Program))
	return prog == "claude"
}

func (p *Plugin) PollInterval() time.Duration {
	return defaultPollInterval
}

// Poll derives the indicator for a tab running Claude Code from the tail of
// its session transcript. Returning (nil, nil) clears the indicator.
func (p *Plugin) Poll(ctx context.Context, tab tabplugin.TabContext) (*tabplugin.TabIndicator, error) {
	_ = ctx // transcript reads are fast, bounded by tailReadBudget

	candidates, projectDir, found := p.sessionCandidates(tab.CWD)
	p.trackTabProjectDir(tab.TabID, projectDir)
	if !found {
		// Claude config/projects not present — fall back to default tab status.
		return nil, nil
	}

	resolved := p.resolveSession(tab, candidates)
	if resolved == nil {
		// Claude Code is running in this tab but no session transcript exists
		// yet (fresh instance on the prompt screen, or every candidate
		// session is claimed by another tab).
		return readyIndicator(), nil
	}

	tail := p.loadTail(*resolved)
	if tail == nil {
		return readyIndicator(), nil
	}
	return buildIndicator(tail), nil
}

// StartWatch polls the mtimes of transcripts in the project directories of
// tabs bound to this plugin, triggering near-instant refreshes whenever
// Claude Code appends entries, creates, or deletes a session file.
func (p *Plugin) StartWatch(ctx context.Context, triggerRefresh func()) error {
	ticker := time.NewTicker(watchInterval)
	defer ticker.Stop()

	fingerprints := make(map[string]map[string]int64)

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}

		dirs := p.trackedProjectDirs()
		dirSet := make(map[string]bool, len(dirs))
		changed := false
		for _, dir := range dirs {
			dirSet[dir] = true
			fp := fingerprintDir(dir)
			if !fingerprintsEqual(fp, fingerprints[dir]) {
				fingerprints[dir] = fp
				changed = true
			}
		}
		for dir := range fingerprints {
			if !dirSet[dir] {
				delete(fingerprints, dir)
			}
		}
		if changed {
			triggerRefresh()
		}
	}
}

// OnTabUnbind releases the tab's session claims and stops watching its
// project directory when it stops matching this plugin (command finished,
// tab closed, or rebound to another plugin).
func (p *Plugin) OnTabUnbind(tabID string) {
	p.mu.Lock()
	delete(p.tabDirs, tabID)
	for sid, owner := range p.claims {
		if owner == tabID {
			delete(p.claims, sid)
		}
	}
	p.mu.Unlock()
}

// sessionCandidates lists the transcripts of the tab's working directory
// (newest first). It tries the raw CWD's project directory and then the
// symlink-resolved one; `found` reports whether any project directory
// exists at all (i.e., Claude Code has been used from such a directory
// before), and projectDir is the directory to watch for changes.
func (p *Plugin) sessionCandidates(cwd string) (files []sessionFile, projectDir string, found bool) {
	if p.configDir == "" || cwd == "" {
		return nil, "", false
	}
	for _, dir := range p.candidateProjectDirs(cwd) {
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			continue
		}
		if projectDir == "" {
			projectDir = dir
		}
		listing := listSessionFiles(dir)
		if len(listing) > 0 {
			return listing, dir, true
		}
	}
	if projectDir == "" {
		return nil, "", false
	}
	return nil, projectDir, true
}

func (p *Plugin) candidateProjectDirs(cwd string) []string {
	projects := filepath.Join(p.configDir, "projects")
	out := []string{filepath.Join(projects, encodeProjectDirName(cwd))}
	if resolved, err := filepath.EvalSymlinks(cwd); err == nil && resolved != "" && resolved != cwd {
		out = append(out, filepath.Join(projects, encodeProjectDirName(resolved)))
	}
	return out
}

// encodeProjectDirName mirrors Claude Code's project directory naming: the
// absolute path with every non-alphanumeric character replaced by '-' (e.g.
// /Users/jane.doe/work/proj -> -Users-jane-doe-work-proj). Verified against
// Claude Code 2.1.358: '/', '.', '_', ' ', '~', '+' all encode to '-'.
func encodeProjectDirName(cwd string) string {
	var b strings.Builder
	b.Grow(len(cwd))
	for _, r := range cwd {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	return b.String()
}

func listSessionFiles(projectDir string) []sessionFile {
	entries, err := os.ReadDir(projectDir)
	if err != nil {
		return nil
	}
	files := make([]sessionFile, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".jsonl") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		files = append(files, sessionFile{
			id:      strings.TrimSuffix(entry.Name(), ".jsonl"),
			path:    filepath.Join(projectDir, entry.Name()),
			modTime: info.ModTime(),
		})
	}
	sort.SliceStable(files, func(i, j int) bool {
		if files[i].modTime.Equal(files[j].modTime) {
			return files[i].id < files[j].id
		}
		return files[i].modTime.After(files[j].modTime)
	})
	if len(files) > maxSessionsPerDir {
		files = files[:maxSessionsPerDir]
	}
	return files
}

// resolveSession maps a tab to the Claude Code session transcript it runs.
//
// Resolution ladder (first hit wins):
//  1. An explicit `--resume <id>`/`-r <id>` flag on the tab's command line.
//     Resuming may deliberately share a session also running in another tab,
//     so it bypasses claims entirely. If no transcript with that id exists
//     in the directory, fall through.
//  2. A `--continue`/`-c` flag: Claude Code resumes the newest session in
//     the directory, again bypassing claims (two `claude -c` tabs genuinely
//     share it).
//  3. An OSC 0/2 terminal-title match against the recent candidates' session
//     titles (exact, then prefix/contains) — the strongest evidence of which
//     session this TUI currently displays. Binds even when another tab holds
//     the claim, but only takes over the claim when it is free, so identical
//     titles never ping-pong a claim between tabs.
//  4. This tab's own surviving claim (sticky): keeps a tab bound to its
//     session even when newer sessions later appear in the directory. A
//     tab's Claude Code instance appends to one transcript for its whole
//     lifetime, so a claim stays correct until the command exits (which
//     unbinds) or the user /resumes a different session (self-corrected by
//     the title match above). Stickiness is what keeps a session bound
//     while its tab sits idle at the prompt for minutes between turns.
//  5. The best unclaimed *live* session — one whose transcript was modified
//     within recentSessionWindow, newest first — claimed for this tab.
//     Unlike OpenCode's API activity map, liveness here is file recency:
//     Claude Code appends entries at least once per turn, so live transcripts
//     are fresh. Claims partition a directory's sessions across the tabs
//     running there, and refusing stale transcripts means a fresh tab (which
//     has not created its session yet) shows "Ready" instead of binding —
//     and later stickily keeping — yesterday's session.
//  6. No unclaimed live session and nothing else matches: the tab has no
//     session of its own (fresh instance on the prompt screen, or every
//     candidate is claimed by another tab) — resolve to nil so the tab shows
//     "Ready" instead of another tab's session.
//
// Claims are released when the tab unbinds (OnTabUnbind) and when its
// session file disappears from the directory listing, so abandoned sessions
// do not stay reserved forever.
func (p *Plugin) resolveSession(tab tabplugin.TabContext, files []sessionFile) *sessionFile {
	// 1. Explicit --resume / -r flag in command line.
	if id := extractResumeID(tab.Command); id != "" {
		for i := range files {
			if files[i].id == id {
				return &files[i]
			}
		}
	}

	// 2. --continue / -c resumes the newest session in the directory.
	if hasContinueFlag(tab.Command) && len(files) > 0 {
		return &files[0]
	}

	// 3. OSC terminal-title match against recent candidates.
	if title := normalizeClaudeTitle(tab.TerminalTitle); title != "" {
		limit := len(files)
		if limit > titleMatchCandidates {
			limit = titleMatchCandidates
		}
		for pass := 0; pass < 2; pass++ {
			for i := 0; i < limit; i++ {
				tail := p.loadTail(files[i])
				if tail == nil || strings.TrimSpace(tail.title) == "" {
					continue
				}
				if sessionTitleMatches(tail.title, title, pass == 0) {
					p.switchClaim(files[i].id, tab.TabID)
					return &files[i]
				}
			}
		}
	}

	// 4. Sticky claim: stay bound to the session this tab already owns.
	if sticky := p.reconcileClaims(tab.TabID, files); sticky != nil {
		return sticky
	}

	// 5. Claim the best unclaimed live session in this directory (the
	// listing is newest-first).
	if s := p.claimBestUnclaimed(files, tab.TabID); s != nil {
		return s
	}

	// 6. No unclaimed live session and no title match.
	return nil
}

// switchClaim atomically releases every claim held by tabID and claims
// sessionID in its place, unless another tab holds it. Returns false when the
// session is claimed elsewhere; the caller may still display it — it just may
// not own the fallback slot.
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

// reconcileClaims releases this tab's claims whose sessions no longer appear
// among the directory candidates (deleted) and returns the tab's surviving
// claimed session for sticky binding, if any.
func (p *Plugin) reconcileClaims(tabID string, files []sessionFile) *sessionFile {
	p.mu.Lock()
	defer p.mu.Unlock()

	present := make(map[string]bool, len(files))
	for i := range files {
		present[files[i].id] = true
	}

	var sticky *sessionFile
	for sid, owner := range p.claims {
		if owner != tabID {
			continue
		}
		if !present[sid] {
			delete(p.claims, sid)
			continue
		}
		for i := range files {
			if files[i].id == sid {
				sticky = &files[i]
			}
		}
	}
	return sticky
}

// claimBestUnclaimed claims the best unclaimed live candidate for tabID —
// the newest transcript modified within recentSessionWindow — and returns
// it, or nil when every live candidate is claimed by another tab (stale
// transcripts are never claimed; a fresh tab shows "Ready" instead of
// binding yesterday's session).
func (p *Plugin) claimBestUnclaimed(files []sessionFile, tabID string) *sessionFile {
	p.mu.Lock()
	defer p.mu.Unlock()

	for i := range files {
		if time.Since(files[i].modTime) >= recentSessionWindow {
			continue // stale; only live sessions are claimable
		}
		owner, ok := p.claims[files[i].id]
		if ok && owner != tabID {
			continue
		}
		s := files[i]
		p.claims[s.id] = tabID
		return &s
	}
	return nil
}

// loadTail returns the parsed tail of a transcript, caching by path+mtime
// so repeated polls and the title-match pass do not re-read unchanged files.
func (p *Plugin) loadTail(file sessionFile) *sessionTail {
	now := time.Now()
	p.mu.Lock()
	if entry, ok := p.tailCache[file.path]; ok &&
		entry.modTime.Equal(file.modTime) {
		entry.lastUsed = now
		tail := entry.tail
		p.mu.Unlock()
		return tail
	}
	p.mu.Unlock()

	tail, err := parseTranscriptTail(file.path)
	if err != nil {
		return nil
	}

	p.mu.Lock()
	if len(p.tailCache) > 2*maxSessionsPerDir {
		for path, entry := range p.tailCache {
			if now.Sub(entry.lastUsed) > tailCacheTTL {
				delete(p.tailCache, path)
			}
		}
	}
	p.tailCache[file.path] = &tailCacheEntry{
		modTime:  file.modTime,
		tail:     tail,
		lastUsed: now,
	}
	p.mu.Unlock()
	return tail
}

func (p *Plugin) trackTabProjectDir(tabID, dir string) {
	if tabID == "" || dir == "" {
		return
	}
	p.mu.Lock()
	p.tabDirs[tabID] = dir
	p.mu.Unlock()
}

func (p *Plugin) trackedProjectDirs() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	dirs := make([]string, 0, len(p.tabDirs))
	for _, dir := range p.tabDirs {
		dirs = append(dirs, dir)
	}
	return dirs
}

// parseTranscriptTail reads the trailing tailReadBudget bytes of a transcript
// and walks the lines backwards, keeping the newest occurrence of everything
// the indicator needs and stopping as soon as the mandatory set (last user
// entry, last assistant entry, cost-state, title, mode) is complete. Older
// bulk (api-request-blob context dumps in particular) is skipped.
func parseTranscriptTail(path string) (*sessionTail, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	size := info.Size()
	if size == 0 {
		return &sessionTail{}, nil
	}

	window := size
	if window > tailReadBudget {
		window = tailReadBudget
	}
	buf := make([]byte, window)
	if _, err := f.ReadAt(buf, size-window); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}

	t := &sessionTail{
		toolResultIDs:  make(map[string]bool),
		callStartedIDs: make(map[string]bool),
	}

	var (
		seenUser, seenAssistant, seenCost, seenMode bool
		customTitle, agentName, lastPrompt          string
		lastUserIdx, lastAssistantIdx, lastQueueIdx = -1, -1, -1
		lastQueueOp                                 string
	)

	lines := strings.Split(string(buf), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		var e transcriptEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			continue // partial line at window start, or non-JSON noise
		}
		blocks := decodeContent(e.Message)

		switch e.Type {
		case "user":
			for _, b := range blocks {
				if b.Type == "tool_result" && b.ToolUseID != "" {
					t.toolResultIDs[b.ToolUseID] = true
				}
			}
			if !seenUser {
				seenUser = true
				lastUserIdx = i
			}
		case "assistant":
			if !seenAssistant {
				seenAssistant = true
				lastAssistantIdx = i
				t.hasConversation = true
				if e.Message != nil {
					t.model = e.Message.Model
					t.lastAssistantStop = e.Message.StopReason
				}
				var ids []string
				for _, b := range blocks {
					if b.Type == "tool_use" {
						t.lastAssistantToolUse = true
						if b.ID != "" {
							ids = append(ids, b.ID)
						}
						if b.Name != "" {
							t.lastToolUseName = b.Name
						}
					}
				}
				t.lastToolUseIDs = ids
			}
			if !seenCost && e.Message != nil && e.Message.Usage != nil {
				t.fallbackUsage.InputTokens += e.Message.Usage.InputTokens
				t.fallbackUsage.OutputTokens += e.Message.Usage.OutputTokens
				t.fallbackUsage.CacheCreationInputTokens += e.Message.Usage.CacheCreationInputTokens
				t.fallbackUsage.CacheReadInputTokens += e.Message.Usage.CacheReadInputTokens
			}
		case "cost-state":
			var cs costState
			if !seenCost && json.Unmarshal([]byte(line), &cs) == nil {
				seenCost = true
				t.cost = &cs
			}
		case "custom-title":
			if customTitle == "" {
				customTitle = strings.TrimSpace(e.CustomTitle)
			}
		case "agent-name":
			if agentName == "" {
				agentName = strings.TrimSpace(e.AgentName)
			}
		case "last-prompt":
			if lastPrompt == "" {
				lastPrompt = strings.TrimSpace(e.LastPrompt)
			}
		case "mode":
			if !seenMode {
				seenMode = true
				t.mode = e.Mode
			}
		case "call-started":
			if e.ToolUseID != "" {
				t.callStartedIDs[e.ToolUseID] = true
			}
		case "queue-operation":
			if lastQueueIdx < 0 {
				lastQueueIdx = i
				lastQueueOp = e.Operation
			}
		}

		if seenUser && seenAssistant && seenCost && seenMode &&
			(customTitle != "" || agentName != "" || lastPrompt != "") {
			break
		}
	}

	t.hasConversation = seenUser || seenAssistant
	// Whichever conversation entry has the highest line index is the last
	// one in file order and decides the state.
	t.lastIsAssistant = lastAssistantIdx > lastUserIdx
	switch {
	case customTitle != "":
		t.title = truncateTitle(customTitle)
	case agentName != "":
		t.title = truncateTitle(agentName)
	case lastPrompt != "":
		t.title = truncateTitle(lastPrompt)
	}

	// A prompt enqueued but not yet dequeued (typed while a turn is still
	// finishing) upgrades an idle-looking state to working.
	t.queuedPrompt = lastQueueOp == "enqueue" &&
		lastQueueIdx > lastUserIdx && lastQueueIdx > lastAssistantIdx

	return t, nil
}

// decodeContent parses a message content field, which is either a plain
// string (a user prompt) or a list of content blocks.
func decodeContent(m *message) []contentBlock {
	if m == nil || len(m.Content) == 0 {
		return nil
	}
	var s string
	if err := json.Unmarshal(m.Content, &s); err == nil {
		return nil
	}
	var list []contentBlock
	if err := json.Unmarshal(m.Content, &list); err == nil {
		return list
	}
	return nil
}

func truncateTitle(s string) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) > 80 {
		return string(r[:80]) + "…"
	}
	return s
}

// readyIndicator is the neutral state for a matched tab without a session.
func readyIndicator() *tabplugin.TabIndicator {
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
		Tooltip:   "Claude Code — Ready",
		UpdatedAt: time.Now().UnixMilli(),
	}
}

func buildIndicator(tail *sessionTail) *tabplugin.TabIndicator {
	state, summary, statusBadge := tail.deriveState()

	badges := []tabplugin.IndicatorBadge{statusBadge}
	badges = append(badges, tail.extraBadges()...)

	collapsedBadge := ""
	if state == tabplugin.IndicatorStateAttention {
		collapsedBadge = "!"
	}

	var tipLines []string
	header := "Claude Code"
	if tail.title != "" {
		header += " — " + tail.title
	}
	tipLines = append(tipLines, header)
	tipLines = append(tipLines, "Status: "+summary)
	if tail.model != "" {
		tipLines = append(tipLines, "Model: "+tail.model)
	}
	if lines := tail.linesSummary(); lines != "" {
		tipLines = append(tipLines, lines)
	}
	if usage := tail.usageDetail(); usage != "" {
		tipLines = append(tipLines, usage)
	}

	return &tabplugin.TabIndicator{
		PluginID:       pluginID,
		State:          state,
		Summary:        summary,
		Badges:         badges,
		CollapsedBadge: collapsedBadge,
		Tooltip:        strings.Join(tipLines, "\n"),
		UpdatedAt:      time.Now().UnixMilli(),
	}
}

// deriveState classifies the session from the tail:
//
//   - Attention ("Approval needed"): the last assistant entry requests tool
//     calls whose ids appear in neither a call-started entry (execution
//     began) nor a tool_result entry (execution finished). That gap is the
//     permission-prompt window — a tool call written to the transcript but
//     not yet executed. There is a sub-second race between the tool_use
//     flush and the call-started flush which can briefly show this state;
//     the next poll self-corrects.
//   - Working ("Running <tool>"): the last tool call has started executing.
//   - Working ("Thinking"): a prompt or tool result was recorded with no
//     response yet, all tool calls finished and the next response is being
//     generated, or the response ended requesting more tool calls whose
//     entries have not flushed yet.
//   - Idle: the last assistant entry finished the turn — end_turn, or the
//     synthetic stop_sequence/max_tokens/refusal entries Claude Code writes
//     for API and auth failures. A prompt enqueued but not yet dequeued
//     upgrades this to Working ("Queued");
//     while a turn is still running, the more specific running/thinking
//     summary is kept.
func (t *sessionTail) deriveState() (tabplugin.IndicatorState, string, tabplugin.IndicatorBadge) {
	if !t.hasConversation && !t.queuedPrompt {
		return tabplugin.IndicatorStateIdle, "Ready",
			statusBadge("sparkles", "Ready", tabplugin.BadgeToneNeutral, "")
	}

	state, summary, badge := t.conversationState()
	if state == tabplugin.IndicatorStateIdle && t.queuedPrompt {
		return tabplugin.IndicatorStateWorking, "Queued",
			statusBadge("clock", "Queued", tabplugin.BadgeToneAccent,
				"Prompt queued, waiting to be picked up")
	}
	return state, summary, badge
}

func (t *sessionTail) conversationState() (tabplugin.IndicatorState, string, tabplugin.IndicatorBadge) {
	if !t.lastIsAssistant {
		// Last conversation entry is a user message (prompt or tool result):
		// Claude Code is generating the response.
		return tabplugin.IndicatorStateWorking, "Thinking",
			statusBadge("activity", "Thinking", tabplugin.BadgeToneAccent, "")
	}

	if t.lastAssistantToolUse {
		anyRunning, anyPending := false, false
		for _, id := range t.lastToolUseIDs {
			switch {
			case t.toolResultIDs[id]:
				// finished
			case t.callStartedIDs[id]:
				anyRunning = true
			default:
				anyPending = true
			}
		}
		switch {
		case anyPending:
			return tabplugin.IndicatorStateAttention, "Approval needed",
				statusBadge("alert", "Approval", tabplugin.BadgeToneWarning,
					"A tool call is waiting for approval")
		case anyRunning:
			tool := t.lastToolUseName
			if tool == "" {
				tool = "tool"
			}
			summary := "Running " + tool
			return tabplugin.IndicatorStateWorking, summary,
				statusBadge("activity", summary, tabplugin.BadgeToneAccent,
					"Tool in progress: "+tool)
		default:
			return tabplugin.IndicatorStateWorking, "Thinking",
				statusBadge("activity", "Thinking", tabplugin.BadgeToneAccent, "")
		}
	}

	if t.lastAssistantStop == "tool_use" {
		// stop_reason tool_use without a tool_use block in this entry: the
		// companion tool_use entry has not flushed yet.
		return tabplugin.IndicatorStateWorking, "Thinking",
			statusBadge("activity", "Thinking", tabplugin.BadgeToneAccent, "")
	}
	// Every other stop reason is terminal for the turn: end_turn normally,
	// but also stop_sequence/max_tokens/refusal — including Claude Code's
	// synthetic assistant entries for API/auth failures (model
	// "<synthetic>"), which must not show as perpetually working.
	return tabplugin.IndicatorStateIdle, "Idle",
		statusBadge("check", "Idle", tabplugin.BadgeToneSuccess, "")
}

func statusBadge(icon, label string, tone tabplugin.BadgeTone, tooltip string) tabplugin.IndicatorBadge {
	return tabplugin.IndicatorBadge{
		ID:      "status",
		Icon:    icon,
		Label:   label,
		Tone:    tone,
		Tooltip: tooltip,
	}
}

// usageTotals returns the session's cost and token totals, preferring the
// authoritative cost-state entry and falling back to summing per-response
// usage from the parsed window (accurate for sessions whose first turn is
// still running, before any cost-state exists).
func (t *sessionTail) usageTotals() (cost float64, inTok, outTok, thinkingTok, cacheRead int64) {
	if t.cost != nil {
		for _, mu := range t.cost.ModelUsage {
			inTok += mu.InputTokens
			outTok += mu.OutputTokens
			thinkingTok += mu.ThinkingTokens
			cacheRead += mu.CacheReadInputTokens
		}
		return t.cost.TotalCostUSD, inTok, outTok, thinkingTok, cacheRead
	}
	return 0,
		t.fallbackUsage.InputTokens,
		t.fallbackUsage.OutputTokens,
		0,
		t.fallbackUsage.CacheReadInputTokens
}

func (t *sessionTail) usageDetail() string {
	cost, inTok, outTok, thinkingTok, cacheRead := t.usageTotals()
	var parts []string
	if cost > 0 {
		parts = append(parts, fmt.Sprintf("Cost: $%.4f", cost))
	}
	if inTok+outTok+thinkingTok > 0 || cacheRead > 0 {
		tok := fmt.Sprintf("Tokens: %s in / %s out", tabplugin.FormatTokens(inTok), tabplugin.FormatTokens(outTok))
		if thinkingTok > 0 {
			tok += fmt.Sprintf(" / %s thinking", tabplugin.FormatTokens(thinkingTok))
		}
		if cacheRead > 0 {
			tok += fmt.Sprintf(" (%s cached)", tabplugin.FormatTokens(cacheRead))
		}
		parts = append(parts, tok)
	}
	return strings.Join(parts, " · ")
}

func (t *sessionTail) linesSummary() string {
	if t.cost == nil || (t.cost.TotalLinesAdded == 0 && t.cost.TotalLinesRemoved == 0) {
		return ""
	}
	return fmt.Sprintf("Lines: +%d added / −%d removed", t.cost.TotalLinesAdded, t.cost.TotalLinesRemoved)
}

// usageBadge returns the cost/tokens badge for the indicator.
func (t *sessionTail) usageBadge() (tabplugin.IndicatorBadge, bool) {
	cost, inTok, outTok, thinkingTok, cacheRead := t.usageTotals()
	detail := t.usageDetail()
	if detail == "" {
		return tabplugin.IndicatorBadge{}, false
	}
	if cost > 0 {
		return tabplugin.IndicatorBadge{
			ID:      "usage",
			Icon:    "coins",
			Label:   tabplugin.FormatCost(cost),
			Tone:    tabplugin.BadgeToneNeutral,
			Tooltip: detail,
		}, true
	}
	total := inTok + outTok + thinkingTok
	if total > 0 || cacheRead > 0 {
		return tabplugin.IndicatorBadge{
			ID:      "usage",
			Icon:    "gauge",
			Label:   tabplugin.FormatTokens(total),
			Tone:    tabplugin.BadgeToneNeutral,
			Tooltip: detail,
		}, true
	}
	return tabplugin.IndicatorBadge{}, false
}

// extraBadges returns the plan-mode and usage badges.
func (t *sessionTail) extraBadges() []tabplugin.IndicatorBadge {
	var badges []tabplugin.IndicatorBadge
	if t.mode == "plan" {
		badges = append(badges, tabplugin.IndicatorBadge{
			ID:      "plan",
			Icon:    "clock",
			Label:   "Plan",
			Tone:    tabplugin.BadgeToneInfo,
			Tooltip: "Plan mode — edits are held back for review",
		})
	}
	if usage, ok := t.usageBadge(); ok {
		badges = append(badges, usage)
	}
	return badges
}

// extractResumeID pulls `--resume <id>` / `--resume=<id>` / `-r <id>` /
// `-r=<id>` from a claude command line. A following token that looks like
// another flag (bare `--resume` opens an interactive picker) yields "".
func extractResumeID(command string) string {
	fields := strings.Fields(command)
	for i := 0; i < len(fields); i++ {
		tok := fields[i]
		if (tok == "--resume" || tok == "-r") && i+1 < len(fields) {
			next := strings.Trim(fields[i+1], `"'`)
			if strings.HasPrefix(next, "-") {
				return ""
			}
			return next
		}
		if strings.HasPrefix(tok, "--resume=") {
			return strings.Trim(strings.TrimPrefix(tok, "--resume="), `"'`)
		}
		if strings.HasPrefix(tok, "-r=") {
			return strings.Trim(strings.TrimPrefix(tok, "-r="), `"'`)
		}
	}
	return ""
}

// hasContinueFlag reports whether the command continues the newest session
// (`--continue` / `-c`), which may legitimately share a session another tab
// is running.
func hasContinueFlag(command string) bool {
	for _, tok := range strings.Fields(command) {
		switch tok {
		case "--continue", "-c", "--continue=true":
			return true
		}
	}
	return false
}

// normalizeClaudeTitle strips Claude Code's decorations from an OSC 0/2
// terminal title and returns the session title it refers to, or "" for
// generic non-session titles.
func normalizeClaudeTitle(raw string) string {
	t := strings.TrimSpace(raw)
	if t == "" {
		return ""
	}
	for _, prefix := range []string{"✳ ", "✳", "✽ ", "✻ ", "✶ ", "Claude | ", "Claude - ", "claude | ", "claude - ", "Claude Code | ", "Claude Code - "} {
		if strings.HasPrefix(t, prefix) {
			t = strings.TrimSpace(strings.TrimPrefix(t, prefix))
			break
		}
	}
	lower := strings.ToLower(strings.TrimSpace(t))
	switch lower {
	case "", "claude", "claude code", "@anthropic-ai/claude-code", "claude code · plan", "claude · plan":
		return ""
	}
	return t
}

// sessionTitleMatches compares a session title with a normalized terminal
// title: exact (case-insensitive) on the first pass, then prefix in either
// direction (the terminal title may be truncated).
func sessionTitleMatches(sessionTitle, terminalTitle string, exact bool) bool {
	st := strings.TrimSpace(sessionTitle)
	if st == "" || terminalTitle == "" {
		return false
	}
	if exact {
		return strings.EqualFold(st, terminalTitle)
	}
	ls := strings.ToLower(st)
	lt := strings.ToLower(terminalTitle)
	return strings.HasPrefix(ls, lt) || strings.HasPrefix(lt, ls)
}

// fingerprintDir maps transcript file names to mtimes in a project directory.
func fingerprintDir(dir string) map[string]int64 {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	fp := make(map[string]int64, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".jsonl") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		fp[entry.Name()] = info.ModTime().UnixNano()
	}
	return fp
}

func fingerprintsEqual(a, b map[string]int64) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}
