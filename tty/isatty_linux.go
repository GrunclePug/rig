//go:build linux

// Package tty provides real Linux terminal detection and child-safe SIGPIPE
// handling for CLI tools.
package tty

import (
	"os"
	"syscall"
	"unsafe"
)

// IsTerminal reports whether f refers to a terminal device by issuing the Linux
// TCGETS ioctl. Unlike checking os.ModeCharDevice (which false-positives on
// /dev/null, /dev/zero, and other character devices), TCGETS succeeds only on
// real TTYs and PTYs. It uses f.SyscallConn so pollable descriptors keep their
// runtime netpoller state.
func IsTerminal(f *os.File) bool {
	if f == nil {
		return false
	}
	rc, err := f.SyscallConn()
	if err != nil {
		return false
	}
	var isTTY bool
	if err := rc.Control(func(fd uintptr) {
		isTTY = IsTerminalFD(fd)
	}); err != nil {
		return false
	}
	return isTTY
}

// IsTerminalFD reports whether the raw file descriptor fd refers to a terminal
// device via the Linux TCGETS ioctl.
func IsTerminalFD(fd uintptr) bool {
	var termios syscall.Termios
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, syscall.TCGETS, uintptr(unsafe.Pointer(&termios)))
	return errno == 0
}
