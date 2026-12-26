package command

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"
	"github.com/Crank-Git/epochalypse/internal/agent"
)

func TestAgentRuntimeRequiresProtectedConfiguration(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := Run([]string{"agent", "serve", "--lab-only-synthetic-clock"}, &stdout, &stderr)
	if code != 2 || !strings.Contains(stderr.String(), "agent runtime configuration is required") {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
}

func TestAgentRuntimeRejectsPublicConfiguration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.json")
	if err := os.WriteFile(path, []byte(`{"age_identity_file":"private-fixture"}`), 0o644); err != nil { // #nosec G306 -- The test must reject this public synthetic configuration.
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := Run([]string{"agent", "initialize", "--config", path}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "owner-only regular file") || strings.Contains(stderr.String(), "private-fixture") {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
}

func TestAgentRuntimeRejectsUnknownAndTrailingConfiguration(t *testing.T) {
	for _, input := range []string{`{"unknown":"private-fixture"}`, `{} {}`} {
		t.Run(input, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "agent.json")
			if err := os.WriteFile(path, []byte(input), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := readAgentRuntimeSettings(path); err == nil || strings.Contains(err.Error(), "private-fixture") {
				t.Fatalf("configuration error=%v", err)
			}
		})
	}
}

func TestAgentInitializePreservesKnownAuthority(t *testing.T) {
	root := t.TempDir()
	authority := filepath.Join(root, "authority")
	if err := os.Mkdir(authority, 0o700); err != nil {
		t.Fatal(err)
	}
	settings := agentRuntimeSettings{Authority: agent.Config{Directory: authority, CheckpointDirectory: filepath.Join(root, "checkpoint"), ExpectedVolumeID: "explicit-test-volume", LabOnlySyntheticStorage: true}}
	data, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "agent.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	args := []string{"agent", "initialize", "--config", path}
	if code := Run(args, &stdout, &stderr); code != 0 {
		t.Fatalf("initialize code=%d stderr=%q", code, stderr.String())
	}
	if code := Run(args, &stdout, &stderr); code != 1 {
		t.Fatalf("reinitialize code=%d stderr=%q", code, stderr.String())
	}
	journal, err := agent.Open(settings.Authority)
	if err != nil {
		t.Fatal(err)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestAgentKeysComeFromOwnerOnlyFiles(t *testing.T) {
	_, signingKey, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	hybrid, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	encoded := base64.StdEncoding.EncodeToString(signingKey) + "\n"
	comments := "# created: 2026-12-26T00:00:00Z\n# public key: " + identity.Recipient().String() + "\n" + identity.String() + "\n"
	for _, tc := range []struct {
		name, signing, age string
		mode               os.FileMode
		want               string
	}{
		{"age-keygen file", encoded, comments, 0o600, ""},
		{"public files", encoded, comments, 0o644, "load agent signing key"},
		{"short signing key", "cHJpdmF0ZQ==", comments, 0o600, "load agent signing key"},
		{"malformed identity", encoded, "AGE-SECRET-KEY-private-fixture", 0o600, "exactly one X25519 identity"},
		{"two identities", encoded, identity.String() + "\n" + identity.String(), 0o600, "exactly one X25519 identity"},
		{"hybrid identity", encoded, hybrid.String(), 0o600, "exactly one X25519 identity"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			settings := agentRuntimeSettings{SigningKeyFile: filepath.Join(dir, "signing.key"), AgeIdentityFile: filepath.Join(dir, "age.txt")}
			writeFixtureFile(t, settings.SigningKeyFile, []byte(tc.signing), tc.mode)
			writeFixtureFile(t, settings.AgeIdentityFile, []byte(tc.age), tc.mode)
			gotKey, gotIdentity, err := readAgentKeys(settings)
			if tc.want == "" {
				if err != nil || !gotKey.Equal(signingKey) || gotIdentity != identity.String() {
					t.Fatalf("keys differ from the files: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "private") && strings.Contains(err.Error(), "fixture") {
				t.Fatalf("key error=%v", err)
			}
		})
	}
	if _, _, err := readAgentKeys(agentRuntimeSettings{SigningKeyFile: filepath.Join(t.TempDir(), "missing")}); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing key error=%v", err)
	}
}

func TestAgentConfigurationRejectsInlinePrivateKeys(t *testing.T) {
	for _, field := range []string{"signing_key", "age_identity"} {
		path := filepath.Join(t.TempDir(), "agent.json")
		writeFixtureFile(t, path, []byte(`{"`+field+`":"private-fixture"}`), 0o600)
		_, err := readAgentRuntimeSettings(path)
		if err == nil || !strings.Contains(err.Error(), field) || strings.Contains(err.Error(), "private-fixture") {
			t.Fatalf("inline %s error=%v", field, err)
		}
	}
}

func TestAgentServeRejectsMissingTLSIdentity(t *testing.T) {
	err := serveAgentRuntime(context.Background(), agentRuntimeSettings{}, "127.0.0.1:0", "", "", io.Discard)
	if err == nil || !strings.Contains(err.Error(), "load agent HTTPS identity") {
		t.Fatalf("serve error=%v", err)
	}
}

func TestAgentRuntimeRejectsProductionClockClaim(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.json")
	if err := os.WriteFile(path, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := Run([]string{"agent", "serve", "--config", path}, &stdout, &stderr)
	if code != 2 || !strings.Contains(stderr.String(), "explicit lab clock mode is required") {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
}

func TestAgentRuntimeRejectsConflictingClockModes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.json")
	if err := os.WriteFile(path, []byte(`{"clock_profile":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := Run([]string{"agent", "serve", "--config", path, "--lab-only-synthetic-clock"}, &stdout, &stderr)
	if code != 2 || !strings.Contains(stderr.String(), "configure exactly one clock mode") {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
}
