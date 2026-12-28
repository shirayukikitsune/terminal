package pty

import "io"

// Size represents terminal dimensions in rows and columns.
type Size struct {
	Rows uint16
	Cols uint16
}

// StartOptions configures a spawned PTY process.
type StartOptions struct {
	Command string
	Args    []string
	Dir     string
	Env     []string
	Size    Size
}

// PTY abstracts a pseudo-terminal backed shell process.
type PTY interface {
	io.ReadWriteCloser
	Resize(size Size) error
	Wait() error
	PID() int
	ForegroundPGID() int
}
