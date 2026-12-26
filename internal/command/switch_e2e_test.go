//go:build e2e

package command

import (
	"crypto/ed25519"
	"fmt"
	"os"
	"strings"
	"testing"
)

// switchBinary fails without the executable, so an unprepared run cannot report success.
func switchBinary(t *testing.T) string {
	t.Helper()
	binary := os.Getenv("EPOCHALYPSE_SWITCH_ARM_BINARY")
	if binary == "" {
		t.Fatal("set EPOCHALYPSE_SWITCH_ARM_BINARY; scripts/test_switch_arm.py runs these tests")
	}
	return binary
}

func TestCLIArmsSwitchWithThreeDurableTLSAgents(t *testing.T) {
	binary := switchBinary(t)
	root := t.TempDir()
	ownerPublic, ownerPrivate, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	paths := newSwitchFixturePaths(root)
	writeSwitchOwnerFiles(t, paths, ownerPublic, ownerPrivate)
	fixture := newSwitchTLSServers(t)
	describeSwitchAgents(t, fixture)
	writeSwitchEnrollmentFiles(t, paths, fixture)
	createAndPrepareSwitch(t, binary, paths)
	plan := readSwitchPlan(t, paths.plan)
	startSwitchAgentProcesses(t, binary, paths, plan, fixture, ownerPublic)
	armAndExportSwitch(t, binary, paths)
	verifySwitchArmRetries(t, binary, paths, fixture)
	stopSwitchAgentProcesses(fixture)
	assertAgentsArmed(t, paths, fixture)
	verifyStandaloneSwitchRecovery(t, binary, paths, plan, fixture, ownerPublic)
}

func TestSwitchOutageRecoversAfterMainAndEachAgentStop(t *testing.T) {
	binary := switchBinary(t)
	for unavailable := range 3 {
		t.Run(fmt.Sprintf("agent-%d", unavailable), func(t *testing.T) {
			runSwitchOutage(t, binary, unavailable)
		})
	}
}

func TestCLIStatusChecksPinnedInventory(t *testing.T) {
	binary := switchBinary(t)
	for _, mode := range []string{"ready", "mixed", "pin"} {
		t.Run(mode, func(t *testing.T) {
			path, _ := statusInventoryFixture(t, mode)
			output := runSwitchExecutable(t, binary, []string{"status", "--inventory", path, "--production", strings.Repeat("a", 40)}, map[string]string{"SSL_CERT_FILE": os.Getenv("SSL_CERT_FILE")})
			want := map[string]string{"ready": "success local " + strings.Repeat("a", 40), "mixed": "failure local mixed", "pin": "unknown local unknown"}[mode]
			if strings.TrimSpace(string(output)) != want {
				t.Fatalf("status: %s", output)
			}
		})
	}
}
