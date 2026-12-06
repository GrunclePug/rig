package atomicfile

import (
	"bytes"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestWriteReplacesWithoutLeftovers(t *testing.T) {
	tests := []struct {
		name     string
		relPath  string
		contents []string
		perm     os.FileMode
	}{
		{
			name:     "nested replacement",
			relPath:  filepath.Join("sub", "deep", "state.json"),
			contents: []string{"first", "second", "third"},
			perm:     0o640,
		},
		{
			name:     "empty file",
			relPath:  "empty",
			contents: []string{"non-empty", ""},
			perm:     0o600,
		},
		{
			name:     "executable permissions",
			relPath:  "tool",
			contents: []string{"#!/bin/sh\necho ok\n"},
			perm:     0o755,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, tc.relPath)

			for _, content := range tc.contents {
				if err := Write(path, []byte(content), tc.perm); err != nil {
					t.Fatalf("Write(%q): %v", content, err)
				}
				got, err := os.ReadFile(path)
				if err != nil {
					t.Fatalf("ReadFile: %v", err)
				}
				if string(got) != content {
					t.Fatalf("content = %q, want %q", got, content)
				}
			}

			info, err := os.Stat(path)
			if err != nil {
				t.Fatalf("Stat: %v", err)
			}
			if info.Mode().Perm() != tc.perm {
				t.Errorf("mode = %o, want %o", info.Mode().Perm(), tc.perm)
			}

			entries, err := os.ReadDir(filepath.Dir(path))
			if err != nil {
				t.Fatalf("ReadDir: %v", err)
			}
			if len(entries) != 1 {
				t.Errorf("unexpected leftovers in %s: %v", filepath.Dir(path), entries)
			}
		})
	}
}

func TestWriteInvalidTargetsAndCleanupOnError(t *testing.T) {
	for _, bad := range []string{"", ".", "/"} {
		if err := Write(bad, []byte("x"), 0o600); err == nil {
			t.Errorf("Write(%q) succeeded, want error", bad)
		}
	}

	// Renaming a temp file over an existing directory must fail and clean up its temp file.
	dir := t.TempDir()
	targetDir := filepath.Join(dir, "existing-dir")
	if err := os.Mkdir(targetDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Write(targetDir, []byte("data"), 0o600); err == nil {
		t.Fatal("Write over existing directory succeeded, want error")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "existing-dir" {
		t.Fatalf("temp file left behind after failed rename: %v", entries)
	}
}

func TestWriteOwned(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "owned")
	if err := WriteOwned(path, []byte("hello"), 0o600, os.Geteuid(), os.Getegid()); err != nil {
		t.Fatalf("WriteOwned: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "hello" {
		t.Fatalf("content = %q, want %q", got, "hello")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %o, want 0600", info.Mode().Perm())
	}
}

func TestSyncDir(t *testing.T) {
	if err := SyncDir(t.TempDir()); err != nil {
		t.Fatalf("SyncDir(temp): %v", err)
	}
	if err := SyncDir(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("SyncDir(missing) succeeded, want error")
	}
}

func TestWriteConcurrentReadersNeverSeeTornData(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "concurrent.dat")
	payloadA := bytes.Repeat([]byte("A"), 8192)
	payloadB := bytes.Repeat([]byte("B"), 8192)
	if err := Write(path, payloadA, 0o644); err != nil {
		t.Fatal(err)
	}

	stop := make(chan struct{})
	errCh := make(chan error, 1)
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			got, err := os.ReadFile(path)
			if err != nil {
				select {
				case errCh <- err:
				default:
				}
				return
			}
			if !bytes.Equal(got, payloadA) && !bytes.Equal(got, payloadB) {
				select {
				case errCh <- os.ErrInvalid:
				default:
				}
				return
			}
		}
	})

	for i := range 40 {
		p := payloadA
		if i%2 == 1 {
			p = payloadB
		}
		if err := Write(path, p, 0o644); err != nil {
			close(stop)
			wg.Wait()
			t.Fatalf("Write iteration %d: %v", i, err)
		}
	}
	close(stop)
	wg.Wait()

	select {
	case err := <-errCh:
		t.Fatalf("reader observed error or torn write: %v", err)
	default:
	}
}
