package command

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Crank-Git/epochalypse/internal/switches"
	"github.com/Crank-Git/epochalypse/internal/window"
)

func TestSwitchCommandCreatesAndReadsDraft(t *testing.T) {
	state := t.TempDir()
	var out, diagnostic bytes.Buffer
	if code := Run([]string{"switch", "create", "--state-dir", state}, &out, &diagnostic); code != 0 {
		t.Fatalf("create exit=%d: %s", code, &diagnostic)
	}
	var created struct {
		Version         int    `json:"version"`
		ID              string `json:"id"`
		IntervalSeconds int64  `json:"interval_seconds"`
		GraceSeconds    int64  `json:"grace_seconds"`
		State           string `json:"state"`
	}
	if err := json.Unmarshal(out.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Version != 1 || created.ID == "" || created.IntervalSeconds != 86400 || created.GraceSeconds != 3600 || created.State != "draft" {
		t.Fatalf("draft metadata=%+v", created)
	}
	want := out.String()
	out.Reset()
	if code := Run([]string{"switch", "status", "--state-dir", state, "--id", created.ID}, &out, &diagnostic); code != 0 || out.String() != want {
		t.Fatalf("status exit=%d: %s %s", code, &out, &diagnostic)
	}
}

func TestSwitchCommandUsesConfiguredDurations(t *testing.T) {
	var out, diagnostic bytes.Buffer
	args := []string{"switch", "create", "--state-dir", t.TempDir(), "--interval-seconds", "7200", "--grace-seconds", "120"}
	if code := Run(args, &out, &diagnostic); code != 0 {
		t.Fatalf("create exit=%d: %s", code, &diagnostic)
	}
	var record struct {
		IntervalSeconds int64 `json:"interval_seconds"`
		GraceSeconds    int64 `json:"grace_seconds"`
	}
	if err := json.Unmarshal(out.Bytes(), &record); err != nil {
		t.Fatal(err)
	}
	if record.IntervalSeconds != 7200 || record.GraceSeconds != 120 {
		t.Fatalf("durations=%+v", record)
	}
}

func TestSwitchCreateUsesConfiguredRetentionLimits(t *testing.T) {
	state := t.TempDir()
	create := func(extra ...string) (int, string) {
		var out, diagnostic bytes.Buffer
		code := Run(append([]string{"switch", "create", "--state-dir", state}, extra...), &out, &diagnostic)
		return code, diagnostic.String()
	}
	t.Setenv("EPOCHALYPSE_MAX_OBJECTS", "1")
	if code, diagnostic := create(); code != 0 {
		t.Fatalf("first draft: %d %s", code, diagnostic)
	}
	if code, diagnostic := create(); code != 1 || !strings.Contains(diagnostic, "quota") {
		t.Fatalf("a second draft ignores the configured limit: %d %s", code, diagnostic)
	}
	if code, diagnostic := create("--max-objects", "2"); code != 0 {
		t.Fatalf("the flag does not raise the limit: %d %s", code, diagnostic)
	}
	if code, diagnostic := create("--max-objects", "3", "--quota-bytes", "1"); code != 1 || !strings.Contains(diagnostic, "quota") {
		t.Fatalf("a draft ignores the byte limit: %d %s", code, diagnostic)
	}
	for _, command := range []string{"create", "arm"} {
		args := []string{"switch", command, "--max-objects", "invalid"}
		if command == "arm" {
			args = append(args, "--plan", "p", "--owner-key", "k", "--pins", "p", "--bundle", "b")
		}
		var out, diagnostic bytes.Buffer
		if code := Run(args, &out, &diagnostic); code != 2 || !strings.Contains(diagnostic.String(), "retention limits") {
			t.Fatalf("%s accepts an invalid limit: %d %s", command, code, &diagnostic)
		}
	}
}

func TestProductionRefusesOnlyNewSwitchAuthority(t *testing.T) {
	options, _, _ := armCommandFixture(t)
	created, err := executeSwitch(options.stateDir, "", switches.Input{}, window.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("EPOCHALYPSE_ENV", "production")
	for _, args := range [][]string{
		{"switch", "create", "--state-dir", options.stateDir},
		{"switch", "prepare", "--state-dir", options.stateDir},
		armCommandArguments(options),
	} {
		var out, diagnostic bytes.Buffer
		if code := Run(args, &out, &diagnostic); code != 1 || out.Len() != 0 || !strings.Contains(diagnostic.String(), "production switch use is disabled") {
			t.Fatalf("production permits %v: %d %s %s", args, code, &out, &diagnostic)
		}
	}
	if _, err := os.Stat(options.bundlePath + ".intent"); !os.IsNotExist(err) {
		t.Fatalf("refused arm writes intent: %v", err)
	}
	for _, args := range [][]string{
		{"switch", "status", "--state-dir", options.stateDir, "--id", created.ID},
		{"switch", "delete", "--state-dir", options.stateDir, "--id", created.ID, "--confirm", created.ID},
	} {
		var out, diagnostic bytes.Buffer
		if code := Run(args, &out, &diagnostic); code != 0 {
			t.Fatalf("production blocks %v: %d %s", args, code, &diagnostic)
		}
	}
	var out, diagnostic bytes.Buffer
	if Run([]string{"switch", "checkin", "--plan", options.planPath, "--owner-key", options.keyPath, "--pins", options.pinsPath, "--journal", options.bundlePath + ".checkins"}, &out, &diagnostic); strings.Contains(diagnostic.String(), "production") {
		t.Fatalf("production blocks a check-in: %s", &diagnostic)
	}
}

func TestSwitchCommandRejectsInvalidArguments(t *testing.T) {
	state := t.TempDir()
	for _, args := range [][]string{
		{"switch"},
		{"switch", "arm"},
		{"switch", "create", "extra"},
		{"switch", "create", "--unknown"},
		{"switch", "status"},
		{"switch", "status", "--id", ""},
		{"switch", "create", "--interval-seconds", "invalid"},
	} {
		var out, diagnostic bytes.Buffer
		args = append(args, "--state-dir", state)
		if code := Run(args, &out, &diagnostic); code != 2 || diagnostic.Len() == 0 || out.Len() != 0 {
			t.Fatalf("invalid invocation %q: %d %s %s", args, code, &out, &diagnostic)
		}
	}
}

func TestSwitchCommandReportsDomainAndOutputFailures(t *testing.T) {
	for _, args := range [][]string{
		{"switch", "create", "--state-dir", t.TempDir(), "--interval-seconds", "3599"},
		{"switch", "create", "--state-dir", t.TempDir(), "--grace-seconds", "2592001"},
		{"switch", "status", "--state-dir", t.TempDir(), "--id", "00000000000000000000000000000000"},
	} {
		var out, diagnostic bytes.Buffer
		if code := Run(args, &out, &diagnostic); code != 1 || diagnostic.Len() == 0 || out.Len() != 0 {
			t.Fatalf("failing invocation %q: %d %s %s", args, code, &out, &diagnostic)
		}
	}
	if code := Run([]string{"switch", "create", "--state-dir", t.TempDir()}, failedWriter{}, &bytes.Buffer{}); code != 1 {
		t.Fatalf("output failure succeeds: %d", code)
	}
	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, []byte("synthetic"), 0600); err != nil {
		t.Fatal(err)
	}
	var out, diagnostic bytes.Buffer
	if code := Run([]string{"switch", "create", "--state-dir", blocked}, &out, &diagnostic); code != 1 || diagnostic.Len() == 0 {
		t.Fatalf("storage failure: %d %s", code, &diagnostic)
	}
}
