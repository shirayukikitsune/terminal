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
