package claudecode_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"kitsune.com.br/terminal/internal/tabplugin"
	"kitsune.com.br/terminal/internal/tabplugin/claudecode"
)

const testCWD = "/work/proj"

// claudeEnv creates a Claude config directory with the project directory
// that Claude Code would use for testCWD (cwd with '/' -> '-').
func claudeEnv(t *testing.T) (configDir, projDir string) {
	t.Helper()
	configDir = filepath.Join(t.TempDir(), "claude")
	projDir = filepath.Join(configDir, "projects", "-work-proj")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	return configDir, projDir
}

// writeSession writes a synthetic session transcript with the given age and
// returns its path. Entry shapes mirror what Claude Code 2.x actually writes.
func writeSession(t *testing.T, projDir, sessionID string, entries []string, age time.Duration) string {
	t.Helper()
	path := filepath.Join(projDir, sessionID+".jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(entries, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mtime := time.Now().Add(-age)
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	return path
}

func appendEntry(t *testing.T, path, entry string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if _, err := fmt.Fprintf(f, "%s\n", entry); err != nil {
		t.Fatal(err)
	}
}

func qUserPrompt(prompt string) string {
	return fmt.Sprintf(`{"parentUuid":null,"isSidechain":false,"type":"user","message":{"role":"user","content":%q},"uuid":"u1","timestamp":"2026-12-28T10:00:00.000Z","cwd":%q,"sessionId":"ses"}`, prompt, testCWD)
}

func qAssistantThinking(model string) string {
	return fmt.Sprintf(`{"type":"assistant","isSidechain":false,"message":{"model":%q,"role":"assistant","content":[{"type":"thinking","thinking":"hmm","signature":"sig"}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":20,"cache_read_input_tokens":50}},"timestamp":"2026-12-28T10:00:02.000Z"}`, model)
}

func qAssistantText(model, text string) string {
	return fmt.Sprintf(`{"type":"assistant","isSidechain":false,"message":{"model":%q,"role":"assistant","content":[{"type":"text","text":%q}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":100,"cache_read_input_tokens":50}},"timestamp":"2026-12-28T10:00:05.000Z"}`, model, text)
}

func qAssistantToolUse(model, toolID, name string) string {
	return fmt.Sprintf(`{"type":"assistant","isSidechain":false,"message":{"model":%q,"role":"assistant","content":[{"type":"tool_use","id":%q,"name":%q,"input":{}}],"stop_reason":"tool_use","usage":{"input_tokens":10,"output_tokens":40,"cache_read_input_tokens":50}},"timestamp":"2026-12-28T10:00:03.000Z"}`, model, toolID, name)
}

func qToolResult(toolID string) string {
	return fmt.Sprintf(`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":%q,"content":"ok"}]},"timestamp":"2026-12-28T10:00:04.000Z"}`, toolID)
}

func qCallStarted(toolID, name string) string {
	return fmt.Sprintf(`{"type":"call-started","sessionId":"ses","timestamp":"2026-12-28T10:00:03.500Z","toolUseId":%q,"name":%q,"input":{}}`, toolID, name)
}

func qCostState(cost float64, in, out, thinking, cacheRead, linesAdd, linesDel int64) string {
	return fmt.Sprintf(`{"type":"cost-state","sessionId":"ses","totalCostUSD":%f,"totalAPIDuration":9942,"totalLinesAdded":%d,"totalLinesRemoved":%d,"totalDuration":94974,"startTime":1795112277824,"modelUsage":{"claude-sonnet-5-5":{"inputTokens":%d,"outputTokens":%d,"thinkingTokens":%d,"cacheReadInputTokens":%d,"cacheCreationInputTokens":15936,"costUSD":%f}},"hasUnknownModelCost":false}`,
		cost, linesAdd, linesDel, in, out, thinking, cacheRead, cost)
}

func qCustomTitle(title string) string {
	return fmt.Sprintf(`{"type":"custom-title","customTitle":%q,"sessionId":"ses"}`, title)
}

func qAgentName(name string) string {
	return fmt.Sprintf(`{"type":"agent-name","agentName":%q,"sessionId":"ses"}`, name)
}

func qLastPrompt(prompt string) string {
	return fmt.Sprintf(`{"type":"last-prompt","lastPrompt":%q,"leafUuid":"u9","sessionId":"ses"}`, prompt)
}

func qMode(mode string) string {
	return fmt.Sprintf(`{"type":"mode","mode":%q,"sessionId":"ses"}`, mode)
}

func qQueueOp(op string) string {
	return fmt.Sprintf(`{"type":"queue-operation","operation":%q,"timestamp":"2026-12-28T10:00:00.000Z","sessionId":"ses","content":"hello"}`, op)
}

func claudeTab(tabID, command string) tabplugin.TabContext {
	return tabplugin.TabContext{
		TabID:   tabID,
		Program: "claude",
		Command: command,
		CWD:     testCWD,
	}
}

func pollExpect(t *testing.T, plug *claudecode.Plugin, tab tabplugin.TabContext) *tabplugin.TabIndicator {
	t.Helper()
	ind, err := plug.Poll(context.Background(), tab)
	if err != nil {
		t.Fatalf("Poll %s: %v", tab.TabID, err)
	}
	if ind == nil {
		t.Fatalf("Poll %s: expected non-nil indicator", tab.TabID)
	}
	return ind
}

func badgeByID(ind *tabplugin.TabIndicator, id string) (tabplugin.IndicatorBadge, bool) {
	for _, b := range ind.Badges {
		if b.ID == id {
			return b, true
		}
	}
	return tabplugin.IndicatorBadge{}, false
}

// A completed turn yields Idle with the session's cost, model, title, and
// line stats from the transcript's trailing bookkeeping entries.
func TestClaudeCodePluginIdleUsageAndTooltip(t *testing.T) {
	configDir, projDir := claudeEnv(t)
	writeSession(t, projDir, "11111111-1111-4111-8111-111111111111", []string{
		qQueueOp("enqueue"),
		qQueueOp("dequeue"),
		qUserPrompt("fix the login bug"),
		qAssistantThinking("claude-sonnet-5-5"),
		qAssistantText("claude-sonnet-5-5", "Done"),
		qCustomTitle("Fix login bug"),
		qAgentName("Fix login bug"),
		qLastPrompt("fix the login bug"),
		qMode("normal"),
		qCostState(0.0813, 2, 1322, 246, 43728, 3, 1),
	}, 5*time.Second)
	plug := claudecode.NewWithConfigDir(configDir)

	if !plug.Match(tabplugin.TabContext{Program: "claude"}) {
		t.Fatal("expected plugin to match program 'claude'")
	}
	if plug.Match(tabplugin.TabContext{Program: "opencode"}) {
		t.Fatal("plugin must not match program 'opencode'")
	}

	ind := pollExpect(t, plug, claudeTab("t1", "claude"))
	if ind.State != tabplugin.IndicatorStateIdle || ind.Summary != "Idle" {
		t.Fatalf("expected Idle state, got %q/%q", ind.State, ind.Summary)
	}
	if ind.CollapsedBadge != "" {
		t.Fatalf("expected no collapsed badge, got %q", ind.CollapsedBadge)
	}

	status, ok := badgeByID(ind, "status")
	if !ok || status.Label != "Idle" || status.Icon != "check" {
		t.Fatalf("expected Idle status badge, got %+v", status)
	}
	usage, ok := badgeByID(ind, "usage")
	if !ok || usage.Label != "$0.08" || usage.Icon != "coins" {
		t.Fatalf("expected $0.08 usage badge, got %+v", usage)
	}
	if _, hasPlan := badgeByID(ind, "plan"); hasPlan {
		t.Fatal("expected no plan badge in normal mode")
	}

	for _, want := range []string{
		"Fix login bug",
		"Status: Idle",
		"Model: claude-sonnet-5-5",
		"Lines: +3 added / −1 removed",
		"Cost: $0.0813",
	} {
		if !strings.Contains(ind.Tooltip, want) {
			t.Fatalf("tooltip missing %q:\n%s", want, ind.Tooltip)
		}
	}
}

// The working/attention states derive from the last conversation entries and
// the tool-call accounting (call-started = executing, tool_result = done,
// neither = waiting for approval).
func TestClaudeCodePluginWorkingStates(t *testing.T) {
	cases := []struct {
		name          string
		entries       []string
		wantState     tabplugin.IndicatorState
		wantSummary   string
		wantCollapsed string
		wantBadge     tabplugin.IndicatorBadge
	}{
		{
			name:        "prompt without response yet",
			entries:     []string{qUserPrompt("fix the login bug")},
			wantState:   tabplugin.IndicatorStateWorking,
			wantSummary: "Thinking",
			wantBadge:   tabplugin.IndicatorBadge{ID: "status", Label: "Thinking", Icon: "activity"},
		},
		{
			name: "tool executing",
			entries: []string{
				qUserPrompt("run the tests"),
				qCallStarted("toolu_1", "Bash"),
				qAssistantToolUse("claude-sonnet-5-5", "toolu_1", "Bash"),
			},
			wantState:   tabplugin.IndicatorStateWorking,
			wantSummary: "Running Bash",
			wantBadge: tabplugin.IndicatorBadge{
				ID: "status", Label: "Running Bash", Icon: "activity",
				Tooltip: "Tool in progress: Bash",
			},
		},
		{
			name: "tool awaiting approval",
			entries: []string{
				qUserPrompt("run the tests"),
				qAssistantToolUse("claude-sonnet-5-5", "toolu_9", "Bash"),
			},
			wantState:     tabplugin.IndicatorStateAttention,
			wantSummary:   "Approval needed",
			wantCollapsed: "!",
			wantBadge: tabplugin.IndicatorBadge{
				ID: "status", Label: "Approval", Icon: "alert",
				Tooltip: "A tool call is waiting for approval",
			},
		},
		{
			name: "tool finished, response generating",
			entries: []string{
				qUserPrompt("run the tests"),
				qCallStarted("toolu_1", "Bash"),
				qAssistantToolUse("claude-sonnet-5-5", "toolu_1", "Bash"),
				qToolResult("toolu_1"),
			},
			wantState:   tabplugin.IndicatorStateWorking,
			wantSummary: "Thinking",
			wantBadge:   tabplugin.IndicatorBadge{ID: "status", Label: "Thinking", Icon: "activity"},
		},
		{
			name: "prompt queued after a finished turn",
			entries: []string{
				qUserPrompt("fix the login bug"),
				qAssistantText("claude-sonnet-5-5", "Done"),
				qCustomTitle("Fix login bug"),
				qAgentName("Fix login bug"),
				qLastPrompt("fix the login bug"),
				qMode("normal"),
				qCostState(0.05, 2, 300, 0, 1000, 0, 0),
				qQueueOp("enqueue"),
			},
			wantState:   tabplugin.IndicatorStateWorking,
			wantSummary: "Queued",
			wantBadge:   tabplugin.IndicatorBadge{ID: "status", Label: "Queued", Icon: "clock"},
		},
		{
			name:        "plan mode adds a badge",
			entries:     []string{qUserPrompt("plan the refactor"), qMode("plan")},
			wantState:   tabplugin.IndicatorStateWorking,
			wantSummary: "Thinking",
			wantBadge:   tabplugin.IndicatorBadge{ID: "plan", Label: "Plan", Icon: "clock"},
		},
		{
			name: "synthetic auth failure entry is terminal",
			entries: []string{
				qUserPrompt("Reply with exactly: ready"),
				// Shape captured from a real Claude Code 2.1.358 transcript
				// after an auth failure: model "<synthetic>", stop_reason
				// "stop_sequence". Must show Idle, not perpetual Thinking.
				`{"type":"assistant","isSidechain":false,"message":{"model":"<synthetic>","role":"assistant","content":[{"type":"text","text":"Failed to authenticate: this login reached its time limit and cannot be renewed. Run ` + "`claude /login`" + `"}],"stop_reason":"stop_sequence","usage":null},"timestamp":"2026-12-28T16:18:20.000Z"}`,
				qLastPrompt("Reply with exactly: ready"),
				qCostState(0, 0, 0, 0, 0, 0, 0),
			},
			wantState:   tabplugin.IndicatorStateIdle,
			wantSummary: "Idle",
			wantBadge:   tabplugin.IndicatorBadge{ID: "status", Label: "Idle", Icon: "check"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configDir, projDir := claudeEnv(t)
			writeSession(t, projDir, "22222222-2222-4222-8222-222222222222", tc.entries, 5*time.Second)
			plug := claudecode.NewWithConfigDir(configDir)

			ind := pollExpect(t, plug, claudeTab("t1", "claude"))
			if ind.State != tc.wantState {
				t.Fatalf("state=%q, want %q", ind.State, tc.wantState)
			}
			if ind.Summary != tc.wantSummary {
				t.Fatalf("summary=%q, want %q", ind.Summary, tc.wantSummary)
			}
			if ind.CollapsedBadge != tc.wantCollapsed {
				t.Fatalf("collapsedBadge=%q, want %q", ind.CollapsedBadge, tc.wantCollapsed)
			}
			got, ok := badgeByID(ind, tc.wantBadge.ID)
			if !ok {
				t.Fatalf("missing badge %q, got %+v", tc.wantBadge.ID, ind.Badges)
			}
			if got.Label != tc.wantBadge.Label || got.Icon != tc.wantBadge.Icon {
				t.Fatalf("badge %+v, want %+v", got, tc.wantBadge)
			}
			if tc.wantBadge.Tooltip != "" && got.Tooltip != tc.wantBadge.Tooltip {
				t.Fatalf("badge tooltip=%q, want %q", got.Tooltip, tc.wantBadge.Tooltip)
			}
		})
	}
}

// Sessions without a cost-state entry (first turn still running) still show
// token usage summed from the assistant messages' usage blocks.
func TestClaudeCodePluginFallbackUsageBeforeCostState(t *testing.T) {
	configDir, projDir := claudeEnv(t)
	writeSession(t, projDir, "33333333-3333-4333-8333-333333333333", []string{
		qUserPrompt("hello"),
		qAssistantText("claude-sonnet-5-5", "hi"),
		qUserPrompt("and now?"),
	}, 5*time.Second)
	plug := claudecode.NewWithConfigDir(configDir)

	ind := pollExpect(t, plug, claudeTab("t1", "claude"))
	if ind.State != tabplugin.IndicatorStateWorking {
		t.Fatalf("expected Working, got %q", ind.State)
	}
	usage, ok := badgeByID(ind, "usage")
	if !ok || usage.Icon != "gauge" {
		t.Fatalf("expected gauge usage badge, got %+v", usage)
	}
	// qAssistantText carries usage: 10 in / 100 out per entry.
	if usage.Label != "110" {
		t.Fatalf("usage label=%q, want 110", usage.Label)
	}
	if !strings.Contains(ind.Tooltip, "Tokens: 10 in / 100 out") {
		t.Fatalf("tooltip missing fallback tokens:\n%s", ind.Tooltip)
	}
}

// A matched tab with no claimable session shows Ready: when the project
// directory exists but is empty, when the only transcript has no
// conversation yet, and — crucially — when the only transcripts are stale so
// a fresh tab does not bind (and stickily keep) yesterday's session. A
// missing config directory clears the indicator entirely.
func TestClaudeCodePluginReadyAndStaleSessions(t *testing.T) {
	t.Run("missing config dir clears indicator", func(t *testing.T) {
		plug := claudecode.NewWithConfigDir(filepath.Join(t.TempDir(), "does-not-exist"))
		ind, err := plug.Poll(context.Background(), claudeTab("t1", "claude"))
		if err != nil || ind != nil {
			t.Fatalf("expected (nil, nil) when config dir missing, got (%+v, %v)", ind, err)
		}
	})

	t.Run("empty project dir shows ready", func(t *testing.T) {
		configDir, _ := claudeEnv(t)
		plug := claudecode.NewWithConfigDir(configDir)
		ind := pollExpect(t, plug, claudeTab("t1", "claude"))
		if ind.State != tabplugin.IndicatorStateIdle || ind.Summary != "Ready" {
			t.Fatalf("expected Ready, got %q/%q", ind.State, ind.Summary)
		}
	})

	t.Run("session without conversation shows ready", func(t *testing.T) {
		configDir, projDir := claudeEnv(t)
		writeSession(t, projDir, "44444444-4444-4444-8444-444444444444", []string{qMode("normal")}, 5*time.Second)
		plug := claudecode.NewWithConfigDir(configDir)
		ind := pollExpect(t, plug, claudeTab("t1", "claude"))
		if ind.Summary != "Ready" {
			t.Fatalf("expected Ready, got %q", ind.Summary)
		}
	})

	t.Run("stale transcripts are not claimed by fresh tabs", func(t *testing.T) {
		configDir, projDir := claudeEnv(t)
		writeSession(t, projDir, "55555555-5555-4555-8555-555555555555", []string{
			qUserPrompt("old work"),
			qAssistantText("claude-sonnet-5-5", "done"),
			qCustomTitle("Yesterday's session"),
			qCostState(0.05, 2, 300, 0, 1000, 0, 0),
		}, 24*time.Hour)
		plug := claudecode.NewWithConfigDir(configDir)

		ind := pollExpect(t, plug, claudeTab("t1", "claude"))
		if ind.Summary != "Ready" {
			t.Fatalf("fresh tab must show Ready over a stale session, got %q", ind.Summary)
		}

		// The tab's own session appears (user typed): it is live and gets claimed.
		writeSession(t, projDir, "66666666-6666-4666-8666-666666666666", []string{
			qUserPrompt("new work"),
			qCustomTitle("Today's session"),
		}, 0)
		ind = pollExpect(t, plug, claudeTab("t1", "claude"))
		if ind.Summary != "Thinking" || !strings.Contains(ind.Tooltip, "Today's session") {
			t.Fatalf("expected the fresh live session to be claimed, got %q\n%s", ind.Summary, ind.Tooltip)
		}
	})
}

// Claude Code encodes a cwd into its project directory name by replacing
// every non-alphanumeric character (not just '/') with '-' — verified
// against Claude Code 2.1.358 for '.', '_', ' ', '~' and '+'.
func TestClaudeCodePluginProjectDirEncoding(t *testing.T) {
	configDir := filepath.Join(t.TempDir(), "claude")
	projDir := filepath.Join(configDir, "projects", "-work-my-project-dir")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeSession(t, projDir, "77777777-7777-4777-8777-777777777777", []string{
		qUserPrompt("special dir"),
		qAssistantText("claude-sonnet-5-5", "ok"),
		qCustomTitle("Special dir"),
	}, 5*time.Second)
	plug := claudecode.NewWithConfigDir(configDir)

	ind, err := plug.Poll(context.Background(), tabplugin.TabContext{
		TabID: "t1", Program: "claude", Command: "claude", CWD: "/work/my.project_dir",
	})
	if err != nil || ind == nil {
		t.Fatalf("expected indicator for dotted/underscored cwd, got (%+v, %v)", ind, err)
	}
	if !strings.Contains(ind.Tooltip, "Special dir") {
		t.Fatalf("expected session from encoded project dir, got:\n%s", ind.Tooltip)
	}
}

// Claims partition a directory's live sessions across its tabs and stay
// sticky: when a newer session appears, an already-bound tab keeps its own
// session instead of flipping to the newest one, and a fresh tab claims the
// leftover.
func TestClaudeCodePluginClaimPartitionAndSticky(t *testing.T) {
	configDir, projDir := claudeEnv(t)
	writeSession(t, projDir, "aaaa0000-0000-4000-8000-00000000000a", []string{
		qUserPrompt("alpha"), qAssistantText("claude-sonnet-5-5", "ok"), qCustomTitle("Alpha"),
	}, 10*time.Second)
	writeSession(t, projDir, "bbbb0000-0000-4000-8000-00000000000b", []string{
		qUserPrompt("beta"), qAssistantText("claude-sonnet-5-5", "ok"), qCustomTitle("Beta"),
	}, 40*time.Second)
	plug := claudecode.NewWithConfigDir(configDir)

	poll := func(tabID string) *tabplugin.TabIndicator {
		t.Helper()
		return pollExpect(t, plug, claudeTab(tabID, "claude"))
	}

	if ind := poll("tab-a"); !strings.Contains(ind.Tooltip, "Alpha") {
		t.Fatalf("expected tab-a to bind the newest session Alpha, got:\n%s", ind.Tooltip)
	}
	if ind := poll("tab-b"); !strings.Contains(ind.Tooltip, "Beta") {
		t.Fatalf("expected tab-b to bind Beta (partitioned), got:\n%s", ind.Tooltip)
	}

	// A newer session appears in the directory; tab-a must stay on Alpha.
	writeSession(t, projDir, "cccc0000-0000-4000-8000-00000000000c", []string{
		qUserPrompt("gamma"), qAssistantText("claude-sonnet-5-5", "ok"), qCustomTitle("Gamma"),
	}, 0)
	if ind := poll("tab-a"); !strings.Contains(ind.Tooltip, "Alpha") {
		t.Fatalf("expected tab-a to keep Alpha (sticky claim), got:\n%s", ind.Tooltip)
	}
	if ind := poll("tab-c"); !strings.Contains(ind.Tooltip, "Gamma") {
		t.Fatalf("expected tab-c to bind Gamma, got:\n%s", ind.Tooltip)
	}
}

// An OSC-title match may legitimately bind a session already claimed by
// another tab (e.g. `claude --resume` of the same session): both display it,
// and the title matcher must not steal the owner's claim.
func TestClaudeCodePluginTitleMatchSharesClaimedSession(t *testing.T) {
	configDir, projDir := claudeEnv(t)
	writeSession(t, projDir, "dddd0000-0000-4000-8000-00000000000d", []string{
		qUserPrompt("shared work"),
		qAssistantText("claude-sonnet-5-5", "ok"),
		qCustomTitle("Shared build"),
	}, 5*time.Second)
	plug := claudecode.NewWithConfigDir(configDir)

	// tab-a claims the session (no title yet).
	indA := pollExpect(t, plug, claudeTab("tab-a", "claude"))
	if !strings.Contains(indA.Tooltip, "Shared build") {
		t.Fatalf("expected tab-a to claim the session, got:\n%s", indA.Tooltip)
	}

	// tab-b's terminal title matches: shared display, no steal.
	tabB := claudeTab("tab-b", "claude")
	tabB.TerminalTitle = "✳ Shared build"
	indB := pollExpect(t, plug, tabB)
	if !strings.Contains(indB.Tooltip, "Shared build") {
		t.Fatalf("expected tab-b to display the shared session, got:\n%s", indB.Tooltip)
	}

	// tab-a keeps its claim and stays bound afterwards.
	indA2 := pollExpect(t, plug, claudeTab("tab-a", "claude"))
	if !strings.Contains(indA2.Tooltip, "Shared build") {
		t.Fatalf("expected tab-a to stay bound after tab-b's title match, got:\n%s", indA2.Tooltip)
	}
}

// Claims are released when a tab unbinds (OnTabUnbind) and when its session
// file disappears from the directory, so abandoned sessions do not stay
// reserved forever.
func TestClaudeCodePluginClaimReleaseOnUnbindAndVanish(t *testing.T) {
	configDir, projDir := claudeEnv(t)
	path := writeSession(t, projDir, "eeee0000-0000-4000-8000-00000000000e", []string{
		qUserPrompt("solo work"),
		qAssistantText("claude-sonnet-5-5", "ok"),
		qCustomTitle("Solo"),
	}, 5*time.Second)
	plug := claudecode.NewWithConfigDir(configDir)

	indA := pollExpect(t, plug, claudeTab("tab-a", "claude"))
	if !strings.Contains(indA.Tooltip, "Solo") {
		t.Fatalf("expected tab-a to bind Solo, got:\n%s", indA.Tooltip)
	}

	// Tab A stops matching the plugin: its claim is released, so tab B can
	// bind the session.
	plug.OnTabUnbind("tab-a")
	indB := pollExpect(t, plug, claudeTab("tab-b", "claude"))
	if !strings.Contains(indB.Tooltip, "Solo") {
		t.Fatalf("expected tab-b to bind Solo after unbind release, got:\n%s", indB.Tooltip)
	}

	// The transcript vanishes (session deleted): tab B's claim is released
	// and it reports Ready instead of a stale binding.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	indB2 := pollExpect(t, plug, claudeTab("tab-b", "claude"))
	if indB2.Summary != "Ready" {
		t.Fatalf("expected tab-b to show Ready after its session vanished, got %q", indB2.Summary)
	}
}

// `claude --resume <id>` / `-r <id>` binds that exact session and
// `claude --continue`/`-c` binds the newest one, both bypassing claims since
// they deliberately share sessions other tabs may be running.
func TestClaudeCodePluginResumeAndContinueFlags(t *testing.T) {
	configDir, projDir := claudeEnv(t)
	newest := "ffff0000-0000-4000-8000-00000000000f"
	writeSession(t, projDir, newest, []string{
		qUserPrompt("newest work"), qCustomTitle("Newest"),
	}, 10*time.Second)
	older := "abab0000-0000-4000-8000-0000000000ab"
	writeSession(t, projDir, older, []string{
		qUserPrompt("older work"), qCustomTitle("Older"),
	}, 30*time.Second)
	plug := claudecode.NewWithConfigDir(configDir)

	// tab-a claims the newest live session.
	indA := pollExpect(t, plug, claudeTab("tab-a", "claude"))
	if !strings.Contains(indA.Tooltip, "Newest") {
		t.Fatalf("expected tab-a to bind Newest, got:\n%s", indA.Tooltip)
	}

	// --resume binds the explicit id even though it is older and live.
	indResume := pollExpect(t, plug, claudeTab("tab-r", "claude --resume "+older))
	if !strings.Contains(indResume.Tooltip, "Older") {
		t.Fatalf("expected --resume to bind Older, got:\n%s", indResume.Tooltip)
	}

	// Short -r form works too.
	indShort := pollExpect(t, plug, claudeTab("tab-r2", "claude -r "+older))
	if !strings.Contains(indShort.Tooltip, "Older") {
		t.Fatalf("expected -r to bind Older, got:\n%s", indShort.Tooltip)
	}

	// --continue binds the newest session even though tab-a claimed it.
	indCont := pollExpect(t, plug, claudeTab("tab-c", "claude --continue"))
	if !strings.Contains(indCont.Tooltip, "Newest") {
		t.Fatalf("expected --continue to bind Newest despite the claim, got:\n%s", indCont.Tooltip)
	}

	// tab-a keeps its claim afterwards.
	indA2 := pollExpect(t, plug, claudeTab("tab-a", "claude"))
	if !strings.Contains(indA2.Tooltip, "Newest") {
		t.Fatalf("expected tab-a to stay bound, got:\n%s", indA2.Tooltip)
	}
}

// StartWatch triggers a refresh when a tracked transcript changes (entries
// appended, files created or deleted) and exits cleanly on cancellation.
func TestClaudeCodePluginWatchTriggersOnTranscriptChange(t *testing.T) {
	configDir, projDir := claudeEnv(t)
	path := writeSession(t, projDir, "c0c00000-0000-4000-8000-0000000000c0", []string{
		qUserPrompt("watched"), qAssistantText("claude-sonnet-5-5", "ok"),
	}, 5*time.Second)
	plug := claudecode.NewWithConfigDir(configDir)

	// Bind the tab so its project directory gets tracked.
	pollExpect(t, plug, claudeTab("tab-w", "claude"))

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

	waitTrigger := func(stage string) {
		t.Helper()
		select {
		case <-triggered:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for watch trigger (%s)", stage)
		}
	}

	// First tick fingerprints the directory and triggers immediately.
	waitTrigger("initial scan")

	// Appending an entry must trigger again.
	appendEntry(t, path, qUserPrompt("second prompt"))
	waitTrigger("append")

	// Creating a new transcript must trigger too.
	writeSession(t, projDir, "c1c10000-0000-4000-8000-0000000000c1", []string{
		qUserPrompt("another tab"),
	}, 0)
	waitTrigger("new session")

	cancel()
	select {
	case <-watchDone:
	case <-time.After(2 * time.Second):
		t.Fatal("StartWatch did not exit after context cancel")
	}
}
