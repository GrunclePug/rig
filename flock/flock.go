//go:build linux

// Package flock provides Linux advisory file locking with EINTR retry,
// O_NOFOLLOW/O_NONBLOCK regular-file hardening, and context-aware acquisition.
//
// Lock files are never unlinked on Close to avoid inode-split races across
// concurrent processes. The kernel automatically releases flock(2) locks if
// the holding process exits or crashes.
package flock

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// ErrBusy is returned when a non-blocking lock acquisition (or timed retry)
// cannot acquire the lock because another open file description holds it.
var ErrBusy = errors.New("lock held by another process")

const pollInterval = 25 * time.Millisecond

// Lock holds an acquired advisory flock(2). Keep the Lock reachable for the
// full lifetime of the critical section and release it with Close.
type Lock struct {
	f *os.File
}

// File returns the underlying open lock file, or nil if the lock has been
// closed. Callers that need to pass an inherited lock descriptor to a child
// process can read it here.
func (l *Lock) File() *os.File {
	if l == nil {
		return nil
	}
	return l.f
}

// Close releases the flock and closes the underlying file descriptor. Calling
// Close on a nil Lock or more than once is a no-op.
func (l *Lock) Close() error {
	if l == nil || l.f == nil {
		return nil
	}
	f := l.f
	l.f = nil
	unlockErr := flockFile(f, syscall.LOCK_UN)
	closeErr := f.Close()
	if closeErr != nil {
		return closeErr
	}
	return unlockErr
}

// Acquire takes a non-blocking exclusive flock on path, creating missing parent
// directories (mode 0700) and the lock file (mode 0600) if needed. Symlinks and
// non-regular files (such as FIFOs) are rejected. Returns an error wrapping
// ErrBusy if the lock is already held.
func Acquire(path string) (*Lock, error) {
	f, info, err := openExclusive(path)
	if err != nil {
		return nil, err
	}
	if err := flockFile(f, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if isWouldBlock(err) {
			return nil, fmt.Errorf("%w: %s", ErrBusy, path)
		}
		return nil, fmt.Errorf("flock %s: %w", path, err)
	}
	if err := tightenMode(f, info, path); err != nil {
		_ = flockFile(f, syscall.LOCK_UN)
		_ = f.Close()
		return nil, err
	}
	return &Lock{f: f}, nil
}

// AcquireShared takes a non-blocking shared flock on an existing regular file
// at path without creating it. Returns an error wrapping os.ErrNotExist if path
// does not exist, or wrapping ErrBusy if an exclusive lock is currently held.
func AcquireShared(path string) (*Lock, error) {
	f, err := openReadOnly(path)
	if err != nil {
		return nil, err
	}
	if err := flockFile(f, syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if isWouldBlock(err) {
			return nil, fmt.Errorf("%w: %s", ErrBusy, path)
		}
		return nil, fmt.Errorf("flock shared %s: %w", path, err)
	}
	return &Lock{f: f}, nil
}

// AcquireBlocking waits until an exclusive flock on path is acquired, retrying
// automatically on EINTR. Prefer AcquireContext when cancellation is needed.
func AcquireBlocking(path string) (*Lock, error) {
	f, info, err := openExclusive(path)
	if err != nil {
		return nil, err
	}
	if err := flockFile(f, syscall.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("flock %s: %w", path, err)
	}
	if err := tightenMode(f, info, path); err != nil {
		_ = flockFile(f, syscall.LOCK_UN)
		_ = f.Close()
		return nil, err
	}
	return &Lock{f: f}, nil
}

// AcquireContext waits until an exclusive flock on path is acquired or ctx is
// canceled. It checks ctx before opening the file and polls with non-blocking
// flock calls so cancellation never leaks a blocked OS thread.
func AcquireContext(ctx context.Context, path string) (*Lock, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f, info, err := openExclusive(path)
	if err != nil {
		return nil, err
	}

	err = flockFile(f, syscall.LOCK_EX|syscall.LOCK_NB)
	if err == nil {
		if err := tightenMode(f, info, path); err != nil {
			_ = flockFile(f, syscall.LOCK_UN)
			_ = f.Close()
			return nil, err
		}
		return &Lock{f: f}, nil
	}
	if !isWouldBlock(err) {
		_ = f.Close()
		return nil, fmt.Errorf("flock %s: %w", path, err)
	}

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, ctx.Err()
		case <-ticker.C:
		}
		if err := ctx.Err(); err != nil {
			_ = f.Close()
			return nil, err
		}
		err = flockFile(f, syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			if err := tightenMode(f, info, path); err != nil {
				_ = flockFile(f, syscall.LOCK_UN)
				_ = f.Close()
				return nil, err
			}
			return &Lock{f: f}, nil
		}
		if !isWouldBlock(err) {
			_ = f.Close()
			return nil, fmt.Errorf("flock %s: %w", path, err)
		}
	}
}

// AcquireRetry attempts to acquire an exclusive flock on path, retrying for up
// to timeout on contention so a concurrent shared-lock probe (such as IsHeld)
// does not cause a spurious ErrBusy. Returns an error wrapping ErrBusy if the
// lock is still held when timeout expires.
func AcquireRetry(path string, timeout time.Duration) (*Lock, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	l, err := AcquireContext(ctx, path)
	if errors.Is(err, context.DeadlineExceeded) {
		return nil, fmt.Errorf("%w: %s", ErrBusy, path)
	}
	return l, err
}

// IsHeld reports whether an exclusive flock is currently held on path. It uses
// a non-blocking shared lock probe so concurrent IsHeld callers do not block
// each other, and never creates missing files or follows symlinks.
func IsHeld(path string) bool {
	f, err := openReadOnly(path)
	if err != nil {
		return false
	}
	defer f.Close()

	err = flockFile(f, syscall.LOCK_SH|syscall.LOCK_NB)
	if err != nil {
		return isWouldBlock(err)
	}
	_ = flockFile(f, syscall.LOCK_UN)
	return false
}

func openExclusive(path string) (*os.File, os.FileInfo, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, nil, fmt.Errorf("create lock dir for %s: %w", path, err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, nil, fmt.Errorf("open lock %s: %w", path, err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, fmt.Errorf("stat lock %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, fmt.Errorf("lock path %s is not a regular file", path)
	}
	return f, info, nil
}

func openReadOnly(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("open lock %s: %w", path, err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("stat lock %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, fmt.Errorf("lock path %s is not a regular file", path)
	}
	return f, nil
}

func tightenMode(f *os.File, info os.FileInfo, path string) error {
	if info.Mode().Perm() == 0o600 {
		return nil
	}
	if err := f.Chmod(0o600); err != nil {
		return fmt.Errorf("chmod lock %s: %w", path, err)
	}
	return nil
}

func flockFile(f *os.File, how int) error {
	rc, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var flockErr error
	if err := rc.Control(func(fd uintptr) {
		for {
			flockErr = syscall.Flock(int(fd), how)
			if !errors.Is(flockErr, syscall.EINTR) {
				return
			}
		}
	}); err != nil {
		return err
	}
	return flockErr
}

func isWouldBlock(err error) bool {
	return errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN)
}
