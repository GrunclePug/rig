//go:build linux

package flock

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestAcquireContentionAndClose(t *testing.T) {
	dir := t.TempDir()
	lockPath := filepath.Join(dir, "sub", "app.lock")

	if IsHeld(lockPath) {
		t.Fatal("IsHeld = true before acquire, want false")
	}

	l, err := Acquire(lockPath)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	if l.File() == nil {
		t.Fatal("File() = nil while lock held")
	}
	if !IsHeld(lockPath) {
		t.Fatal("IsHeld = false while held, want true")
	}
	if _, err := Acquire(lockPath); !errors.Is(err, ErrBusy) {
		t.Fatalf("second Acquire = %v, want ErrBusy", err)
	}
	if _, err := AcquireShared(lockPath); !errors.Is(err, ErrBusy) {
		t.Fatalf("AcquireShared while exclusive held = %v, want ErrBusy", err)
	}

	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if l.File() != nil {
		t.Fatal("File() != nil after Close")
	}
	// Double-close and nil-close must be safe no-ops.
	if err := l.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	var nilLock *Lock
	if err := nilLock.Close(); err != nil || nilLock.File() != nil {
		t.Fatalf("nil Lock Close/File unexpected result: err=%v file=%v", err, nilLock.File())
	}
	if IsHeld(lockPath) {
		t.Fatal("IsHeld = true after Close, want false")
	}
}

func TestSharedLocksAndModeTightening(t *testing.T) {
	dir := t.TempDir()
	lockPath := filepath.Join(dir, "shared.lock")

	// AcquireShared does not create missing files.
	if _, err := AcquireShared(lockPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("AcquireShared(missing) = %v, want os.ErrNotExist", err)
	}

	// Pre-create with permissive mode 0644; Acquire must tighten to 0600.
	if err := os.WriteFile(lockPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	ex, err := Acquire(lockPath)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	info, err := os.Stat(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode after Acquire = %o, want 0600", info.Mode().Perm())
	}
	if err := ex.Close(); err != nil {
		t.Fatal(err)
	}

	// Multiple shared locks coexist and do not make IsHeld report true.
	s1, err := AcquireShared(lockPath)
	if err != nil {
		t.Fatalf("AcquireShared #1: %v", err)
	}
	defer s1.Close()

	s2, err := AcquireShared(lockPath)
	if err != nil {
		t.Fatalf("AcquireShared #2: %v", err)
	}
	defer s2.Close()

	if IsHeld(lockPath) {
		t.Fatal("IsHeld = true when only shared locks are held, want false")
	}
	if _, err := Acquire(lockPath); !errors.Is(err, ErrBusy) {
		t.Fatalf("Acquire while shared held = %v, want ErrBusy", err)
	}
}

func TestHardeningRejectsSymlinkFIFOAndDir(t *testing.T) {
	dir := t.TempDir()

	// Symlink rejected (O_NOFOLLOW).
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	sym := filepath.Join(dir, "sym.lock")
	if err := os.Symlink(target, sym); err != nil {
		t.Fatal(err)
	}
	if _, err := Acquire(sym); err == nil {
		t.Fatal("Acquire(symlink) succeeded, want error")
	}
	if _, err := AcquireShared(sym); err == nil {
		t.Fatal("AcquireShared(symlink) succeeded, want error")
	}
	if IsHeld(sym) {
		t.Fatal("IsHeld(symlink) = true, want false")
	}

	// FIFO rejected immediately without hanging (O_NONBLOCK + IsRegular).
	fifo := filepath.Join(dir, "fifo.lock")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Acquire(fifo); err == nil {
		t.Fatal("Acquire(fifo) succeeded, want error")
	}
	if _, err := AcquireShared(fifo); err == nil {
		t.Fatal("AcquireShared(fifo) succeeded, want error")
	}
	if IsHeld(fifo) {
		t.Fatal("IsHeld(fifo) = true, want false")
	}

	// Directory rejected.
	subDir := filepath.Join(dir, "adir")
	if err := os.Mkdir(subDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Acquire(subDir); err == nil {
		t.Fatal("Acquire(dir) succeeded, want error")
	}
}

func TestAcquireContextRetryAndBlocking(t *testing.T) {
	dir := t.TempDir()
	lockPath := filepath.Join(dir, "ctx.lock")

	// Pre-canceled context fails immediately without acquiring or creating the lock.
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := AcquireContext(canceled, lockPath); !errors.Is(err, context.Canceled) {
		t.Fatalf("AcquireContext(canceled) = %v, want context.Canceled", err)
	}
	if _, err := os.Stat(lockPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pre-canceled AcquireContext created lock file: err=%v", err)
	}

	// Hold exclusive lock, verify AcquireContext cancels cleanly.
	first, err := Acquire(lockPath)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}

	waitCtx, waitCancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer waitCancel()
	if _, err := AcquireContext(waitCtx, lockPath); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("AcquireContext timeout = %v, want DeadlineExceeded", err)
	}

	// AcquireRetry maps timeout to ErrBusy.
	if _, err := AcquireRetry(lockPath, 60*time.Millisecond); !errors.Is(err, ErrBusy) {
		t.Fatalf("AcquireRetry timeout = %v, want ErrBusy", err)
	}

	// Release shortly so AcquireRetry succeeds.
	go func() {
		time.Sleep(40 * time.Millisecond)
		_ = first.Close()
	}()
	second, err := AcquireRetry(lockPath, 500*time.Millisecond)
	if err != nil {
		t.Fatalf("AcquireRetry after release: %v", err)
	}

	// AcquireBlocking waits until second releases.
	done := make(chan struct{})
	var third *Lock
	var blockErr error
	go func() {
		defer close(done)
		third, blockErr = AcquireBlocking(lockPath)
	}()
	time.Sleep(40 * time.Millisecond)
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	<-done
	if blockErr != nil {
		t.Fatalf("AcquireBlocking: %v", blockErr)
	}
	if err := third.Close(); err != nil {
		t.Fatal(err)
	}
}
