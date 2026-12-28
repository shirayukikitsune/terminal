package shell

import (
	"embed"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"kitsune.com.br/terminal/internal/pty"
)

//go:embed all:scripts
var scriptsFS embed.FS

// Integration manages embedded shell hook files extracted to a temporary runtime directory.
type Integration struct {
	mu      sync.Mutex
	rootDir string
	zshDir  string
	bashRC  string
}

// NewIntegration extracts embedded shell integration scripts into a temporary directory.
func NewIntegration() (*Integration, error) {
	rootDir, err := os.MkdirTemp("", "kitsune-shell-*")
	if err != nil {
		return nil, fmt.Errorf("create temp shell integration dir: %w", err)
	}

	zshDir := filepath.Join(rootDir, "zsh")
	bashDir := filepath.Join(rootDir, "bash")
	if err := os.MkdirAll(zshDir, 0o700); err != nil {
		_ = os.RemoveAll(rootDir)
		return nil, fmt.Errorf("create zsh dir: %w", err)
	}
	if err := os.MkdirAll(bashDir, 0o700); err != nil {
		_ = os.RemoveAll(rootDir)
		return nil, fmt.Errorf("create bash dir: %w", err)
	}

	zshFiles := []string{".zshenv", ".zprofile", ".zshrc", ".zlogin"}
	for _, name := range zshFiles {
		data, err := scriptsFS.ReadFile("scripts/zsh/" + name)
		if err != nil {
			_ = os.RemoveAll(rootDir)
			return nil, fmt.Errorf("read embedded zsh/%s: %w", name, err)
		}
		if err := os.WriteFile(filepath.Join(zshDir, name), data, 0o600); err != nil {
			_ = os.RemoveAll(rootDir)
			return nil, fmt.Errorf("write zsh/%s: %w", name, err)
		}
	}

	bashData, err := scriptsFS.ReadFile("scripts/bash/init.bash")
	if err != nil {
		_ = os.RemoveAll(rootDir)
		return nil, fmt.Errorf("read embedded bash/init.bash: %w", err)
	}
	bashRC := filepath.Join(bashDir, "init.bash")
	if err := os.WriteFile(bashRC, bashData, 0o600); err != nil {
		_ = os.RemoveAll(rootDir)
		return nil, fmt.Errorf("write bash/init.bash: %w", err)
	}

	return &Integration{
		rootDir: rootDir,
		zshDir:  zshDir,
		bashRC:  bashRC,
	}, nil
}

// Close removes the temporary shell integration directory.
func (s *Integration) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rootDir == "" {
		return nil
	}
	err := os.RemoveAll(s.rootDir)
	s.rootDir = ""
	return err
}

// DefaultShell returns the user's preferred shell path on macOS/Unix.
func DefaultShell() string {
	if sh := strings.TrimSpace(os.Getenv("SHELL")); sh != "" {
		if _, err := os.Stat(sh); err == nil {
			return sh
		}
	}
	for _, candidate := range []string{"/bin/zsh", "/bin/bash", "/bin/sh"} {
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return "/bin/zsh"
}

// DefaultDir returns the user's home directory, falling back to "/".
func DefaultDir() string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return home
	}
	return "/"
}

// BuildStartOptions constructs PTY StartOptions with Kitsune shell integration hooks enabled.
func (s *Integration) BuildStartOptions(shellPath, dir string, size pty.Size) pty.StartOptions {
	if shellPath == "" {
		shellPath = DefaultShell()
	}
	if dir == "" {
		dir = DefaultDir()
	}
	if _, err := os.Stat(dir); err != nil {
		dir = DefaultDir()
	}

	baseEnv := filterEnv(os.Environ(), []string{
		"TERM",
		"COLORTERM",
		"TERM_PROGRAM",
		"TERM_PROGRAM_VERSION",
		"KITSUNE_ZDOTDIR",
		"KITSUNE_ORIG_ZDOTDIR",
		"ZDOTDIR",
	})

	env := append(baseEnv,
		"TERM=xterm-256color",
		"COLORTERM=truecolor",
		"TERM_PROGRAM=KitsuneTerminal",
		"TERM_PROGRAM_VERSION=0.1.0",
		"LC_TERMINAL=KitsuneTerminal",
	)

	shellBase := filepath.Base(shellPath)
	var args []string

	switch shellBase {
	case "zsh":
		if origZdotdir := os.Getenv("ZDOTDIR"); origZdotdir != "" {
			env = append(env, "KITSUNE_ORIG_ZDOTDIR="+origZdotdir)
		}
		env = append(env,
			"KITSUNE_ZDOTDIR="+s.zshDir,
			"ZDOTDIR="+s.zshDir,
		)
		args = []string{"-l", "-i"}
	case "bash":
		args = []string{"--rcfile", s.bashRC, "-i"}
	default:
		args = []string{"-l"}
	}

	return pty.StartOptions{
		Command: shellPath,
		Args:    args,
		Dir:     dir,
		Env:     env,
		Size:    size,
	}
}

func filterEnv(environ []string, stripKeys []string) []string {
	strip := make(map[string]struct{}, len(stripKeys))
	for _, k := range stripKeys {
		strip[k] = struct{}{}
	}
	out := make([]string, 0, len(environ))
	for _, kv := range environ {
		k, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if _, found := strip[k]; found {
			continue
		}
		out = append(out, kv)
	}
	return out
}
