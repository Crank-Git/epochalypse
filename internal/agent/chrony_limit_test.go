package agent

import (
	"context"
	"strings"
	"testing"
	"time"
)

func readChronyFixture(t *testing.T, change func(*ChronyConfig, *chronyFixture)) error {
	t.Helper()
	fixture := chronyFixtureRunner()
	config := chronyTestConfig(fixture.run)
	change(&config, fixture)
	clock, err := NewChronyClock(config)
	if err != nil {
		t.Fatal(err)
	}
	_, err = clock.Read()
	return err
}

func chronyReferenceAge(age time.Duration) func(*ChronyConfig, *chronyFixture) {
	return func(c *ChronyConfig, f *chronyFixture) {
		base := time.Now().UTC().Truncate(time.Second)
		lines := strings.Split(f.tracking, "\n")
		for i := range lines {
			if strings.HasPrefix(lines[i], "Ref time") {
				lines[i] = "Ref time (UTC)  : " + base.Add(-age).Format("Mon Jan _2 15:04:05 2006")
			}
		}
		f.tracking = strings.Join(lines, "\n")
		evidence := c.Evidence
		c.Evidence = func() (Assessment, Capture, error) {
			a, capture, err := evidence()
			capture.UTCSeconds = base.Unix()
			return a, capture, err
		}
	}
}

func TestChronyClockBoundsReferenceAgeByPoll(t *testing.T) {
	for poll, ages := range map[string]map[time.Duration]bool{
		"6":  {256 * time.Second: true, 257 * time.Second: false, time.Hour: false, -2 * time.Second: true, -3 * time.Second: false},
		"3":  {60 * time.Second: true, 61 * time.Second: false},
		"-2": {60 * time.Second: true, 61 * time.Second: false},
		"10": {4096 * time.Second: true, 4097 * time.Second: false},
	} {
		for age, want := range ages {
			err := readChronyFixture(t, func(c *ChronyConfig, f *chronyFixture) {
				chronyReferenceAge(age)(c, f)
				f.sources = strings.ReplaceAll(f.sources, " 2 6 377 ", " 2 "+poll+" 377 ")
			})
			if (err == nil) != want {
				t.Errorf("poll %s reference age %v accepted=%v want %v", poll, age, err == nil, want)
			}
		}
	}
}

func TestChronyClockBoundsSampleAgeByPoll(t *testing.T) {
	for sample, want := range map[string]bool{
		"6 377 256": true, "6 377 257": false, "4 377 64": true, "4 377 65": false, "3 377 60": true, "3 377 61": false,
		"10 377 68m": true, "10 377 69m": false, "10 377 2h": false, "11 377 1": false, "x 377 1": false, "6 377 -": false,
	} {
		err := readChronyFixture(t, func(_ *ChronyConfig, f *chronyFixture) {
			f.sources = strings.Replace(f.sources, "^+ 198.51.100.2 2 6 377 11", "^+ 198.51.100.2 2 "+sample, 1)
		})
		if (err == nil) != want {
			t.Errorf("sample %q accepted=%v want %v", sample, err == nil, want)
		}
	}
}

func TestChronyClockAcceptsSelectableSourceState(t *testing.T) {
	for name, item := range map[string]struct {
		line string
		want bool
	}{
		"pinned":             {"^- 198.51.100.2 2 6 377 11 -4us[ -6us] +/- 1ms", true},
		"pinned stale":       {"^- 198.51.100.2 2 6 377 257 -4us[ -6us] +/- 1ms", false},
		"pinned unreachable": {"^- 198.51.100.2 2 6 000 11 -4us[ -6us] +/- 1ms", false},
		"falseticker":        {"^x 198.51.100.2 2 6 377 11 -4us[ -6us] +/- 1ms", false},
		"variable":           {"^~ 198.51.100.2 2 6 377 11 -4us[ -6us] +/- 1ms", false},
		"unpinned":           {"^+ 198.51.100.2 2 6 377 11 -4us[ -6us] +/- 1ms\n^- 203.0.113.8 2 6 000 9h -4us[ -6us] +/- 1ms", true},
	} {
		t.Run(name, func(t *testing.T) {
			err := readChronyFixture(t, func(_ *ChronyConfig, f *chronyFixture) {
				f.sources = strings.Replace(f.sources, "^+ 198.51.100.2 2 6 377 11 -4us[ -6us] +/- 1ms", item.line, 1)
			})
			if (err == nil) != item.want {
				t.Fatalf("accepted=%v want %v", err == nil, item.want)
			}
		})
	}
	if err := readChronyFixture(t, func(_ *ChronyConfig, f *chronyFixture) {
		f.sources = strings.Replace(f.sources, "^* 192.0.2.1", "^- 192.0.2.1", 1)
	}); err == nil {
		t.Fatal("an unselected reference grants clock readiness")
	}
}

func TestChronyClockBoundsSkew(t *testing.T) {
	for value, want := range map[string]bool{"100.000 ppm": true, "100.001 ppm": false} {
		err := readChronyFixture(t, func(_ *ChronyConfig, f *chronyFixture) {
			f.tracking = strings.Replace(f.tracking, "0.129 ppm", value, 1)
		})
		if (err == nil) != want {
			t.Errorf("skew %s accepted=%v want %v", value, err == nil, want)
		}
	}
}

func TestChronyClockBoundsCaptureWindow(t *testing.T) {
	for window, want := range map[time.Duration]bool{250 * time.Millisecond: true, 251 * time.Millisecond: false} {
		err := readChronyFixture(t, func(c *ChronyConfig, _ *chronyFixture) {
			evidence, calls := c.Evidence, 0
			c.Evidence = func() (Assessment, Capture, error) {
				a, capture, err := evidence()
				if calls++; calls == 2 {
					capture.CapturedElapsed, capture.DecisionElapsed = time.Second+window, time.Second+window
				}
				return a, capture, err
			}
		})
		if (err == nil) != want {
			t.Errorf("capture window %v accepted=%v want %v", window, err == nil, want)
		}
	}
}

func TestChronyClockBoundsAcquisitionDelay(t *testing.T) {
	err := readChronyFixture(t, func(c *ChronyConfig, f *chronyFixture) {
		c.Run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
			if args[len(args)-1] == "sources" {
				time.Sleep(300 * time.Millisecond)
			}
			return f.run(ctx, name, args...)
		}
	})
	if err == nil {
		t.Error("a 300 ms chronyc acquisition is accepted")
	}
}

// A real suspend moves boottime and the wall clock together. Only the monotonic clock stops.
func TestSystemCaptureRejectsSuspendBetweenReads(t *testing.T) {
	boot, mono, wall := time.Second, time.Second, time.Unix(10_000, 0)
	read, err := newSystemCapture(systemCaptureConfig{
		readClock: func(id int32) (time.Duration, error) {
			if id == clockBoottime {
				return boot, nil
			}
			return mono, nil
		},
		readBootID: func() (string, error) { return "boot-one", nil }, wallNow: func() time.Time { return wall }, processID: 42, processEpoch: "process-one",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := read(); err != nil {
		t.Fatal(err)
	}
	boot, wall = boot+10*time.Second, wall.Add(10*time.Second)
	if _, err := read(); err == nil {
		t.Error("a 10 s suspend keeps the capture epoch")
	}
}
