package command

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUploadLimitReadsTheEnvironment(t *testing.T) {
	t.Setenv("EPOCHALYPSE_MAX_UPLOAD_BYTES", "8")
	if limit, err := uploadLimit(64); err != nil || limit != 8 {
		t.Fatalf("limit %d: %v", limit, err)
	}
	content := filepath.Join(t.TempDir(), "content")
	if err := os.WriteFile(content, []byte("nine byte"), 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"capsule", "create", "--state-dir", t.TempDir(), "--mode", "public", "--content-file", content, "--release-at", "2099-01-01T00:00:00Z"}
	var diagnostic bytes.Buffer
	if code := Run(args, io.Discard, &diagnostic); code != 1 || !strings.Contains(diagnostic.String(), "limit") {
		t.Fatalf("content above the limit returns %d: %s", code, &diagnostic)
	}
	for _, value := range []string{"", "0", "-1", "ten"} {
		t.Setenv("EPOCHALYPSE_MAX_UPLOAD_BYTES", value)
		if code := Run(args, io.Discard, io.Discard); code != 2 {
			t.Fatalf("limit %q returns %d", value, code)
		}
		config := filepath.Join(t.TempDir(), "main.json")
		if err := os.WriteFile(config, []byte(`{"version":1}`), 0600); err != nil {
			t.Fatal(err)
		}
		if code := Run([]string{"server", "--config", config}, io.Discard, io.Discard); code != 2 {
			t.Fatalf("server limit %q returns %d", value, code)
		}
	}
}
