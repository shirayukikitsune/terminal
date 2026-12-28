# Kitsune Terminal

A macOS-first, block-based terminal GUI built with **Go + Wails v3** and **React + TypeScript**.

## Features

- **Vertical Tabs**: Collapsible vertical tab sidebar with live status indicators (starting, idle, running, exited, last exit status), inline double-click rename, working directory subtitle, and keyboard shortcuts (`⌘T`, `⌘W`, `⌘1`–`⌘9`, `⌘⇧[` / `⌘⇧]`, `⌘B`).
- **Collapsible Command Blocks**: Every command submitted from the dedicated bottom input bar creates its own block card with:
  - Click-to-collapse / expand (individual blocks or **Collapse All** / **Expand All**)
  - Metadata: exit code badge, duration, working directory, timestamp
  - Actions: **Copy Command**, **Copy Output** (plain text, ANSI-stripped), **Re-run**, **Delete**, and **Stop (`Ctrl+C`)** while running
- **Persistent Shell Sessions + Interactive / Fullscreen TUI Support**: Each tab runs a persistent `zsh` or `bash` login shell inside a Unix PTY with OSC 133 / OSC 7 shell integration hooks. Interactive prompts (`sudo`, `read`, `git add -p`) stream live inside `@xterm/xterm`, and fullscreen apps (`vim`, `htop`, `less`, `ssh`) automatically expand into fullscreen alternate-screen mode.
- **Session Persistence**: Open vertical tabs, working directories, command blocks, and collapse states are saved to SQLite (`~/Library/Application Support/KitsuneTerminal/state.db`) and restored across restarts.
- **Tab Indicator Plugins**: Program-aware vertical tab indicators with built-in plugins (**OpenCode** — live working/idle/needs-input state, active subagent count, and cost/token usage; **Claude Code** — working/thinking/running-tool/approval-needed state, plan-mode flag, and cost/token/lines-changed usage) plus user-extensible script plugins in `~/.config/kitsune-terminal/plugins/<name>/plugin.json`.

### Writing External Tab Plugins

Place a directory containing `plugin.json` inside `~/.config/kitsune-terminal/plugins/<name>/`:

```json
{
  "id": "my-tool",
  "name": "My Tool",
  "match": {
    "programs": ["my-tool"]
  },
  "command": ["./poll.sh"],
  "pollIntervalMs": 2000,
  "timeoutMs": 1500
}
```

Kitsune invokes `command` with the tab context JSON on `stdin` (and `KITSUNE_*` environment variables) and expects a `TabIndicator` JSON object on `stdout` (or empty/`null` to clear):

```json
{
  "state": "working",
  "summary": "Working",
  "collapsedBadge": "2",
  "badges": [
    { "id": "status", "icon": "activity", "label": "Working", "tone": "accent" },
    { "id": "jobs", "icon": "bot", "label": "2 jobs", "tone": "info" }
  ],
  "tooltip": "Detailed hover info"
}
```

### OpenCode tab correlation

The built-in OpenCode plugin maps each tab to a session via (in order) an
explicit `--session`/`-s` flag, an OSC 0/2 terminal-title match, a switch
hint, the tab's own previously claimed session, or the best unclaimed session
in the tab's working directory (active first, otherwise newest). Sessions are
*claimed* per tab, so two tabs running OpenCode in the same directory bind
different sessions instead of mirroring the newest one, and a tab with no
free session to claim (e.g. a fresh instance on the landing screen) shows a
neutral "Ready" indicator rather than another tab's session. Claims are
released as soon as a tab stops running OpenCode, when its session vanishes,
or immediately on the service's `session.deleted` event. Two tabs can still
legitimately share one session — when launched with the same `--session` id
or when their terminal titles match the same session.

The plugin also follows the TUI switching sessions. The TUIs do not retitle
the terminal when switching internal session tabs, and new sessions keep a
`New session - <timestamp>` placeholder title until their first prompt
generates a real one, so three signals cooperate: a specific→generic
terminal-title transition means "the TUI left its titled session" and
re-resolves; a `session.created` / `tui.session.select` event is a switch
hint naming the new session; and a session activation (`session.status`
busy, `session.execution.started`, `session.step.started` — a prompt or step
running — or `session.viewed`, the session the TUI is displaying) overrides
even a specific terminal title, which may be stale after a tab switch.
In-directory hints are actionable only when a single OpenCode tab runs in
that directory, since the events cannot say which TUI switched. A hint
naming a session in *another* directory — the TUI switched its whole
location, e.g. to an opencode worktree tab — is followed only by the
single OpenCode tab overall: the session is fetched and displayed without a
claim (claims stay directory-scoped) and stays bound until a later switch
supersedes it. Fallback titles are never surfaced as tab titles or in
tooltips, and an empty suggestion reverts the tab title to the command's
app name. See `resolveSession` in `internal/tabplugin/opencode/plugin.go`
for the full ladder.

### Claude Code tab correlation

The built-in Claude Code plugin works from the session transcripts the CLI
appends under `~/.claude/projects/<sanitized-cwd>/<session-id>.jsonl` (there
is no local service API to query). The project directory name is the cwd with
every non-alphanumeric character replaced by `-`; `$CLAUDE_CONFIG_DIR` is
honored. Only the trailing window of a transcript is parsed, so even
hundreds-of-megabytes sessions cost a couple of milliseconds per poll, and an
mtime fingerprint watch refreshes indicators near-instantly between polls.

Each tab maps to a session via (in order) an explicit `--resume`/`-r` flag, a
`--continue`/`-c` flag (newest session), an OSC 0/2 terminal-title match, the
tab's own previously claimed session, or the best unclaimed *live* session in
the tab's working directory — live meaning the transcript was modified within
the last 90 seconds. That liveness rule is what keeps a fresh `claude` tab
(showing the prompt screen) from binding — and stickily keeping — yesterday's
session: it reports a neutral "Ready" indicator until its own transcript
appears.

State comes from the tail of the transcript: a user entry with no response
yet means "Thinking", a tool call whose `call-started` entry exists means
"Running <tool>", a tool call with neither `call-started` nor `tool_result`
means "Approval needed" (attention), and a terminal assistant entry means
"Idle" (including Claude Code's synthetic `stop_sequence` entries for API or
auth failures). Usage badges (cost, tokens, lines added/removed) come from the
trailing `cost-state` entry. See `resolveSession` and `deriveState` in
`internal/tabplugin/claudecode/plugin.go`.

## Development

Ensure Go 1.26+, Node.js, and `wails3` are installed:

```bash
go install github.com/wailsapp/wails/v3/cmd/wails3@latest
```

Run in development mode (hot reload):

```bash
wails3 dev
```

Build and run the compiled binary:

```bash
cd frontend && npm run build && cd ..
go build -o bin/kitsune-terminal .
./bin/kitsune-terminal
```

Run backend tests:

```bash
go test -race ./...
```

## License

Released under the [MIT License](LICENSE).
