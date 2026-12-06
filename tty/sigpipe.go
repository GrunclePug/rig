//go:build linux

package tty

import (
	"errors"
	"io"
	"os"
	"os/signal"
	"sync"
	"syscall"
)

// CatchSIGPIPE registers a signal.Notify handler for SIGPIPE and drains it so
// writes to a closed stdout/stderr pipe return syscall.EPIPE rather than
// terminating the process.
//
// Never use signal.Ignore(syscall.SIGPIPE) in CLIs that spawn subprocesses:
// SIG_IGN is inherited across execve, breaking pipe termination in children
// such as pacman, dpkg, or git. A signal.Notify handler is reset to SIG_DFL by
// the kernel on execve, so child processes keep normal POSIX pipe behavior.
//
// Call the returned stop function (for example via defer) to unregister the
// handler and wait for the drain goroutine to exit. Calling stop multiple times
// is safe.
func CatchSIGPIPE() (stop func()) {
	ch := make(chan os.Signal, 1)
	done := make(chan struct{})
	signal.Notify(ch, syscall.SIGPIPE)

	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			select {
			case <-ch:
			case <-done:
				return
			}
		}
	})

	var once sync.Once
	return func() {
		once.Do(func() {
			signal.Stop(ch)
			close(done)
			wg.Wait()
		})
	}
}

// IsBrokenPipe reports whether err indicates a disconnected pipe or peer socket
// (EPIPE or ECONNRESET).
func IsBrokenPipe(err error) bool {
	return errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET)
}

// SafeWriter wraps an io.Writer so broken-pipe errors (EPIPE, ECONNRESET, and
// os.ErrClosed) are absorbed instead of aborting non-interactive commands when
// an SSH session or downstream consumer disconnects. Once broken, subsequent
// writes succeed silently without hitting the underlying writer.
type SafeWriter struct {
	mu     sync.Mutex
	w      io.Writer
	broken bool
}

// NewSafeWriter returns a SafeWriter around w. A nil w writes to io.Discard.
func NewSafeWriter(w io.Writer) *SafeWriter {
	if w == nil {
		w = io.Discard
	}
	return &SafeWriter{w: w}
}

// Write writes p to the underlying writer unless a broken-pipe error has
// already been observed. Broken-pipe errors latch Broken() to true and return
// len(p), nil. Other errors are returned unchanged.
func (sw *SafeWriter) Write(p []byte) (int, error) {
	sw.mu.Lock()
	defer sw.mu.Unlock()
	if sw.broken {
		return len(p), nil
	}
	n, err := sw.w.Write(p)
	if err != nil {
		if IsBrokenPipe(err) || errors.Is(err, os.ErrClosed) {
			sw.broken = true
			return len(p), nil
		}
		return n, err
	}
	return n, nil
}

// Broken reports whether Write has observed a broken-pipe or closed-writer error.
func (sw *SafeWriter) Broken() bool {
	sw.mu.Lock()
	defer sw.mu.Unlock()
	return sw.broken
}
