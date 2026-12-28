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
