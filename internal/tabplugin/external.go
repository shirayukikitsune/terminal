package tabplugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxExternalStdoutBytes = 64 * 1024
	defaultExtPollMs       = 2000
	minExtPollMs           = 500
	defaultExtTimeoutMs    = 1500
	maxExtBackoff          = 30 * time.Second
)

// ExternalManifest is the JSON schema for ~/.config/kitsune-terminal/plugins/<name>/plugin.json.
type ExternalManifest struct {
	ID             string        `json:"id"`
	Name           string        `json:"name"`
	Enabled        *bool         `json:"enabled,omitempty"`
	Match          ExternalMatch `json:"match"`
	Command        []string      `json:"command"`
	PollIntervalMs int           `json:"pollIntervalMs,omitempty"`
	TimeoutMs      int           `json:"timeoutMs,omitempty"`
}

// ExternalMatch configures when an external plugin activates for a tab.
type ExternalMatch struct {
	Programs     []string `json:"programs,omitempty"`
	CommandRegex string   `json:"commandRegex,omitempty"`
	TitleRegex   string   `json:"titleRegex,omitempty"`
}

// DefaultPluginsDir returns the default user plugins directory
// ($XDG_CONFIG_HOME/kitsune-terminal/plugins or ~/.config/kitsune-terminal/plugins).
func DefaultPluginsDir() string {
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(xdg, "kitsune-terminal", "plugins")
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".config", "kitsune-terminal", "plugins")
}

// LoadExternalPlugins scans dir for subdirectories containing plugin.json manifests.
// A missing directory is not treated as an error; invalid manifests are logged and skipped.
func LoadExternalPlugins(dir string) ([]Plugin, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read plugins dir %q: %w", dir, err)
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Name() < entries[j].Name()
	})

	plugins := make([]Plugin, 0)
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pluginDir := filepath.Join(dir, entry.Name())
		manifestPath := filepath.Join(pluginDir, "plugin.json")
		data, err := os.ReadFile(manifestPath)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				log.Printf("tabplugin: failed to read %s: %v", manifestPath, err)
			}
			continue
		}
		p, err := parseExternalPlugin(pluginDir, manifestPath, data)
		if err != nil {
			log.Printf("tabplugin: skipping invalid plugin %s: %v", manifestPath, err)
			continue
		}
		plugins = append(plugins, p)
	}
	return plugins, nil
}

type externalPlugin struct {
	id           string
	name         string
	manifestPath string
	pluginDir    string
	enabled      bool
	programs     map[string]struct{}
	programList  []string
	cmdRe        *regexp.Regexp
	titleRe      *regexp.Regexp
	command      []string
	pollInterval time.Duration
	timeout      time.Duration

	mu        sync.Mutex
	failures  int
	nextTryAt time.Time
}

func parseExternalPlugin(pluginDir, manifestPath string, data []byte) (*externalPlugin, error) {
	var m ExternalManifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("parse json: %w", err)
	}
	m.ID = strings.TrimSpace(m.ID)
	if m.ID == "" {
		return nil, fmt.Errorf("manifest missing required 'id'")
	}
	if len(m.Command) == 0 || strings.TrimSpace(m.Command[0]) == "" {
		return nil, fmt.Errorf("manifest %q missing required 'command'", m.ID)
	}
	if len(m.Match.Programs) == 0 && m.Match.CommandRegex == "" && m.Match.TitleRegex == "" {
		return nil, fmt.Errorf("manifest %q must define at least one match rule", m.ID)
	}

	var cmdRe *regexp.Regexp
	if m.Match.CommandRegex != "" {
		var err error
		cmdRe, err = regexp.Compile(m.Match.CommandRegex)
		if err != nil {
			return nil, fmt.Errorf("invalid commandRegex: %w", err)
		}
	}
	var titleRe *regexp.Regexp
	if m.Match.TitleRegex != "" {
		var err error
		titleRe, err = regexp.Compile(m.Match.TitleRegex)
		if err != nil {
			return nil, fmt.Errorf("invalid titleRegex: %w", err)
		}
	}

	enabled := true
	if m.Enabled != nil {
		enabled = *m.Enabled
	}

	name := strings.TrimSpace(m.Name)
	if name == "" {
		name = m.ID
	}

	pollMs := m.PollIntervalMs
	if pollMs <= 0 {
		pollMs = defaultExtPollMs
	}
	if pollMs < minExtPollMs {
		pollMs = minExtPollMs
	}
	timeoutMs := m.TimeoutMs
	if timeoutMs <= 0 {
		timeoutMs = defaultExtTimeoutMs
	}

	programs := make(map[string]struct{}, len(m.Match.Programs))
	programList := make([]string, 0, len(m.Match.Programs))
	for _, pr := range m.Match.Programs {
		norm := strings.ToLower(strings.TrimSpace(pr))
		if norm == "" {
			continue
		}
		if _, dup := programs[norm]; !dup {
			programs[norm] = struct{}{}
			programList = append(programList, norm)
		}
	}

	// Resolve relative executable path against the plugin directory.
	resolvedCmd := append([]string(nil), m.Command...)
	execPath := resolvedCmd[0]
	if strings.HasPrefix(execPath, "./") || strings.HasPrefix(execPath, "../") ||
		(strings.ContainsRune(execPath, filepath.Separator) && !filepath.IsAbs(execPath)) {
		resolvedCmd[0] = filepath.Join(pluginDir, execPath)
	}

	return &externalPlugin{
		id:           m.ID,
		name:         name,
		manifestPath: manifestPath,
		pluginDir:    pluginDir,
		enabled:      enabled,
		programs:     programs,
		programList:  programList,
		cmdRe:        cmdRe,
		titleRe:      titleRe,
		command:      resolvedCmd,
		pollInterval: time.Duration(pollMs) * time.Millisecond,
		timeout:      time.Duration(timeoutMs) * time.Millisecond,
	}, nil
}

func (p *externalPlugin) ID() string {
	return p.id
}

func (p *externalPlugin) Info() PluginInfo {
	return PluginInfo{
		ID:       p.id,
		Name:     p.name,
		Source:   "external",
		Path:     p.manifestPath,
		Enabled:  p.enabled,
		Programs: append([]string(nil), p.programList...),
	}
}

func (p *externalPlugin) PollInterval() time.Duration {
	return p.pollInterval
}

func (p *externalPlugin) Match(tab TabContext) bool {
	if !p.enabled {
		return false
	}
	if len(p.programs) > 0 {
		if _, ok := p.programs[strings.ToLower(tab.Program)]; ok {
			return true
		}
	}
	if p.cmdRe != nil && tab.Command != "" && p.cmdRe.MatchString(tab.Command) {
		return true
	}
	if p.titleRe != nil && tab.TerminalTitle != "" && p.titleRe.MatchString(tab.TerminalTitle) {
		return true
	}
	return false
}

func (p *externalPlugin) Poll(ctx context.Context, tab TabContext) (*TabIndicator, error) {
	p.mu.Lock()
	if !p.nextTryAt.IsZero() && time.Now().Before(p.nextTryAt) {
		p.mu.Unlock()
		return nil, errors.New("external plugin in backoff")
	}
	p.mu.Unlock()

	runCtx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()

	stdinBytes, err := json.Marshal(tab)
	if err != nil {
		return nil, err
	}

	cmd := exec.CommandContext(runCtx, p.command[0], p.command[1:]...)
	cmd.Dir = p.pluginDir
	cmd.Stdin = bytes.NewReader(stdinBytes)
	cmd.Env = append(os.Environ(),
		"KITSUNE_TAB_ID="+tab.TabID,
		"KITSUNE_PROGRAM="+tab.Program,
		"KITSUNE_COMMAND="+tab.Command,
		"KITSUNE_CWD="+tab.CWD,
		"KITSUNE_SHELL_PID="+strconv.Itoa(tab.ShellPID),
		"KITSUNE_FG_PGID="+strconv.Itoa(tab.ForegroundPGID),
		"KITSUNE_TERMINAL_TITLE="+tab.TerminalTitle,
		"KITSUNE_TAB_CUSTOM_TITLE="+strconv.FormatBool(tab.CustomTitle),
	)

	var stdout limitedBuffer
	stdout.limit = maxExternalStdoutBytes
	var stderr limitedBuffer
	stderr.limit = 4096
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		p.recordFailure()
		return nil, fmt.Errorf("external plugin %q failed: %w (stderr: %s)", p.id, err, strings.TrimSpace(stderr.String()))
	}

	raw := bytes.TrimSpace(stdout.Bytes())
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		p.recordSuccess()
		return nil, nil
	}

	var ind TabIndicator
	if err := json.Unmarshal(raw, &ind); err != nil {
		p.recordFailure()
		return nil, fmt.Errorf("external plugin %q invalid JSON: %w", p.id, err)
	}
	ind.PluginID = p.id
	p.recordSuccess()
	return &ind, nil
}

func (p *externalPlugin) recordFailure() {
	p.mu.Lock()
	p.failures++
	backoff := time.Duration(p.failures) * p.pollInterval
	if backoff > maxExtBackoff {
		backoff = maxExtBackoff
	}
	p.nextTryAt = time.Now().Add(backoff)
	p.mu.Unlock()
}

func (p *externalPlugin) recordSuccess() {
	p.mu.Lock()
	p.failures = 0
	p.nextTryAt = time.Time{}
	p.mu.Unlock()
}

type limitedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.buf.Len() < b.limit {
		rem := b.limit - b.buf.Len()
		if len(p) > rem {
			_, _ = b.buf.Write(p[:rem])
		} else {
			_, _ = b.buf.Write(p)
		}
	}
	// Always report full write so child processes don't fail with EPIPE on oversized output.
	return len(p), nil
}

func (b *limitedBuffer) Bytes() []byte {
	return b.buf.Bytes()
}

func (b *limitedBuffer) String() string {
	return b.buf.String()
}

var _ io.Writer = (*limitedBuffer)(nil)
