package switchclient

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A process that stops during a write leaves only a temporary file.
func TestInterruptedIntentWriteDoesNotBlockLaterRenewal(t *testing.T) {
	p, key, r := renewalFixture(t)
	original := writeBundleFile
	t.Cleanup(func() { writeBundleFile = original })
	writeBundleFile = func(path string, file *os.File, data []byte) error {
		if path == requestPath(r.path, 2) {
			if _, err := file.Write(data[:len(data)/2]); err != nil {
				return err
			}
			return errors.New("synthetic interruption")
		}
		return original(path, file, data)
	}
	if _, err := Renew(context.Background(), r.path, p, key, r, time.Unix(9999, 0)); err == nil || len(r.requests) != 0 {
		t.Fatalf("interrupted write permits transmission: %v", err)
	}
	if _, err := os.Lstat(requestPath(r.path, 2)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("interrupted write leaves a visible intent: %v", err)
	}
	writeBundleFile = original
	if err := os.WriteFile(filepath.Join(r.path, ".epochalypse-intent-stale"), []byte("torn"), 0o600); err != nil {
		t.Fatal(err)
	}
	if result, err := Renew(context.Background(), r.path, p, key, r, time.Unix(9999, 0)); err != nil || !result.Confirmed {
		t.Fatalf("later renewal: %+v %v", result, err)
	}
	entries, err := filepath.Glob(filepath.Join(r.path, ".epochalypse-intent-*"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("temporary files=%v error=%v", entries, err)
	}
}

func TestTornJournalFileIsNamedInError(t *testing.T) {
	for _, name := range []string{"2.request", "2.agent1.receipt"} {
		t.Run(name, func(t *testing.T) {
			p, key, r := renewalFixture(t)
			if _, err := Renew(context.Background(), r.path, p, key, r, time.Unix(9999, 0)); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(r.path, name), []byte("torn"), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Renew(context.Background(), r.path, p, key, r, time.Unix(9999, 0)); err == nil || !strings.Contains(err.Error(), name) {
				t.Fatalf("torn file error=%v", err)
			}
		})
	}
}

func TestPersistExactSupportsVolumeWithoutHardLinks(t *testing.T) {
	original := linkBundleFile
	t.Cleanup(func() { linkBundleFile = original })
	linkBundleFile = func(from, to string) error {
		return &os.LinkError{Op: "link", Old: from, New: to, Err: syscall.ENOTSUP}
	}
	path := filepath.Join(t.TempDir(), "bundle")
	for range 2 {
		if err := persistExact(path, []byte("content")); err != nil {
			t.Fatal(err)
		}
	}
	if err := persistExact(path, []byte("changed")); err == nil {
		t.Fatal("a retry replaces the existing file")
	}
	data, err := os.ReadFile(path) // #nosec G304 -- The test reads its own temporary file.
	info, statErr := os.Lstat(path)
	if err != nil || statErr != nil || !bytes.Equal(data, []byte("content")) || info.Mode().Perm() != 0o600 {
		t.Fatalf("content=%q mode=%v errors=%v %v", data, info.Mode(), err, statErr)
	}
}

func TestPersistExactNeverReplacesConcurrentFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bundle")
	original := linkBundleFile
	t.Cleanup(func() { linkBundleFile = original })
	linkBundleFile = func(from, to string) error {
		if err := os.WriteFile(to, []byte("other"), 0o600); err != nil {
			return err
		}
		return original(from, to)
	}
	if err := persistExact(path, []byte("content")); !errors.Is(err, os.ErrExist) {
		t.Fatalf("concurrent file error=%v", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "other" { // #nosec G304 -- The test reads its own temporary file.
		t.Fatalf("concurrent file changes: %q %v", data, err)
	}
}
