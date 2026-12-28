//go:build darwin || linux

package pty

import (
	"errors"
	"os/exec"
	"sync"
	"syscall"
	"testing"
	"time"
)

// TestCloseThenWaitSingleFlight protects the shutdown contract that Close's
// helper and any later Wait callers (the manager's readLoop) observe one
// shared wait result. Before the single-flight fix, Close reaped the process
// via os.Process.Wait while a subsequent Wait got ECHILD instead of the real
// signal-based exit status — silently reporting exit code 0.
func TestCloseThenWaitSingleFlight(t *testing.T) {
	proc, err := Start(StartOptions{
		Command: "sleep",
		Args:    []string{"30"},
		Size:    Size{Rows: 10, Cols: 40},
	})
	if err != nil {
		t.Fatalf("start pty: %v", err)
	}

	if err := proc.Close(); err != nil {
		t.Fatalf("close pty: %v", err)
	}

	// Wait after Close must promptly return the shared signal-based result:
	// not block for the full sleep duration, and not a bare ECHILD error.
	waitDone := make(chan error, 1)
	go func() { waitDone <- proc.Wait() }()
	select {
	case err := <-waitDone:
		if err == nil {
			t.Fatal("expected non-nil wait error after SIGHUP shutdown")
		}
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			t.Fatalf("expected *exec.ExitError from signaled process, got %T: %v", err, err)
		}
		ws, ok := ee.Sys().(syscall.WaitStatus)
		if !ok || !ws.Signaled() {
			t.Fatalf("expected process terminated by signal, got %+v", ee)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Wait blocked after Close (single-flight wait result not shared)")
	}

	// Concurrent waiters must all observe the same stored result.
	const callers = 8
	results := make(chan error, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results <- proc.Wait()
		}()
	}
	wg.Wait()
	close(results)
	for err := range results {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			t.Fatalf("concurrent Wait got non-ExitError result: %v", err)
		}
	}
}
