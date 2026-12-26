package agent

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/Crank-Git/epochalypse/internal/switchwire"
)

func TestRejectedOwnerRequestReportsCauseOnlyToOperator(t *testing.T) {
	f, tr, next := armedCheckinFixture(t)
	var reports []string
	tr.report = func(err error) { reports = append(reports, err.Error()) }
	tr.clock = func() (Reading, error) { return Reading{}, errors.New("local clock detail") }
	request, err := switchwire.SignFrame(next, f.ownerKey)
	if err != nil {
		t.Fatal(err)
	}
	response := sendCheckin(t, tr, request)
	if response.Code != http.StatusServiceUnavailable || strings.Contains(response.Body.String(), "local clock detail") {
		t.Fatalf("response status=%d body=%s", response.Code, response.Body)
	}
	if len(reports) != 1 || !strings.Contains(reports[0], "reject checkins request") || !strings.Contains(reports[0], "local clock detail") {
		t.Fatalf("operator reports=%q", reports)
	}
}

func TestReplayedRequestsShareOneReportEachSecond(t *testing.T) {
	_, tr, next := armedCheckinFixture(t)
	reports := 0
	tr.report = func(error) { reports++ }
	other := make([]byte, 64)
	copy(other, "not the owner")
	body, err := switchwire.EncodeFrame(next)
	if err != nil {
		t.Fatal(err)
	}
	for range 200 {
		if response := sendCheckin(t, tr, switchwire.Envelope{Body: body, Signature: other}); response.Code != http.StatusConflict {
			t.Fatalf("unauthenticated status=%d", response.Code)
		}
	}
	if reports == 0 || reports > 20 {
		t.Fatalf("200 unauthenticated requests cause %d reports", reports)
	}
}

func TestClockRejectionNamesItsReason(t *testing.T) {
	for reason, reading := range map[string]Reading{
		"release boundary is due":      {lower: 9_000},
		"issue time is ahead of agent": {lower: 1},
		"unsafe-clock latch is set":    {},
	} {
		t.Run(reason, func(t *testing.T) {
			f, tr, next := armedCheckinFixture(t)
			tr.clock = func() (Reading, error) { return reading, nil }
			if reading == (Reading{}) {
				tr.clock = func() (Reading, error) { return Reading{}, ErrClockFault }
				if err := tr.Publish(); err == nil {
					t.Fatal("a clock fault sets no latch")
				}
			}
			request, err := switchwire.SignFrame(next, f.ownerKey)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tr.Checkin(request); !errors.Is(err, ErrClock) || !strings.Contains(err.Error(), reason) {
				t.Fatalf("clock rejection=%v", err)
			}
		})
	}
}
