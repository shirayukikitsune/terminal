//go:build darwin || linux

package pty

import (
	"fmt"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	creackpty "github.com/creack/pty"
	"golang.org/x/sys/unix"
)

type unixPTY struct {
	cmd    *exec.Cmd
	ptmx   *os.File
	mu     sync.Mutex
	closed bool
}

// Start launches a command attached to a new Unix pseudo-terminal.
func Start(opts StartOptions) (PTY, error) {
	if opts.Command == "" {
		return nil, fmt.Errorf("pty command is required")
	}

	cmd := exec.Command(opts.Command, opts.Args...)
	if opts.Dir != "" {
		cmd.Dir = opts.Dir
	}
	if len(opts.Env) > 0 {
		cmd.Env = opts.Env
	}

	rows := opts.Size.Rows
	cols := opts.Size.Cols
	if rows == 0 {
		rows = 30
	}
	if cols == 0 {
		cols = 100
	}

	ptmx, err := creackpty.StartWithSize(cmd, &creackpty.Winsize{
		Rows: rows,
		Cols: cols,
	})
	if err != nil {
		return nil, fmt.Errorf("start pty: %w", err)
	}

	return &unixPTY{
		cmd:  cmd,
		ptmx: ptmx,
	}, nil
}

func (p *unixPTY) Read(b []byte) (int, error) {
	return p.ptmx.Read(b)
}

func (p *unixPTY) Write(b []byte) (int, error) {
	return p.ptmx.Write(b)
}

func (p *unixPTY) Resize(size Size) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	if size.Rows == 0 || size.Cols == 0 {
		return nil
	}
	return creackpty.Setsize(p.ptmx, &creackpty.Winsize{
		Rows: size.Rows,
		Cols: size.Cols,
	})
}

func (p *unixPTY) Wait() error {
	return p.cmd.Wait()
}

func (p *unixPTY) PID() int {
	if p.cmd != nil && p.cmd.Process != nil {
		return p.cmd.Process.Pid
	}
	return 0
}

func (p *unixPTY) ForegroundPGID() int {
	p.mu.Lock()
	if p.closed || p.ptmx == nil {
		p.mu.Unlock()
		return 0
	}
	fd := int(p.ptmx.Fd())
	pgid, err := unix.IoctlGetInt(fd, unix.TIOCGPGRP)
	p.mu.Unlock()
	if err != nil || pgid < 0 {
		return 0
	}
	return pgid
}

func (p *unixPTY) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	ptmx := p.ptmx
	proc := p.cmd.Process
	p.mu.Unlock()

	// Gracefully signal the process group first so shells and child jobs exit cleanly.
	if proc != nil {
		pid := proc.Pid
		_ = syscall.Kill(-pid, syscall.SIGHUP)
		_ = proc.Signal(syscall.SIGHUP)

		done := make(chan struct{})
		go func() {
			_, _ = proc.Wait()
			close(done)
		}()

		select {
		case <-done:
		case <-time.After(400 * time.Millisecond):
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			_ = proc.Kill()
		}
	}

	if ptmx != nil {
		return ptmx.Close()
	}
	return nil
}
