// Package atomicfile provides crash-safe whole-file replacement.
package atomicfile

import (
	"fmt"
	"os"
	"path/filepath"
)

// Write replaces path with data so that readers and reboots observe either the
// complete old content or the complete new content, never a torn write. It
// creates missing parent directories (mode 0755), writes a temporary file in
// the target directory, sets perm, fsyncs the file, atomically renames it over
// path, and fsyncs the parent directory.
func Write(path string, data []byte, perm os.FileMode) error {
	return WriteOwned(path, data, perm, -1, -1)
}

// WriteOwned is like Write, but applies ownership to the open temporary file
// descriptor before chmod and rename, avoiding any post-rename chown race or
// inherited setgid group ownership. Pass -1 for uid or gid to leave that field
// unchanged.
func WriteOwned(path string, data []byte, perm os.FileMode, uid, gid int) error {
	base := filepath.Base(path)
	if path == "" || base == "." || base == "/" || base == string(filepath.Separator) {
		return fmt.Errorf("atomicfile: invalid target path %q", path)
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("atomicfile: create %q: %w", dir, err)
	}

	tmp, err := os.CreateTemp(dir, "."+base+".*.tmp")
	if err != nil {
		return fmt.Errorf("atomicfile: create temp file for %q: %w", path, err)
	}
	tmpPath := tmp.Name()
	closed := false
	renamed := false
	defer func() {
		if !closed {
			_ = tmp.Close()
		}
		if !renamed {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		return fmt.Errorf("atomicfile: write %q: %w", tmpPath, err)
	}
	if uid >= 0 || gid >= 0 {
		if err := tmp.Chown(uid, gid); err != nil {
			return fmt.Errorf("atomicfile: chown %q: %w", tmpPath, err)
		}
	}
	if err := tmp.Chmod(perm); err != nil {
		return fmt.Errorf("atomicfile: chmod %q: %w", tmpPath, err)
	}
	if err := tmp.Sync(); err != nil {
		return fmt.Errorf("atomicfile: fsync %q: %w", tmpPath, err)
	}
	closed = true
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("atomicfile: close %q: %w", tmpPath, err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("atomicfile: rename %q: %w", path, err)
	}
	renamed = true
	return SyncDir(dir)
}

// SyncDir fsyncs dir so entries created, renamed, or removed inside it are
// durable across power loss.
func SyncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("atomicfile: open %q for fsync: %w", dir, err)
	}
	defer d.Close()
	if err := d.Sync(); err != nil {
		return fmt.Errorf("atomicfile: fsync %q: %w", dir, err)
	}
	return nil
}
