package agent

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Crank-Git/epochalypse/internal/switchwire"
)

func pausedClock() (Reading, error) { return Reading{}, ErrClock }

func clockAt(lower int64) func() (Reading, error) {
	return func() (Reading, error) { return Reading{lower: lower}, nil }
}

func TestPublisherReleasesAfterClockPause(t *testing.T) {
	f, tr, _ := armedCheckinFixture(t)
	tr.clock = pausedClock
	for range 3 {
		if err := tr.Publish(); !errors.Is(err, ErrClock) || errors.Is(err, ErrClockFault) {
			t.Fatalf("paused publication: %v", err)
		}
	}
	state, err := f.journal.Snapshot()
	if err != nil || state.UnsafeClock || state.PossibleDisclosure {
		t.Fatalf("a pause changes durable authority: %+v %v", state, err)
	}
	tr.clock = clockAt(4659)
	if err := tr.Publish(); err != nil {
		t.Fatal(err)
	}
	if state, err = f.journal.Snapshot(); err != nil || state.PossibleDisclosure {
		t.Fatalf("a pause causes an early release: %v", err)
	}
	tr.clock = clockAt(4660)
	if err := tr.Publish(); err != nil {
		t.Fatal(err)
	}
	if state, err = f.journal.Snapshot(); err != nil || !state.PossibleDisclosure {
		t.Fatalf("a pause prevents the later release: %v", err)
	}
}

func TestCheckinSucceedsAfterClockPause(t *testing.T) {
	f, tr, next := armedCheckinFixture(t)
	request, err := switchwire.SignFrame(next, f.ownerKey)
	if err != nil {
		t.Fatal(err)
	}
	good := tr.clock
	tr.clock = pausedClock
	if receipt, err := tr.Checkin(request); !errors.Is(err, ErrClock) || len(receipt.Body) != 0 {
		t.Fatalf("a paused agent accepts a check-in: %v", err)
	}
	tr.clock = good
	if receipt, err := tr.Checkin(request); err != nil || len(receipt.Body) == 0 {
		t.Fatalf("the check-in stays unavailable after a pause: %v", err)
	}
}

func TestRunPublisherContinuesDuringClockPause(t *testing.T) {
	_, tr, _ := armedCheckinFixture(t)
	tr.clock = pausedClock
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := tr.RunPublisher(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("a clock pause stops the publisher: %v", err)
	}
}

func TestClockFaultStopsPublisherPermanently(t *testing.T) {
	for _, first := range []string{"publisher", "check-in"} {
		t.Run(first, func(t *testing.T) {
			f, tr, next := armedCheckinFixture(t)
			tr.clock = func() (Reading, error) { return Reading{}, ErrClockFault }
			if first == "check-in" {
				request, err := switchwire.SignFrame(next, f.ownerKey)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := tr.Checkin(request); !errors.Is(err, ErrClockFault) {
					t.Fatalf("check-in hides the clock fault: %v", err)
				}
				tr.clock = clockAt(9000)
			}
			if err := tr.RunPublisher(t.Context()); !errors.Is(err, ErrClockFault) {
				t.Fatalf("publisher continues after a clock fault: %v", err)
			}
			tr.clock = clockAt(9000)
			if err := tr.Publish(); !errors.Is(err, ErrClockFault) {
				t.Fatalf("a later reading clears the clock fault: %v", err)
			}
			if state, err := f.journal.Snapshot(); err != nil || !state.UnsafeClock || state.PossibleDisclosure {
				t.Fatalf("clock fault state: %+v %v", state, err)
			}
		})
	}
}

func TestClockPauseReportsEachChangeOnce(t *testing.T) {
	_, tr, _ := armedCheckinFixture(t)
	var lines []string
	tr.report = func(err error) { lines = append(lines, err.Error()) }
	good := tr.clock
	cause := errors.New("synthetic stale source")
	for _, clock := range []func() (Reading, error){
		pausedClock, pausedClock, func() (Reading, error) { return Reading{}, cause }, good, good,
	} {
		tr.clock = clock
		_ = tr.Publish()
	}
	want := []string{"agent clock is paused: " + ErrClock.Error(), "agent clock is paused: " + cause.Error(), "agent clock evidence is available again"}
	if !slices.Equal(lines, want) {
		t.Fatalf("reports=%q want %q", lines, want)
	}
}

func TestOpenServiceWaitsForClockEvidence(t *testing.T) {
	fixture, _, _ := armedCheckinFixture(t)
	if err := fixture.journal.Close(); err != nil {
		t.Fatal(err)
	}
	config := ServiceConfig{Authority: fixture.authorityConfig, Transition: fixture.config(0), LabOnlySyntheticClock: true}
	config.Transition.ReadClock = pausedClock
	service, err := OpenService(config)
	if err != nil {
		t.Fatalf("startup without clock evidence fails: %v", err)
	}
	defer func() { _ = service.Close() }()
	recorder := httptest.NewRecorder()
	service.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if recorder.Code != http.StatusServiceUnavailable || service.Readiness().ClockReady {
		t.Fatalf("a paused agent reports readiness: %d", recorder.Code)
	}
	service.transitions.clock = clockAt(1000)
	if err := service.transitions.Publish(); err != nil {
		t.Fatal(err)
	}
	if report := service.Readiness(); !report.ClockReady || !report.StateReady {
		t.Fatalf("readiness stays unavailable after a pause: %+v", report)
	}
}

// chronySession reads one simulated host clock through the production capture.
type chronySession struct {
	fixture    *chronyFixture
	clock      *ChronyClock
	boot, mono time.Duration
	wall       time.Time
	stall      time.Duration
}

func newChronySession(t *testing.T) *chronySession {
	t.Helper()
	s := &chronySession{fixture: chronyFixtureRunner(), boot: time.Hour, mono: time.Hour, wall: time.Now().UTC().Truncate(time.Second)}
	capture, err := newSystemCapture(systemCaptureConfig{
		readClock: func(id int32) (time.Duration, error) {
			if id == clockBoottime {
				return s.boot, nil
			}
			return s.mono, nil
		},
		readBootID: func() (string, error) { return "boot-one", nil },
		wallNow: func() time.Time {
			now := s.wall
			s.boot, s.mono, s.wall = s.boot+s.stall, s.mono+s.stall, s.wall.Add(s.stall)
			return now
		},
		processID: 42, processEpoch: "process-one",
	})
	if err != nil {
		t.Fatal(err)
	}
	config := chronyTestConfig(s.fixture.run)
	assessment, _, _ := config.Evidence()
	config.Evidence, config.Profile, config.Capture = nil, &assessment, capture
	if s.clock, err = NewChronyClock(config); err != nil {
		t.Fatal(err)
	}
	s.reference(0)
	return s
}

func (s *chronySession) advance(elapsed time.Duration) {
	s.boot, s.mono, s.wall = s.boot+elapsed, s.mono+elapsed, s.wall.Add(elapsed)
}

// reference sets the time of the last chrony update relative to the wall clock.
func (s *chronySession) reference(age time.Duration) {
	s.set("Ref time (UTC)", s.wall.Add(-age).Format("Mon Jan _2 15:04:05 2006"))
}

func (s *chronySession) set(field, value string) {
	lines := strings.Split(s.fixture.tracking, "\n")
	for i, line := range lines {
		if strings.HasPrefix(line, field) {
			lines[i] = field + " : " + value
		}
	}
	s.fixture.tracking = strings.Join(lines, "\n")
}

func (s *chronySession) want(t *testing.T, step, outcome string) {
	t.Helper()
	_, err := s.clock.Read()
	got := "good"
	if errors.Is(err, ErrClockFault) {
		got = "fault"
	} else if err != nil {
		got = "pause"
	}
	if got != outcome {
		t.Fatalf("%s: %s, want %s: %v", step, got, outcome, err)
	}
}

// The values come from a Linux host. The source answers each poll, and chrony rejects its noisy samples.
func TestChronyClockAcceptsOldSampleWithinErrorBound(t *testing.T) {
	s := newChronySession(t)
	s.fixture.sources = "^* 192.0.2.1 1 6 377 323 +19us[ -56us] +/- 24ms\n^+ 198.51.100.2 3 6 377 62 -560us[ -560us] +/- 25ms\n"
	s.set("System time", "0.001295017 seconds fast of NTP time")
	s.set("Skew", "1.526 ppm")
	s.reference(323 * time.Second)
	s.want(t, "323 s sample", "good")
	s.set("Root dispersion", "0.400000000 seconds")
	s.want(t, "error bound above 500 ms", "pause")
}

func TestChronyClockFaultsOnContradiction(t *testing.T) {
	for name, change := range map[string]func(*chronySession){
		"forward step":  func(s *chronySession) { s.wall = s.wall.Add(3 * time.Second) },
		"backward step": func(s *chronySession) { s.wall = s.wall.Add(-3 * time.Second) },
		"step during a slow capture": func(s *chronySession) {
			s.wall, s.stall = s.wall.Add(time.Hour), 300*time.Millisecond
		},
		"step during suspend": func(s *chronySession) { s.boot, s.wall = s.boot+time.Minute, s.wall.Add(time.Hour) },
		"measured offset":     func(s *chronySession) { s.set("System time", "2.000001 seconds slow of NTP time") },
		"large offset":        func(s *chronySession) { s.set("System time", "3600.0 seconds fast of NTP time") },
	} {
		t.Run(name, func(t *testing.T) {
			s := newChronySession(t)
			s.want(t, "first read", "good")
			s.advance(5 * time.Second)
			change(s)
			s.want(t, name, "fault")
		})
		t.Run(name+" without a previous reading", func(t *testing.T) {
			s := newChronySession(t)
			s.set("Leap status", "Not synchronised")
			s.want(t, "first read", "pause")
			s.set("Leap status", "Normal")
			s.advance(5 * time.Second)
			change(s)
			s.want(t, name, "pause")
		})
	}
}

func TestChronyClockRequiresNewReferenceAfterDiscontinuity(t *testing.T) {
	for name, change := range map[string]func(*chronySession){
		"small step": func(s *chronySession) { s.wall = s.wall.Add(time.Second) },
		"suspend":    func(s *chronySession) { s.boot, s.wall = s.boot+time.Minute, s.wall.Add(time.Minute) },
	} {
		t.Run(name, func(t *testing.T) {
			s := newChronySession(t)
			s.want(t, "first read", "good")
			s.advance(5 * time.Second)
			change(s)
			s.want(t, name, "pause")
			for range 3 {
				s.advance(5 * time.Second)
				s.want(t, "evidence before the discontinuity", "pause")
			}
			s.reference(0)
			s.want(t, "new reference", "good")
			s.advance(5 * time.Second)
			s.want(t, "later read", "good")
		})
	}
}

// A synchronization that follows the discontinuity supplies new evidence at once.
func TestChronyClockResumesAtFirstSynchronization(t *testing.T) {
	s := newChronySession(t)
	s.want(t, "first read", "good")
	s.advance(5 * time.Second)
	s.boot, s.wall = s.boot+time.Minute, s.wall.Add(time.Minute)
	s.want(t, "suspend", "pause")
	s.set("Leap status", "Not synchronised")
	s.set("Ref time (UTC)", "Thu Jan  1 00:00:00 1970")
	s.want(t, "no synchronization", "pause")
	s.set("Leap status", "Normal")
	s.reference(0)
	s.want(t, "synchronization", "good")
}

func TestSlowCaptureKeepsClockEvidence(t *testing.T) {
	s := newChronySession(t)
	s.want(t, "first read", "good")
	s.advance(5 * time.Second)
	s.stall = 300 * time.Millisecond
	s.want(t, "slow capture", "pause")
	s.stall = 0
	s.advance(5 * time.Second)
	s.want(t, "next read", "good")
}
