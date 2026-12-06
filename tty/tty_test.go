//go:build linux

package tty

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"unsafe"
)

func TestIsTerminalNonTerminals(t *testing.T) {
	if IsTerminal(nil) {
		t.Error("IsTerminal(nil) = true, want false")
	}
	if IsTerminalFD(^uintptr(0)) {
		t.Error("IsTerminalFD(invalid) = true, want false")
	}

	// /dev/null is a character device (ModeCharDevice == true) but NOT a TTY.
	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer devNull.Close()
	fi, err := devNull.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&os.ModeCharDevice == 0 {
		t.Fatalf("expected %s to report ModeCharDevice", os.DevNull)
	}
	if IsTerminal(devNull) {
		t.Errorf("IsTerminal(%s) = true, want false (TCGETS must not false-positive on char devices)", os.DevNull)
	}

	// Regular file is not a terminal.
	reg, err := os.Create(filepath.Join(t.TempDir(), "regular"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	if IsTerminal(reg) {
		t.Error("IsTerminal(regular file) = true, want false")
	}

	// Closed file is not a terminal.
	closedFile, err := os.Create(filepath.Join(t.TempDir(), "closed"))
	if err != nil {
		t.Fatal(err)
	}
	_ = closedFile.Close()
	if IsTerminal(closedFile) {
		t.Error("IsTerminal(closed) = true, want false")
	}

	// Pipe ends are not terminals.
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()
	defer pw.Close()
	if IsTerminal(pr) || IsTerminal(pw) {
		t.Error("IsTerminal(pipe) = true, want false")
	}
}

func TestIsTerminalRealPTY(t *testing.T) {
	// Open a real Linux pseudoterminal pair via /dev/ptmx + TIOCSPTLCK + TIOCGPTN.
	const (
		tiocsptlck = 0x40045431
		tiocgptn   = 0x80045430
	)
	ptmx, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skipf("cannot open /dev/ptmx in this environment: %v", err)
	}
	defer ptmx.Close()

	var unlock int32
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, ptmx.Fd(), tiocsptlck, uintptr(unsafe.Pointer(&unlock))); errno != 0 {
		t.Skipf("TIOCSPTLCK failed: %v", errno)
	}
	var ptsNum uint32
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, ptmx.Fd(), tiocgptn, uintptr(unsafe.Pointer(&ptsNum))); errno != 0 {
		t.Skipf("TIOCGPTN failed: %v", errno)
	}
	ptsPath := fmt.Sprintf("/dev/pts/%d", ptsNum)
	slave, err := os.OpenFile(ptsPath, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("cannot open %s: %v", ptsPath, err)
	}
	defer slave.Close()

	if !IsTerminal(ptmx) {
		t.Error("IsTerminal(pty master) = false, want true")
	}
	if !IsTerminal(slave) {
		t.Errorf("IsTerminal(%s) = false, want true", ptsPath)
	}
}

func TestCatchSIGPIPEAndChildDoesNotInheritSIGIGN(t *testing.T) {
	stop := CatchSIGPIPE()
	defer stop()

	// Writing to a closed pipe yields EPIPE instead of killing the process.
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_ = pr.Close()
	defer pw.Close()

	_, err = pw.Write([]byte("hello"))
	if !IsBrokenPipe(err) {
		t.Fatalf("write to closed pipe err = %v, want EPIPE", err)
	}

	// Verify a spawned child process does NOT have SIGPIPE ignored in /proc/self/status.
	// Signal 13 (SIGPIPE) corresponds to bit 12 (1 << 12 = 0x1000) in SigIgn.
	out, err := exec.Command("/bin/sh", "-c", "grep '^SigIgn:' /proc/self/status").Output()
	if err != nil {
		t.Fatalf("inspect child SigIgn: %v", err)
	}
	fields := strings.Fields(string(out))
	if len(fields) != 2 {
		t.Fatalf("unexpected SigIgn line: %q", string(out))
	}
	mask, err := strconv.ParseUint(fields[1], 16, 64)
	if err != nil {
		t.Fatalf("parse SigIgn %q: %v", fields[1], err)
	}
	const sigpipeBit = uint64(1) << (13 - 1)
	if mask&sigpipeBit != 0 {
		t.Fatalf("child inherited SIG_IGN for SIGPIPE (SigIgn=%016x)", mask)
	}

	// Repeated stop() must be safe.
	stop()
	stop()
}

type stubWriter struct {
	mu    sync.Mutex
	calls int
	err   error
	buf   bytes.Buffer
}

func (s *stubWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if s.err != nil {
		return 0, s.err
	}
	return s.buf.Write(p)
}

func TestSafeWriter(t *testing.T) {
	// Nil writer discards safely.
	nilSW := NewSafeWriter(nil)
	if n, err := nilSW.Write([]byte("abc")); err != nil || n != 3 || nilSW.Broken() {
		t.Fatalf("nil SafeWriter = (%d, %v, broken=%v)", n, err, nilSW.Broken())
	}

	// Normal writes pass through.
	okW := &stubWriter{}
	sw := NewSafeWriter(okW)
	if _, err := sw.Write([]byte("hello")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if okW.buf.String() != "hello" || sw.Broken() {
		t.Fatalf("got %q broken=%v", okW.buf.String(), sw.Broken())
	}

	// Broken-pipe errors latch broken state and absorb subsequent writes.
	for _, pipeErr := range []error{syscall.EPIPE, syscall.ECONNRESET, os.ErrClosed} {
		w := &stubWriter{err: pipeErr}
		psw := NewSafeWriter(w)
		if n, err := psw.Write([]byte("one")); err != nil || n != 3 {
			t.Fatalf("err=%v: Write #1 = (%d, %v)", pipeErr, n, err)
		}
		if !psw.Broken() {
			t.Fatalf("err=%v: Broken() = false, want true", pipeErr)
		}
		if n, err := psw.Write([]byte("two")); err != nil || n != 3 {
			t.Fatalf("err=%v: Write #2 = (%d, %v)", pipeErr, n, err)
		}
		if w.calls != 1 {
			t.Fatalf("err=%v: underlying writer called %d times after latch, want 1", pipeErr, w.calls)
		}
	}

	// Non-pipe errors propagate without latching broken.
	otherErr := errors.New("disk full")
	w := &stubWriter{err: otherErr}
	osw := NewSafeWriter(w)
	if _, err := osw.Write([]byte("x")); !errors.Is(err, otherErr) {
		t.Fatalf("other error = %v, want %v", err, otherErr)
	}
	if osw.Broken() {
		t.Fatal("Broken() = true after non-pipe error, want false")
	}

	// Concurrent writes under -race.
	var wg sync.WaitGroup
	cw := NewSafeWriter(&stubWriter{})
	for range 8 {
		wg.Go(func() {
			for range 20 {
				_, _ = cw.Write([]byte("line\n"))
			}
		})
	}
	wg.Wait()
}
