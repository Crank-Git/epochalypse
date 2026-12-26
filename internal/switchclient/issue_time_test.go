package switchclient

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func TestRenewalRefusesFastLocalClockBeforeSignature(t *testing.T) {
	outage := errors.New("synthetic agent outage")
	for name, item := range map[string]struct {
		leads   map[string]time.Duration
		outages []string
		refused string
	}{
		"equal clocks":          {},
		"permitted lead":        {leads: map[string]time.Duration{"agent1": 2 * time.Second, "agent2": 2 * time.Second, "agent3": 2 * time.Second}},
		"fast local clock":      {leads: map[string]time.Duration{"agent1": 3 * time.Second, "agent2": 3 * time.Second, "agent3": 3 * time.Second}, refused: "3s ahead"},
		"one slow agent":        {leads: map[string]time.Duration{"agent2": 3 * time.Hour}},
		"slow agent and outage": {leads: map[string]time.Duration{"agent2": 3 * time.Hour}, outages: []string{"agent3"}},
		"two outages":           {outages: []string{"agent1", "agent3"}, refused: "fewer than two agents answer"},
	} {
		t.Run(name, func(t *testing.T) {
			p, key, r := renewalFixture(t)
			issued := time.Unix(9999, 0)
			r.agentTime = func(id string) (time.Time, error) {
				for _, absent := range item.outages {
					if absent == id {
						return time.Time{}, outage
					}
				}
				return issued.Add(-item.leads[id]), nil
			}
			result, err := Renew(context.Background(), r.path, p, key, r, issued)
			if item.refused == "" {
				if err != nil || !result.Confirmed || result.Deadline != 13599 {
					t.Fatalf("accepted renewal: %+v %v", result, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), item.refused) || len(r.requests) != 0 {
				t.Fatalf("refusal: sends=%d error=%v", len(r.requests), err)
			}
			if len(item.outages) != 0 && !errors.Is(err, outage) {
				t.Fatalf("refusal loses its cause: %v", err)
			}
			if _, err := os.Stat(requestPath(r.path, 2)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("refusal retains signed intent: %v", err)
			}
			// A corrected clock or a restored agent needs no manual journal repair.
			r.agentTime = nil
			if result, err := Renew(context.Background(), r.path, p, key, r, issued); err != nil || !result.Confirmed {
				t.Fatalf("later renewal: %+v %v", result, err)
			}
		})
	}
}
