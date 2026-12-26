package command

import (
	"bytes"
	"crypto/sha256"
	"crypto/x509"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Crank-Git/epochalypse/internal/switchclient"
	"github.com/Crank-Git/epochalypse/internal/switches"
	"github.com/Crank-Git/epochalypse/internal/switchwire"
)

func capacityReplica(t *testing.T, plan switchclient.Plan, capacity map[string]string) *switchclient.HTTPSReplica {
	t.Helper()
	replica := &switchclient.HTTPSReplica{Pins: map[string][32]byte{}, Roots: x509.NewCertPool()}
	for id, remaining := range capacity {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set(switchwire.RemainingCheckinsHeader, remaining)
		}))
		t.Cleanup(server.Close)
		replica.Roots.AddCert(server.Certificate())
		replica.Pins[server.URL] = sha256.Sum256(server.Certificate().RawSubjectPublicKeyInfo)
		// The capacity stays useful when the receipt in the same response is invalid.
		if _, err := replica.Arm(t.Context(), switchwire.Agent{ID: id, Endpoint: server.URL}, plan.Prepare); err == nil {
			t.Fatal("an empty response supplies a receipt")
		}
	}
	return replica
}

func TestAgentReportNamesEachFailureAndLowCapacity(t *testing.T) {
	_, plan, _ := armCommandFixture(t)
	replica := capacityReplica(t, plan, map[string]string{"agent-a": "100", "agent-b": "99"})
	var stderr bytes.Buffer
	result := switchclient.Renewal{}
	result.Agents = []switchclient.AgentEvidence{{ID: "agent-c", Error: "connection refused"}, {ID: "agent-b"}, {ID: "agent-a", Error: "certificate has expired"}}
	reportAgents(&stderr, replica, addAgentCapacity(&result, replica))
	want := "agent agent-a: certificate has expired\nagent agent-c: connection refused\nagent agent-b: the journal accepts only 99 more check-ins; prepare a replacement switch\n"
	if stderr.String() != want {
		t.Fatalf("agent report=%q", stderr.String())
	}
	if result.Agents[0].RemainingCheckins != nil || result.Agents[1].RemainingCheckins == nil || *result.Agents[1].RemainingCheckins != 99 || *result.Agents[2].RemainingCheckins != 100 {
		t.Fatalf("agent capacity=%+v", result.Agents)
	}
}

func TestFinishArmReportsEachUnconfirmedOutcome(t *testing.T) {
	uncertain := switches.Record{State: switches.StateUncertain, Arm: &switches.ArmEvidence{Armed: make([]switchwire.Envelope, 2)}}
	damaged := switches.Record{State: switches.StateArmed, Arm: &switches.ArmEvidence{Armed: make([]switchwire.Envelope, 3)}}
	for _, tc := range []struct {
		name        string
		record      switches.Record
		armErr, err error
		output      bool
		diagnostics []string
	}{
		{"draft", switches.Record{State: switches.StateDraft}, errors.New("prepare fails"), nil, false, []string{"prepare fails"}},
		{"both errors", uncertain, switchclient.ErrArmUncertain, errors.New("evidence fails"), true, []string{"arm remains uncertain", "evidence fails"}},
		{"two receipts", uncertain, nil, nil, true, []string{"arm remains uncertain"}},
		{"local export failure", damaged, errors.New("bundle fails"), nil, true, []string{"bundle fails", "decode retained arm receipt"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := finishArm(&stdout, &stderr, t.TempDir()+"/bundle", armInputs{}, tc.record, tc.armErr, tc.err)
			if code != 1 || (stdout.Len() != 0) != tc.output {
				t.Fatalf("code=%d stdout=%q", code, &stdout)
			}
			for _, text := range tc.diagnostics {
				if !strings.Contains(stderr.String(), text) {
					t.Fatalf("diagnostic %q lacks %q", &stderr, text)
				}
			}
		})
	}
	if code := finishArm(failingCheckinWriter{}, new(bytes.Buffer), "bundle", armInputs{}, uncertain, nil, nil); code != 1 {
		t.Fatalf("failed output code=%d", code)
	}
}
