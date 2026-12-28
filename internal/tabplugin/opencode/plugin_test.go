package opencode_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"kitsune.com.br/terminal/internal/tabplugin"
	"kitsune.com.br/terminal/internal/tabplugin/opencode"
)

type mockOpenCodeState struct {
	mu          sync.Mutex
	active      map[string]string // sessionID -> "running"
	sessions    []map[string]any
	permissions []map[string]any
	forms       []map[string]any
	sseEvents   chan string
}

func startMockOpenCodeServer(t *testing.T, password string, st *mockOpenCodeState) (*httptest.Server, string) {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if password != "" && (!ok || user != "opencode" || pass != password) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}

		switch r.URL.Path {
		case "/api/session/active":
			st.mu.Lock()
			data := make(map[string]map[string]string, len(st.active))
			for id, typ := range st.active {
				data[id] = map[string]string{"type": typ}
			}
			st.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"data": data})

		case "/api/session":
			dir := r.URL.Query().Get("directory")
			parentID := r.URL.Query().Get("parentID")
			st.mu.Lock()
			out := make([]map[string]any, 0)
			for _, s := range st.sessions {
				if parentID != "" {
					if pid, _ := s["parentID"].(string); pid == parentID {
						out = append(out, s)
					}
					continue
				}
				if dir != "" {
					loc, _ := s["location"].(map[string]any)
					if d, _ := loc["directory"].(string); d == dir {
						out = append(out, s)
					}
					continue
				}
				out = append(out, s)
			}
			st.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"data": out})

		case "/api/permission/request":
			st.mu.Lock()
			perms := append([]map[string]any(nil), st.permissions...)
			st.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"data": perms})

		case "/api/form":
			st.mu.Lock()
			forms := append([]map[string]any(nil), st.forms...)
			st.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"data": forms})

		case "/api/event":
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, ok := w.(http.Flusher)
			if !ok {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			flusher.Flush()
			for {
				select {
				case <-r.Context().Done():
					return
				case msg := <-st.sseEvents:
					_, _ = fmt.Fprintf(w, "data: %s\n\n", msg)
					flusher.Flush()
				}
			}

		default:
			if strings.HasPrefix(r.URL.Path, "/api/session/") {
				id := strings.TrimPrefix(r.URL.Path, "/api/session/")
				st.mu.Lock()
				for _, s := range st.sessions {
					if s["id"] == id {
						st.mu.Unlock()
						_ = json.NewEncoder(w).Encode(map[string]any{"data": s})
						return
					}
				}
				st.mu.Unlock()
			}
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	svcPath := filepath.Join(t.TempDir(), "service.json")
	cfgBytes, _ := json.Marshal(map[string]any{
		"url":      srv.URL,
		"password": password,
	})
	if err := os.WriteFile(svcPath, cfgBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	return srv, svcPath
}

func TestOpenCodePluginWorkingSubagentsAndCost(t *testing.T) {
	st := &mockOpenCodeState{
		active: map[string]string{
			"ses_root": "running",
			"ses_sub1": "running",
			"ses_sub2": "running",
		},
		sessions: []map[string]any{
			{
				"id":    "ses_root",
				"title": "Build plugin architecture",
				"agent": "build",
				"model": map[string]any{"id": "gemini-4-neon"},
				"cost":  0.30,
				"tokens": map[string]any{
					"input":     50000,
					"output":    2000,
					"reasoning": 500,
					"cache":     map[string]any{"read": 100000},
				},
				"location": map[string]any{"directory": "/work/proj"},
			},
			{
				"id":       "ses_sub1",
				"parentID": "ses_root",
				"title":    "Explore codebase",
				"agent":    "explore",
				"cost":     0.05,
				"tokens":   map[string]any{"input": 10000, "output": 500},
				"location": map[string]any{"directory": "/work/proj"},
			},
			{
				"id":       "ses_sub2",
				"parentID": "ses_root",
				"title":    "Run audit",
				"agent":    "general",
				"cost":     0.07,
				"tokens":   map[string]any{"input": 5000, "output": 300},
				"location": map[string]any{"directory": "/work/proj"},
			},
			{
				"id":       "ses_sub_done",
				"parentID": "ses_root",
				"title":    "Finished child",
				"cost":     0.02,
				"location": map[string]any{"directory": "/work/proj"},
			},
		},
		sseEvents: make(chan string, 8),
	}

	_, svcPath := startMockOpenCodeServer(t, "secret-token", st)
	plug := opencode.NewWithServicePath(svcPath)

	if !plug.Match(tabplugin.TabContext{Program: "opencode"}) {
		t.Fatal("expected opencode plugin to match program 'opencode'")
	}

	ind, err := plug.Poll(context.Background(), tabplugin.TabContext{
		TabID:   "t1",
		Program: "opencode",
		Command: "opencode",
		CWD:     "/work/proj",
	})
	if err != nil {
		t.Fatalf("Poll error: %v", err)
	}
	if ind == nil {
		t.Fatal("expected non-nil indicator")
	}
	if ind.State != tabplugin.IndicatorStateWorking {
		t.Fatalf("state=%q, want working", ind.State)
	}
	if ind.CollapsedBadge != "2" {
		t.Fatalf("collapsedBadge=%q, want '2'", ind.CollapsedBadge)
	}
	if len(ind.Badges) != 3 {
		t.Fatalf("expected 3 badges (status, subagents, usage), got %+v", ind.Badges)
	}
	if ind.Badges[0].Label != "Working" || ind.Badges[1].Label != "2 sub" || ind.Badges[2].Label != "$0.44" {
		t.Fatalf("unexpected badges: %+v", ind.Badges)
	}
}

// boundSession reports whether the indicator is bound to the session with the
// given title. With a dynamic tab title the session name surfaces as
// SuggestedTitle; with a custom tab title it stays in the tooltip's
// "Session:" line.
func boundSession(ind *tabplugin.TabIndicator, title string) bool {
	return ind.SuggestedTitle == title ||
		strings.Contains(ind.Tooltip, "Session: "+title)
}

func TestOpenCodePluginAttentionAndTitleCorrelation(t *testing.T) {
	st := &mockOpenCodeState{
		active: map[string]string{
			"ses_a": "running",
			"ses_b": "running",
		},
		sessions: []map[string]any{
			{
				"id":       "ses_a",
				"title":    "Refactor backend",
				"cost":     0.12,
				"location": map[string]any{"directory": "/work/shared"},
			},
			{
				"id":       "ses_b",
				"title":    "Design sidebar UI",
				"cost":     0.08,
				"location": map[string]any{"directory": "/work/shared"},
			},
		},
		permissions: []map[string]any{
			{
				"id":        "perm_1",
				"sessionID": "ses_b",
				"action":    "shell",
				"message":   "Run command",
			},
		},
		sseEvents: make(chan string, 8),
	}

	_, svcPath := startMockOpenCodeServer(t, "secret", st)
	plug := opencode.NewWithServicePath(svcPath)

	// Tab with OSC title "OC | Design sidebar UI" should correlate to ses_b (which needs permission).
	indB, err := plug.Poll(context.Background(), tabplugin.TabContext{
		TabID:         "tab-b",
		Program:       "opencode",
		Command:       "opencode",
		CWD:           "/work/shared",
		TerminalTitle: "OC | Design sidebar UI",
	})
	if err != nil {
		t.Fatalf("Poll tab-b: %v", err)
	}
	if indB.State != tabplugin.IndicatorStateAttention || indB.CollapsedBadge != "!" {
		t.Fatalf("expected attention state + '!' badge for ses_b, got %+v", indB)
	}
	if indB.Badges[0].Label != "Permission" {
		t.Fatalf("expected Permission badge, got %+v", indB.Badges[0])
	}

	// Tab with OSC title "OC | Refactor backend" should correlate to ses_a (working, no pending permission).
	indA, err := plug.Poll(context.Background(), tabplugin.TabContext{
		TabID:         "tab-a",
		Program:       "opencode",
		Command:       "opencode",
		CWD:           "/work/shared",
		TerminalTitle: "OC | Refactor backend",
	})
	if err != nil {
		t.Fatalf("Poll tab-a: %v", err)
	}
	if indA.State != tabplugin.IndicatorStateWorking {
		t.Fatalf("expected working state for ses_a, got %+v", indA)
	}

	// Explicit --session flag correlates directly even without matching title or cwd.
	indFlag, err := plug.Poll(context.Background(), tabplugin.TabContext{
		TabID:   "tab-flag",
		Program: "opencode",
		Command: "opencode --session ses_b",
		CWD:     "/some/other/dir",
	})
	if err != nil {
		t.Fatalf("Poll tab-flag: %v", err)
	}
	if indFlag.State != tabplugin.IndicatorStateAttention {
		t.Fatalf("expected attention state via --session flag for ses_b, got %+v", indFlag)
	}
}

func TestOpenCodePluginSSEWatchAndRetryState(t *testing.T) {
	st := &mockOpenCodeState{
		active: map[string]string{
			"ses_retry": "running",
		},
		sessions: []map[string]any{
			{
				"id":       "ses_retry",
				"title":    "Retry test",
				"location": map[string]any{"directory": "/work/r"},
			},
		},
		sseEvents: make(chan string, 8),
	}

	_, svcPath := startMockOpenCodeServer(t, "pw", st)
	plug := opencode.NewWithServicePath(svcPath)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	triggered := make(chan struct{}, 4)
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		_ = plug.StartWatch(ctx, func() {
			select {
			case triggered <- struct{}{}:
			default:
			}
		})
	}()

	// Send a retry event over SSE.
	st.sseEvents <- `{"type":"session.retry.scheduled","properties":{"sessionID":"ses_retry"}}`

	select {
	case <-triggered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for SSE watch trigger")
	}

	ind, err := plug.Poll(context.Background(), tabplugin.TabContext{
		TabID:   "t-r",
		Program: "opencode",
		CWD:     "/work/r",
	})
	if err != nil {
		t.Fatalf("Poll: %v", err)
	}
	if ind.State != tabplugin.IndicatorStateWarning || ind.Summary != "Retrying" {
		t.Fatalf("expected Retrying warning state, got %+v", ind)
	}

	cancel()
	select {
	case <-watchDone:
	case <-time.After(2 * time.Second):
		t.Fatal("StartWatch did not exit after context cancel")
	}
}

func TestOpenCodePluginMissingServiceGraceful(t *testing.T) {
	plug := opencode.NewWithServicePath(filepath.Join(t.TempDir(), "does-not-exist.json"))
	ind, err := plug.Poll(context.Background(), tabplugin.TabContext{
		TabID:   "t1",
		Program: "opencode",
		CWD:     "/tmp",
	})
	if err != nil || ind != nil {
		t.Fatalf("expected (nil, nil) when service.json missing, got (%+v, %v)", ind, err)
	}
}

// Two tabs running OpenCode in the same directory with no distinguishing
// terminal title must not mirror the same session: the first claims it and
// the second (fresh instance, no free session) reports "Ready" instead of
// displaying the first tab's session.
func TestOpenCodePluginClaimExclusionTwoTabsSameDir(t *testing.T) {
	st := &mockOpenCodeState{
		active: map[string]string{"ses_a": "running"},
		sessions: []map[string]any{
			{
				"id":       "ses_a",
				"title":    "Only session",
				"location": map[string]any{"directory": "/work/x"},
			},
		},
		sseEvents: make(chan string, 8),
	}
	_, svcPath := startMockOpenCodeServer(t, "pw", st)
	plug := opencode.NewWithServicePath(svcPath)

	indA, err := plug.Poll(context.Background(), tabplugin.TabContext{
		TabID: "tab-a", Program: "opencode", Command: "opencode", CWD: "/work/x",
	})
	if err != nil {
		t.Fatalf("Poll tab-a: %v", err)
	}
	if indA.State != tabplugin.IndicatorStateWorking {
		t.Fatalf("expected tab-a to bind the session (working), got %+v", indA)
	}

	indB, err := plug.Poll(context.Background(), tabplugin.TabContext{
		TabID: "tab-b", Program: "opencode", Command: "opencode", CWD: "/work/x",
	})
	if err != nil {
		t.Fatalf("Poll tab-b: %v", err)
	}
	if indB.State != tabplugin.IndicatorStateIdle || indB.Summary != "Ready" {
		t.Fatalf("expected tab-b to show Ready (session claimed by tab-a), got %+v", indB)
	}
}

// Claims partition a directory's sessions across its tabs and stay sticky:
// when a newer session appears, an already-bound tab keeps its own session
// instead of flipping to the newest one, and a fresh tab claims the leftover.
func TestOpenCodePluginStickyClaimAndPartitioning(t *testing.T) {
	st := &mockOpenCodeState{
		active: map[string]string{},
		sessions: []map[string]any{ // mock returns list order = API's newest-first order
			{"id": "ses_new", "title": "Second", "location": map[string]any{"directory": "/work/y"}},
			{"id": "ses_old", "title": "First", "location": map[string]any{"directory": "/work/y"}},
		},
		sseEvents: make(chan string, 8),
	}
	_, svcPath := startMockOpenCodeServer(t, "pw", st)
	plug := opencode.NewWithServicePath(svcPath)

	poll := func(tabID string) *tabplugin.TabIndicator {
		t.Helper()
		ind, err := plug.Poll(context.Background(), tabplugin.TabContext{
			TabID: tabID, Program: "opencode", Command: "opencode", CWD: "/work/y",
		})
		if err != nil {
			t.Fatalf("Poll %s: %v", tabID, err)
		}
		if ind == nil {
			t.Fatalf("Poll %s: expected non-nil indicator", tabID)
		}
		return ind
	}

	if indA := poll("tab-a"); !boundSession(indA, "Second") {
		t.Fatalf("expected tab-a to bind ses_new, got %+v", indA)
	}
	if indB := poll("tab-b"); !boundSession(indB, "First") {
		t.Fatalf("expected tab-b to bind ses_old (partitioned), got %+v", indB)
	}

	// A newer session appears in the directory; tab-a must stay on ses_new.
	st.mu.Lock()
	st.sessions = append([]map[string]any{
		{"id": "ses_newer", "title": "Third", "location": map[string]any{"directory": "/work/y"}},
	}, st.sessions...)
	st.mu.Unlock()

	if indA := poll("tab-a"); !boundSession(indA, "Second") {
		t.Fatalf("expected tab-a to keep ses_new (sticky claim), got %+v", indA)
	}
	if indC := poll("tab-c"); !boundSession(indC, "Third") {
		t.Fatalf("expected tab-c to bind the new ses_newer, got %+v", indC)
	}
}

// An OSC-title match may legitimately bind a session already claimed by
// another tab (two tabs running the same session, e.g. via `opencode
// continue`): both display it, and the title matcher must not steal the
// owner's claim (which would ping-pong the binding between polls).
func TestOpenCodePluginTitleMatchSharesClaimedSession(t *testing.T) {
	st := &mockOpenCodeState{
		active: map[string]string{"ses_shared": "running"},
		sessions: []map[string]any{
			{"id": "ses_shared", "title": "Shared build", "location": map[string]any{"directory": "/work/z"}},
		},
		sseEvents: make(chan string, 8),
	}
	_, svcPath := startMockOpenCodeServer(t, "pw", st)
	plug := opencode.NewWithServicePath(svcPath)

	// tab-a claims ses_shared (no title yet).
	indA, err := plug.Poll(context.Background(), tabplugin.TabContext{
		TabID: "tab-a", Program: "opencode", Command: "opencode", CWD: "/work/z",
	})
	if err != nil || indA.State != tabplugin.IndicatorStateWorking {
		t.Fatalf("expected tab-a to claim and bind ses_shared, got (%+v, %v)", indA, err)
	}

	// tab-b's terminal title matches ses_shared: shared display, no steal.
	indB, err := plug.Poll(context.Background(), tabplugin.TabContext{
		TabID: "tab-b", Program: "opencode", Command: "opencode", CWD: "/work/z",
		TerminalTitle: "OC | Shared build",
	})
	if err != nil {
		t.Fatalf("Poll tab-b: %v", err)
	}
	if indB.State != tabplugin.IndicatorStateWorking || !boundSession(indB, "Shared build") {
		t.Fatalf("expected tab-b to display the shared session, got %+v", indB)
	}

	// tab-a keeps its claim and stays bound afterwards.
	indA2, err := plug.Poll(context.Background(), tabplugin.TabContext{
		TabID: "tab-a", Program: "opencode", Command: "opencode", CWD: "/work/z",
	})
	if err != nil {
		t.Fatalf("Poll tab-a again: %v", err)
	}
	if !boundSession(indA2, "Shared build") {
		t.Fatalf("expected tab-a to stay bound after tab-b's title match, got %+v", indA2)
	}
}

// A session.deleted SSE event must release the tab's claim immediately, so
// the session stops blocking other tabs in the same directory right away —
// even if the directory listing has not caught up with the deletion yet.
func TestOpenCodePluginSSESessionDeletedReleasesClaim(t *testing.T) {
	st := &mockOpenCodeState{
		active: map[string]string{},
		sessions: []map[string]any{
			{"id": "ses_d", "title": "Doomed", "location": map[string]any{"directory": "/work/d"}},
		},
		sseEvents: make(chan string, 8),
	}
	_, svcPath := startMockOpenCodeServer(t, "pw", st)
	plug := opencode.NewWithServicePath(svcPath)

	// tab-a claims ses_d.
	indA, err := plug.Poll(context.Background(), tabplugin.TabContext{
		TabID: "tab-a", Program: "opencode", Command: "opencode", CWD: "/work/d",
	})
	if err != nil || !boundSession(indA, "Doomed") {
		t.Fatalf("expected tab-a to bind ses_d, got (%+v, %v)", indA, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	triggered := make(chan struct{}, 4)
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		_ = plug.StartWatch(ctx, func() {
			select {
			case triggered <- struct{}{}:
			default:
			}
		})
	}()

	// The server deletes the session. The mock's directory listing
	// deliberately still returns it afterwards, so a bind by tab-b below
	// proves the release came from the SSE event rather than from tab-a's
	// next poll reconciling the listing.
	st.sseEvents <- `{"type":"session.deleted","properties":{"sessionID":"ses_d"}}`
	select {
	case <-triggered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for SSE watch trigger")
	}

	indB, err := plug.Poll(context.Background(), tabplugin.TabContext{
		TabID: "tab-b", Program: "opencode", Command: "opencode", CWD: "/work/d",
	})
	if err != nil {
		t.Fatalf("Poll tab-b: %v", err)
	}
	if !boundSession(indB, "Doomed") {
		t.Fatalf("expected tab-b to bind ses_d after SSE claim release, got %+v", indB)
	}

	cancel()
	select {
	case <-watchDone:
	case <-time.After(2 * time.Second):
		t.Fatal("StartWatch did not exit after context cancel")
	}
}

// Claims are released when a tab unbinds (OnTabUnbind) and when its session
// disappears from the directory listing, so abandoned sessions do not stay
// reserved forever.
func TestOpenCodePluginClaimReleaseOnUnbindAndVanish(t *testing.T) {
	st := &mockOpenCodeState{
		active: map[string]string{},
		sessions: []map[string]any{
			{"id": "ses_solo", "title": "Solo", "location": map[string]any{"directory": "/work/w"}},
		},
		sseEvents: make(chan string, 8),
	}
	_, svcPath := startMockOpenCodeServer(t, "pw", st)
	plug := opencode.NewWithServicePath(svcPath)

	indA, err := plug.Poll(context.Background(), tabplugin.TabContext{
		TabID: "tab-a", Program: "opencode", Command: "opencode", CWD: "/work/w",
	})
	if err != nil || !boundSession(indA, "Solo") {
		t.Fatalf("expected tab-a to bind ses_solo, got (%+v, %v)", indA, err)
	}

	// Tab A stops matching the plugin: its claim is released, so tab B can
	// bind the session.
	plug.OnTabUnbind("tab-a")
	indB, err := plug.Poll(context.Background(), tabplugin.TabContext{
		TabID: "tab-b", Program: "opencode", Command: "opencode", CWD: "/work/w",
	})
	if err != nil || !boundSession(indB, "Solo") {
		t.Fatalf("expected tab-b to bind ses_solo after unbind release, got (%+v, %v)", indB, err)
	}

	// The session vanishes from the directory: tab B's claim is released and
	// it reports Ready instead of a stale binding.
	st.mu.Lock()
	st.sessions = nil
	st.mu.Unlock()
	indB2, err := plug.Poll(context.Background(), tabplugin.TabContext{
		TabID: "tab-b", Program: "opencode", Command: "opencode", CWD: "/work/w",
	})
	if err != nil {
		t.Fatalf("Poll tab-b after vanish: %v", err)
	}
	if indB2.Summary != "Ready" {
		t.Fatalf("expected tab-b to show Ready after its session vanished, got %+v", indB2)
	}
}

func TestOpenCodePluginSuggestedTitle(t *testing.T) {
	st := &mockOpenCodeState{
		sessions: []map[string]any{
			{
				"id":       "ses_t",
				"title":    "Custom tab title tooltips",
				"cost":     0.05,
				"location": map[string]any{"directory": "/work/proj"},
			},
		},
		sseEvents: make(chan string, 8),
	}
	_, svcPath := startMockOpenCodeServer(t, "secret", st)
	plug := opencode.NewWithServicePath(svcPath)

	dynamic := tabplugin.TabContext{
		TabID: "tab-t", Program: "opencode", Command: "opencode", CWD: "/work/proj",
	}

	// Dynamic tab title: the session name is offered as the tab title and
	// kept out of the tooltip so it is not shown twice.
	ind, err := plug.Poll(context.Background(), dynamic)
	if err != nil {
		t.Fatalf("Poll: %v", err)
	}
	if ind.SuggestedTitle != "Custom tab title tooltips" {
		t.Fatalf("suggestedTitle=%q, want the session title", ind.SuggestedTitle)
	}
	if strings.Contains(ind.Tooltip, "Session:") {
		t.Fatalf("tooltip must omit the session line for dynamic titles, got %q", ind.Tooltip)
	}

	// Custom tab title: the manager will not adopt the suggestion, so the
	// session name must stay visible in the tooltip.
	named := dynamic
	named.CustomTitle = true
	ind2, err := plug.Poll(context.Background(), named)
	if err != nil {
		t.Fatalf("Poll named: %v", err)
	}
	if ind2.SuggestedTitle != "Custom tab title tooltips" {
		t.Fatalf("suggestedTitle=%q, want the session title still offered", ind2.SuggestedTitle)
	}
	if !strings.Contains(ind2.Tooltip, "Session: Custom tab title tooltips") {
		t.Fatalf("tooltip must include the session line for custom titles, got %q", ind2.Tooltip)
	}
}

// A specific→generic terminal-title transition ("OC | <title>" → "OpenCode")
// means the TUI navigated off its titled session — typically to a freshly
// created one, whose fallback title keeps the terminal title generic. The
// sticky claim must be released and the newest unclaimed session claimed
// instead of showing a stale session.
func TestOpenCodePluginTitleTransitionDropsStickyClaim(t *testing.T) {
	st := &mockOpenCodeState{
		sessions: []map[string]any{
			{"id": "ses_b", "title": "Beta", "location": map[string]any{"directory": "/work/t"}},
			{"id": "ses_a", "title": "Alpha", "location": map[string]any{"directory": "/work/t"}},
		},
		sseEvents: make(chan string, 8),
	}
	_, svcPath := startMockOpenCodeServer(t, "pw", st)
	plug := opencode.NewWithServicePath(svcPath)

	poll := func(title string) *tabplugin.TabIndicator {
		t.Helper()
		ind, err := plug.Poll(context.Background(), tabplugin.TabContext{
			TabID: "tab-t", Program: "opencode", Command: "opencode", CWD: "/work/t",
			TerminalTitle: title,
		})
		if err != nil {
			t.Fatalf("Poll: %v", err)
		}
		return ind
	}

	if ind := poll("OC | Alpha"); !boundSession(ind, "Alpha") {
		t.Fatalf("expected title match to bind ses_a, got %+v", ind)
	}
	if ind := poll("OpenCode"); !boundSession(ind, "Beta") {
		t.Fatalf("expected generic-title transition to rebind to the newest session, got %+v", ind)
	}
	// Staying generic is not another switch: the binding must hold steady.
	if ind := poll("OpenCode"); !boundSession(ind, "Beta") {
		t.Fatalf("expected binding to stay stable while the title stays generic, got %+v", ind)
	}
}

// A session.created SSE event names the session the TUI just created; when a
// single OpenCode tab runs in that directory it must rebind immediately —
// the new session's fallback title leaves the terminal title generic, so the
// sticky claim would otherwise keep the previous session until the first
// prompt generates a real title.
func TestOpenCodePluginSSESessionCreatedRebindsSoleTab(t *testing.T) {
	st := &mockOpenCodeState{
		active: map[string]string{},
		sessions: []map[string]any{
			{"id": "ses_a", "title": "Alpha", "location": map[string]any{"directory": "/work/n"}},
		},
		sseEvents: make(chan string, 8),
	}
	_, svcPath := startMockOpenCodeServer(t, "pw", st)
	plug := opencode.NewWithServicePath(svcPath)

	base := tabplugin.TabContext{
		TabID: "tab-n", Program: "opencode", Command: "opencode", CWD: "/work/n",
		TerminalTitle: "OpenCode",
	}
	if ind, err := plug.Poll(context.Background(), base); err != nil || !boundSession(ind, "Alpha") {
		t.Fatalf("expected initial bind to ses_a, got (%+v, %v)", ind, err)
	}

	// The TUI creates a new session and switches to it. The mock marks it
	// active so the rebound indicator is distinguishable from ses_a's.
	st.mu.Lock()
	st.sessions = append([]map[string]any{
		{"id": "ses_new", "title": "New session - 2026-12-28T10:00:00.000Z", "location": map[string]any{"directory": "/work/n"}},
	}, st.sessions...)
	st.active["ses_new"] = "running"
	st.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	triggered := make(chan struct{}, 4)
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		_ = plug.StartWatch(ctx, func() {
			select {
			case triggered <- struct{}{}:
			default:
			}
		})
	}()

	st.sseEvents <- `{"type":"session.created","properties":{"sessionID":"ses_new"}}`
	select {
	case <-triggered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for SSE watch trigger")
	}

	ind, err := plug.Poll(context.Background(), base)
	if err != nil {
		t.Fatalf("Poll after session.created: %v", err)
	}
	if ind.State != tabplugin.IndicatorStateWorking {
		t.Fatalf("expected rebind to the active new session (working state), got %+v", ind)
	}
	if ind.SuggestedTitle != "" {
		t.Fatalf("fallback session title must not be suggested, got %q", ind.SuggestedTitle)
	}

	cancel()
	select {
	case <-watchDone:
	case <-time.After(2 * time.Second):
		t.Fatal("StartWatch did not exit after context cancel")
	}
}

// With two OpenCode tabs in the same directory a switch hint cannot be
// attributed to either of them — both must keep their sticky bindings.
func TestOpenCodePluginSwitchHintRequiresSoleTab(t *testing.T) {
	st := &mockOpenCodeState{
		active: map[string]string{},
		sessions: []map[string]any{
			{"id": "ses_b", "title": "Beta", "location": map[string]any{"directory": "/work/s"}},
			{"id": "ses_a", "title": "Alpha", "location": map[string]any{"directory": "/work/s"}},
		},
		sseEvents: make(chan string, 8),
	}
	_, svcPath := startMockOpenCodeServer(t, "pw", st)
	plug := opencode.NewWithServicePath(svcPath)

	tabA := tabplugin.TabContext{TabID: "tab-a", Program: "opencode", Command: "opencode", CWD: "/work/s", TerminalTitle: "OpenCode"}
	tabB := tabplugin.TabContext{TabID: "tab-b", Program: "opencode", Command: "opencode", CWD: "/work/s", TerminalTitle: "OpenCode"}

	indA, err := plug.Poll(context.Background(), tabA)
	if err != nil || !boundSession(indA, "Beta") {
		t.Fatalf("expected tab-a to claim the newest session, got (%+v, %v)", indA, err)
	}
	indB, err := plug.Poll(context.Background(), tabB)
	if err != nil || !boundSession(indB, "Alpha") {
		t.Fatalf("expected tab-b to claim the remaining session, got (%+v, %v)", indB, err)
	}

	st.mu.Lock()
	st.sessions = append([]map[string]any{
		{"id": "ses_new", "title": "New session - 2026-12-28T10:00:00.000Z", "location": map[string]any{"directory": "/work/s"}},
	}, st.sessions...)
	st.active["ses_new"] = "running"
	st.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	triggered := make(chan struct{}, 4)
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		_ = plug.StartWatch(ctx, func() {
			select {
			case triggered <- struct{}{}:
			default:
			}
		})
	}()

	st.sseEvents <- `{"type":"tui.session.select","properties":{"sessionID":"ses_new"}}`
	select {
	case <-triggered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for SSE watch trigger")
	}

	if ind, err := plug.Poll(context.Background(), tabA); err != nil || !boundSession(ind, "Beta") {
		t.Fatalf("tab-a must keep its binding when the hint is ambiguous, got (%+v, %v)", ind, err)
	}
	if ind, err := plug.Poll(context.Background(), tabB); err != nil || !boundSession(ind, "Alpha") {
		t.Fatalf("tab-b must keep its binding when the hint is ambiguous, got (%+v, %v)", ind, err)
	}

	cancel()
	select {
	case <-watchDone:
	case <-time.After(2 * time.Second):
		t.Fatal("StartWatch did not exit after context cancel")
	}
}

// Fallback session titles ("New session - <stamp>") are placeholders until
// the first prompt generates a real title: they must never surface as a
// suggested tab title nor inside the tooltip, in either title mode.
func TestOpenCodePluginFallbackTitleNeverSuggested(t *testing.T) {
	st := &mockOpenCodeState{
		active: map[string]string{"ses_f": "running"},
		sessions: []map[string]any{
			{"id": "ses_f", "title": "New session - 2026-12-28T10:00:00.000Z", "location": map[string]any{"directory": "/work/f"}},
		},
		sseEvents: make(chan string, 8),
	}
	_, svcPath := startMockOpenCodeServer(t, "pw", st)
	plug := opencode.NewWithServicePath(svcPath)

	base := tabplugin.TabContext{
		TabID: "tab-f", Program: "opencode", Command: "opencode", CWD: "/work/f",
		TerminalTitle: "OpenCode",
	}
	ind, err := plug.Poll(context.Background(), base)
	if err != nil {
		t.Fatalf("Poll: %v", err)
	}
	if ind.SuggestedTitle != "" {
		t.Fatalf("fallback title must not be suggested as a tab title, got %q", ind.SuggestedTitle)
	}
	if strings.Contains(ind.Tooltip, "New session - ") {
		t.Fatalf("fallback title must not appear in the tooltip, got %q", ind.Tooltip)
	}
	if ind.State != tabplugin.IndicatorStateWorking {
		t.Fatalf("active fallback-titled session should still report working, got %+v", ind)
	}

	// With a custom tab title the session name would normally move into the
	// tooltip's Session line — a fallback title stays hidden there too.
	named := base
	named.CustomTitle = true
	ind2, err := plug.Poll(context.Background(), named)
	if err != nil {
		t.Fatalf("Poll named: %v", err)
	}
	if strings.Contains(ind2.Tooltip, "Session:") || strings.Contains(ind2.Tooltip, "New session - ") {
		t.Fatalf("fallback title must stay hidden in the tooltip for custom tab titles, got %q", ind2.Tooltip)
	}
}

// The TUIs do not retitle when switching internal session tabs, so after a
// switch the terminal title still names the previous session. A prompt
// starting in the switched-to session (session.execution.started /
// session.status busy) is the user-typed evidence that must override the
// stale title and rebind the tab; a mere creation or control event must not.
func TestOpenCodePluginActivationHintOverridesStaleTitle(t *testing.T) {
	st := &mockOpenCodeState{
		sessions: []map[string]any{
			{"id": "ses_b", "title": "Beta", "location": map[string]any{"directory": "/work/act"}},
			{"id": "ses_a", "title": "Alpha", "location": map[string]any{"directory": "/work/act"}},
		},
		sseEvents: make(chan string, 8),
	}
	_, svcPath := startMockOpenCodeServer(t, "pw", st)
	plug := opencode.NewWithServicePath(svcPath)

	// The tab binds Alpha through its (specific) terminal title.
	base := tabplugin.TabContext{
		TabID: "tab-act", Program: "opencode", Command: "opencode", CWD: "/work/act",
		TerminalTitle: "OC | Alpha",
	}
	if ind, err := plug.Poll(context.Background(), base); err != nil || !boundSession(ind, "Alpha") {
		t.Fatalf("expected initial bind to ses_a via title match, got (%+v, %v)", ind, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	triggered := make(chan struct{}, 4)
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		_ = plug.StartWatch(ctx, func() {
			select {
			case triggered <- struct{}{}:
			default:
			}
		})
	}()

	// A creation hint alone must yield to the specific terminal title.
	st.sseEvents <- `{"type":"session.created","properties":{"sessionID":"ses_b"}}`
	select {
	case <-triggered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for SSE watch trigger")
	}
	if ind, err := plug.Poll(context.Background(), base); err != nil || !boundSession(ind, "Alpha") {
		t.Fatalf("creation hint must not override a specific terminal title, got (%+v, %v)", ind, err)
	}

	// The user types in ses_b — an execution starts there (payload in the
	// current "data" wire shape) while the terminal title still names Alpha.
	st.sseEvents <- `{"type":"session.execution.started","data":{"sessionID":"ses_b"}}`
	select {
	case <-triggered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for SSE watch trigger")
	}
	if ind, err := plug.Poll(context.Background(), base); err != nil || !boundSession(ind, "Beta") {
		t.Fatalf("activation hint must override the stale title and rebind, got (%+v, %v)", ind, err)
	}

	cancel()
	select {
	case <-watchDone:
	case <-time.After(2 * time.Second):
		t.Fatal("StartWatch did not exit after context cancel")
	}
}

// session.viewed and session.step.started are the activation events the
// v2.5.x server reliably emits (payload under "data"); both must act as
// switch hints that override a stale terminal title.
func TestOpenCodePluginViewedAndStepHintsRebind(t *testing.T) {
	st := &mockOpenCodeState{
		sessions: []map[string]any{
			{"id": "ses_b", "title": "Beta", "location": map[string]any{"directory": "/work/v"}},
			{"id": "ses_a", "title": "Alpha", "location": map[string]any{"directory": "/work/v"}},
		},
		sseEvents: make(chan string, 8),
	}
	_, svcPath := startMockOpenCodeServer(t, "pw", st)
	plug := opencode.NewWithServicePath(svcPath)

	base := tabplugin.TabContext{
		TabID: "tab-v", Program: "opencode", Command: "opencode", CWD: "/work/v",
		TerminalTitle: "OC | Alpha",
	}
	if ind, err := plug.Poll(context.Background(), base); err != nil || !boundSession(ind, "Alpha") {
		t.Fatalf("expected initial bind to ses_a via title match, got (%+v, %v)", ind, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	triggered := make(chan struct{}, 8)
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		_ = plug.StartWatch(ctx, func() {
			select {
			case triggered <- struct{}{}:
			default:
			}
		})
	}()

	waitTrigger := func() {
		t.Helper()
		select {
		case <-triggered:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for SSE watch trigger")
		}
	}

	// The TUI switches to ses_b: the session gets marked viewed (observed
	// live as {"sessionID":...,"idle":...} under "data").
	st.sseEvents <- `{"type":"session.viewed","data":{"sessionID":"ses_b","idle":1798486342365}}`
	waitTrigger()
	if ind, err := plug.Poll(context.Background(), base); err != nil || !boundSession(ind, "Beta") {
		t.Fatalf("session.viewed must rebind despite the stale title, got (%+v, %v)", ind, err)
	}

	// Switching back: the first step of a prompt in ses_a names it.
	st.sseEvents <- `{"type":"session.step.started","data":{"sessionID":"ses_a"}}`
	waitTrigger()
	if ind, err := plug.Poll(context.Background(), base); err != nil || !boundSession(ind, "Alpha") {
		t.Fatalf("session.step.started must rebind despite the stale title, got (%+v, %v)", ind, err)
	}

	cancel()
	select {
	case <-watchDone:
	case <-time.After(2 * time.Second):
		t.Fatal("StartWatch did not exit after context cancel")
	}
}

// Switching to a TUI tab whose session lives in another directory (e.g. an
// opencode worktree) moves the TUI's whole location. With a single OpenCode
// tab there is no attribution ambiguity, so the hinted session must be
// fetched and displayed — and keep being displayed across polls, since the
// stale terminal title still names a session in the old directory — until a
// switch back supersedes it.
func TestOpenCodePluginCrossDirectorySwitchFollowsTUILocation(t *testing.T) {
	st := &mockOpenCodeState{
		active: map[string]string{},
		sessions: []map[string]any{
			{"id": "ses_a", "title": "Alpha", "location": map[string]any{"directory": "/work/main"}},
			{"id": "ses_w", "title": "claude CLI plugin like opencode", "location": map[string]any{"directory": "/work/worktree/plugin"}},
		},
		sseEvents: make(chan string, 8),
	}
	_, svcPath := startMockOpenCodeServer(t, "pw", st)
	plug := opencode.NewWithServicePath(svcPath)

	base := tabplugin.TabContext{
		TabID: "tab-x", Program: "opencode", Command: "opencode", CWD: "/work/main",
		TerminalTitle: "OC | Alpha",
	}
	if ind, err := plug.Poll(context.Background(), base); err != nil || !boundSession(ind, "Alpha") {
		t.Fatalf("expected initial bind to ses_a, got (%+v, %v)", ind, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	triggered := make(chan struct{}, 8)
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		_ = plug.StartWatch(ctx, func() {
			select {
			case triggered <- struct{}{}:
			default:
			}
		})
	}()
	waitTrigger := func() {
		t.Helper()
		select {
		case <-triggered:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for SSE watch trigger")
		}
	}

	// The TUI switches to the worktree tab: its session gets viewed.
	st.sseEvents <- `{"type":"session.viewed","data":{"sessionID":"ses_w","idle":1798486342365}}`
	waitTrigger()
	ind, err := plug.Poll(context.Background(), base)
	if err != nil {
		t.Fatalf("Poll after viewed: %v", err)
	}
	if ind.SuggestedTitle != "claude CLI plugin like opencode" {
		t.Fatalf("expected the worktree session's title, got %+v", ind)
	}

	// The binding must persist across polls: the stale terminal title still
	// names Alpha and the worktree session is outside the tab's directory.
	if ind, err := plug.Poll(context.Background(), base); err != nil || ind.SuggestedTitle != "claude CLI plugin like opencode" {
		t.Fatalf("expected the cross-directory binding to persist, got (%+v, %v)", ind, err)
	}

	// Switching back to the home-directory session rebinds through the
	// in-directory hint and clears the override.
	st.sseEvents <- `{"type":"session.viewed","data":{"sessionID":"ses_a","idle":1798486342366}}`
	waitTrigger()
	if ind, err := plug.Poll(context.Background(), base); err != nil || !boundSession(ind, "Alpha") {
		t.Fatalf("expected the switch back to rebind ses_a, got (%+v, %v)", ind, err)
	}
	// And stays put afterwards.
	if ind, err := plug.Poll(context.Background(), base); err != nil || !boundSession(ind, "Alpha") {
		t.Fatalf("expected the home-directory binding to persist, got (%+v, %v)", ind, err)
	}

	cancel()
	select {
	case <-watchDone:
	case <-time.After(2 * time.Second):
		t.Fatal("StartWatch did not exit after context cancel")
	}
}
