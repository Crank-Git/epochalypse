package agent

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	chronyOutputLimit = 64 << 10
	// This limit prevents an overflow. It exceeds each permitted clock error.
	maximumErrorSeconds = 60
)

// ChronyRunner executes one bounded chronyc command.
type ChronyRunner func(context.Context, string, ...string) ([]byte, error)

// ChronyConfig pins chrony and supplies independent clock evidence.
type ChronyConfig struct {
	Executable       string
	ExpectedVersion  string
	SourceIdentities []string
	Timeout          time.Duration
	Run              ChronyRunner
	Evidence         func() (Assessment, Capture, error)
	Profile          *Assessment
	Capture          func() (Capture, error)
}

// ChronyClock reads chrony state and applies operator-pinned clock evidence.
// The caller serializes the reads.
type ChronyClock struct {
	config ChronyConfig
	// trusted reports that the previous read gave a reading.
	trusted bool
	// discontinuous reports a capture failure that no chrony reference follows yet.
	discontinuous bool
	// superseded is the reference time that can precede the discontinuity.
	superseded time.Time
}

// NewChronyClock creates a read-only adapter for chrony 4.9.
func NewChronyClock(config ChronyConfig) (*ChronyClock, error) {
	if config.Executable == "" || config.ExpectedVersion != "4.9" || !validEvidenceMode(config) || !validSources(config.SourceIdentities) {
		return nil, errChronyEvidence
	}
	if config.Timeout == 0 {
		config.Timeout = 2 * time.Second
	}
	if config.Timeout < time.Millisecond || config.Timeout > 5*time.Second {
		return nil, errChronyEvidence
	}
	if config.Run == nil {
		config.Run = runChronyCommand
	}
	config.SourceIdentities = slices.Clone(config.SourceIdentities)
	if config.Profile != nil {
		profile := *config.Profile
		profile.SourceIdentities = slices.Clone(profile.SourceIdentities)
		config.Profile = &profile
	}
	return &ChronyClock{config: config}, nil
}

func validEvidenceMode(config ChronyConfig) bool {
	if config.Profile != nil || config.Capture != nil {
		return config.Evidence == nil && config.Profile != nil && config.Capture != nil
	}
	return config.Evidence != nil
}

func validSources(sources []string) bool {
	if len(sources) < 2 || len(sources) > 8 {
		return false
	}
	seen := make(map[string]bool, len(sources))
	for _, source := range sources {
		if strings.TrimSpace(source) != source || source == "" || seen[source] {
			return false
		}
		seen[source] = true
	}
	return true
}

// Read returns one decision-local lower UTC bound.
// A clock deviation is a fault only if it contradicts the previous reading.
// Without that reading, the deviation can be an ordinary correction after a restart or a source loss.
func (c *ChronyClock) Read() (Reading, error) {
	if c == nil || !validEvidenceMode(c.config) || c.config.Run == nil {
		return Reading{}, errChronyEvidence
	}
	trusted := c.trusted
	reading, err := c.read()
	c.trusted = err == nil
	if trusted && errors.Is(err, errClockDeviation) {
		return Reading{}, fmt.Errorf("%w: %w", ErrClockFault, err)
	}
	return reading, err
}

func (c *ChronyClock) read() (Reading, error) {
	started := time.Now()
	initialAssessment, initialCapture, err := c.beginAssessment()
	if err != nil {
		return Reading{}, c.captureFailure(err)
	}
	tracking, sources, err := c.readSnapshot()
	if err != nil {
		return Reading{}, err
	}
	assessment, capture, err := c.endAssessment(initialAssessment)
	if err != nil {
		return Reading{}, c.captureFailure(err)
	}
	if !c.validWindow(started, initialAssessment, initialCapture, assessment, capture) {
		return Reading{}, fmt.Errorf("%w: the acquisition is slow or changes its evidence", errChronyEvidence)
	}
	metrics, err := parseChronyTracking(string(tracking))
	if err != nil {
		return Reading{}, fmt.Errorf("%w: the tracking output is invalid", err)
	}
	if c.awaitsReference(metrics.referenceTime) {
		return Reading{}, fmt.Errorf("%w: no reference follows the clock discontinuity", errChronyEvidence)
	}
	return evaluateChrony(metrics, string(sources), assessment, capture, c.config.SourceIdentities)
}

// captureFailure records a discontinuity, because the earlier chrony evidence can describe another clock state.
func (c *ChronyClock) captureFailure(err error) error {
	if !errors.Is(err, errSlowCapture) {
		c.discontinuous = true
	}
	return errors.Join(errChronyEvidence, err)
}

// awaitsReference reports that chrony has no new reference since the last discontinuity.
func (c *ChronyClock) awaitsReference(reference time.Time) bool {
	if c.discontinuous {
		c.discontinuous, c.superseded = false, reference
	}
	if !c.superseded.IsZero() && reference.Equal(c.superseded) {
		return true
	}
	c.superseded = time.Time{}
	return false
}

func (c *ChronyClock) beginAssessment() (Assessment, Capture, error) {
	if c.config.Profile == nil {
		return c.config.Evidence()
	}
	capture, err := c.config.Capture()
	assessment := *c.config.Profile
	assessment.Epoch = capture.Epoch
	assessment.AssessedElapsed = capture.CapturedElapsed
	return assessment, capture, err
}

func (c *ChronyClock) endAssessment(initial Assessment) (Assessment, Capture, error) {
	if c.config.Profile == nil {
		return c.config.Evidence()
	}
	capture, err := c.config.Capture()
	return initial, capture, err
}

func (c *ChronyClock) readSnapshot() ([]byte, []byte, error) {
	version, err := c.command("-v")
	if err != nil || !chronyVersionMatches(string(version), c.config.ExpectedVersion) {
		return nil, nil, errors.Join(errChronyEvidence, err)
	}
	tracking, err := c.command("-n", "tracking")
	if err != nil {
		return nil, nil, errors.Join(errChronyEvidence, err)
	}
	sources, err := c.command("-n", "sources")
	if err != nil {
		return nil, nil, errors.Join(errChronyEvidence, err)
	}
	return tracking, sources, nil
}

func (c *ChronyClock) validWindow(started time.Time, before Assessment, beforeCapture Capture, after Assessment, afterCapture Capture) bool {
	return time.Since(started) <= 250*time.Millisecond && sameAssessment(before, after) &&
		sameSources(after.SourceIdentities, c.config.SourceIdentities) && validCaptureWindow(beforeCapture, afterCapture)
}

func evaluateChrony(metrics chronyMetrics, sources string, assessment Assessment, capture Capture, expected []string) (Reading, error) {
	if metrics.leap != "Normal" {
		return Reading{}, fmt.Errorf("%w: chrony is not synchronized", errChronyEvidence)
	}
	if metrics.offsetSeconds > float64(CandidateEpsilonSeconds) {
		return Reading{}, fmt.Errorf("%w: %w", errChronyEvidence, errClockDeviation)
	}
	// The error bound of chrony grows with the age of the reference, so the age needs no separate limit.
	if metrics.skewPPM > 100 || assessment.BaseUncertainty < 0 || metrics.errorBound > 500*time.Millisecond-assessment.BaseUncertainty {
		return Reading{}, fmt.Errorf("%w: the tracking state exceeds a clock limit", errChronyEvidence)
	}
	if !selectedSources(sources, expected, metrics.referenceID) {
		return Reading{}, fmt.Errorf("%w: a pinned source is unreachable or not selectable", errChronyEvidence)
	}
	if time.Unix(capture.UTCSeconds, 0).Sub(metrics.referenceTime) < -clockEpsilon {
		return Reading{}, fmt.Errorf("%w: the reference time is ahead of the wall clock", errChronyEvidence)
	}
	reading, err := AssessClock(assessment, capture)
	if err != nil {
		return Reading{}, errors.Join(errChronyEvidence, err)
	}
	return reading, nil
}

func validCaptureWindow(before, after Capture) bool {
	if before.Epoch != after.Epoch || before.CapturedElapsed < 0 || after.CapturedElapsed < before.DecisionElapsed || before.DecisionElapsed < before.CapturedElapsed || after.DecisionElapsed < after.CapturedElapsed {
		return false
	}
	return after.DecisionElapsed-before.CapturedElapsed <= 250*time.Millisecond
}

func sameAssessment(before, after Assessment) bool {
	return before.Epoch == after.Epoch && before.Implementation == after.Implementation && before.Provenance == after.Provenance &&
		slices.Equal(before.SourceIdentities, after.SourceIdentities) && before.ReferenceEvidence == after.ReferenceEvidence &&
		before.IndependenceEvidence == after.IndependenceEvidence && before.LeapPolicy == after.LeapPolicy &&
		before.AssessedElapsed == after.AssessedElapsed && before.BaseUncertainty == after.BaseUncertainty && before.RatePPM == after.RatePPM
}

func chronyVersionMatches(output, expected string) bool {
	output = strings.TrimSpace(output)
	prefix := "chronyc (chrony) version " + expected
	if !strings.HasPrefix(output, prefix) {
		return false
	}
	suffix := strings.TrimSpace(strings.TrimPrefix(output, prefix))
	return len(suffix) >= 2 && strings.HasPrefix(suffix, "(") && strings.HasSuffix(suffix, ")") && !strings.Contains(suffix, "\n")
}

func (c *ChronyClock) command(args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), c.config.Timeout)
	defer cancel()
	result, err := c.config.Run(ctx, c.config.Executable, args...)
	if err != nil {
		return nil, fmt.Errorf("run chronyc: %w", err)
	}
	if len(result) > chronyOutputLimit {
		return nil, errChronyEvidence
	}
	return result, nil
}

type chronyMetrics struct {
	offsetSeconds float64
	errorBound    time.Duration
	skewPPM       float64
	leap          string
	referenceTime time.Time
	referenceID   string
}

func parseChronyTracking(output string) (chronyMetrics, error) {
	fields, err := parseChronyFields(output)
	if err != nil {
		return chronyMetrics{}, err
	}
	return parseChronyMetrics(fields)
}

func parseChronyFields(output string) (map[string]string, error) {
	fields := make(map[string]string)
	for _, line := range strings.Split(output, "\n") {
		parts := strings.SplitN(line, ":", 2)
		if len(parts) == 2 {
			key := strings.TrimSpace(parts[0])
			if _, exists := fields[key]; exists {
				return nil, errChronyEvidence
			}
			fields[key] = strings.TrimSpace(parts[1])
		}
	}
	return fields, nil
}

func parseChronyMetrics(fields map[string]string) (chronyMetrics, error) {
	ref, err := time.Parse("Mon Jan _2 15:04:05 2006", fields["Ref time (UTC)"])
	if err != nil {
		return chronyMetrics{}, errChronyEvidence
	}
	offset, err := chronyValue(fields["System time"], " seconds")
	if err != nil {
		return chronyMetrics{}, err
	}
	delay, err := chronyValue(fields["Root delay"], " seconds")
	if err != nil {
		return chronyMetrics{}, err
	}
	dispersion, err := chronyValue(fields["Root dispersion"], " seconds")
	if err != nil {
		return chronyMetrics{}, err
	}
	skew, err := chronyValue(fields["Skew"], " ppm")
	if err != nil || delay < 0 || dispersion < 0 || skew < 0 {
		return chronyMetrics{}, errChronyEvidence
	}
	errorSeconds := math.Abs(offset) + dispersion + delay/2
	if !validClockNumber(errorSeconds) {
		return chronyMetrics{}, errChronyEvidence
	}
	errorSeconds = min(errorSeconds, maximumErrorSeconds)
	leap := fields["Leap status"]
	if leap == "" || fields["Reference ID"] == "" {
		return chronyMetrics{}, errChronyEvidence
	}
	referenceID := fields["Reference ID"]
	if left := strings.LastIndex(referenceID, "("); left >= 0 && strings.HasSuffix(referenceID, ")") {
		referenceID = referenceID[left+1 : len(referenceID)-1]
	}
	return chronyMetrics{offsetSeconds: math.Abs(offset), errorBound: time.Duration(math.Ceil(errorSeconds * float64(time.Second))), skewPPM: skew, leap: leap, referenceTime: ref, referenceID: referenceID}, nil
}

func chronyValue(value, suffix string) (float64, error) {
	parts := strings.Fields(strings.TrimPrefix(strings.TrimSpace(value), "+"))
	if len(parts) == 0 {
		return 0, errChronyEvidence
	}
	switch strings.Join(parts[1:], " ") {
	case strings.TrimSpace(suffix):
	case "seconds fast of NTP time", "seconds slow of NTP time":
		if suffix != " seconds" {
			return 0, errChronyEvidence
		}
	default:
		return 0, errChronyEvidence
	}
	number, err := strconv.ParseFloat(parts[0], 64)
	if err != nil || !validClockNumber(number) {
		return 0, errChronyEvidence
	}
	return number, nil
}

// selectedSources checks each pinned source and requires that chrony selects the reference.
func selectedSources(output string, expected []string, referenceID string) bool {
	selected := make(map[string]bool, len(expected))
	reference := false
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 6 || len(fields[0]) != 2 || !usableSource(fields, expected) {
			continue
		}
		if !validSelectedSource(fields, expected, selected) {
			return false
		}
		selected[fields[1]] = true
		reference = reference || fields[1] == referenceID && fields[0][1] == '*'
	}
	return reference && len(selected) == len(expected)
}

// usableSource accepts the ordinary state of a selectable source that chrony does not combine.
// An unpinned source in that state supplies no time, so it needs no check.
func usableSource(fields, expected []string) bool {
	state := fields[0][1]
	return state == '*' || state == '+' || state == '-' && slices.Contains(expected, fields[1])
}

func validSelectedSource(fields []string, expected []string, selected map[string]bool) bool {
	return slices.Contains(expected, fields[1]) && !selected[fields[1]] &&
		strings.ContainsRune("^=#", rune(fields[0][0])) && validReachability(fields[4])
}

func validReachability(value string) bool {
	reach, err := strconv.ParseUint(value, 8, 8)
	return err == nil && reach > 0
}

func sameSources(actual, expected []string) bool {
	if len(actual) != len(expected) {
		return false
	}
	set := make(map[string]bool, len(actual))
	for _, source := range actual {
		set[source] = true
	}
	for _, source := range expected {
		if !set[source] {
			return false
		}
	}
	return true
}

type boundedOutput struct{ data []byte }

func (b *boundedOutput) Write(data []byte) (int, error) {
	if len(data) > chronyOutputLimit-len(b.data) {
		return 0, errChronyEvidence
	}
	b.data = append(b.data, data...)
	return len(data), nil
}

func runChronyCommand(ctx context.Context, executable string, args ...string) ([]byte, error) {
	command := exec.CommandContext(ctx, executable, args...) // #nosec G204 -- The operator pins executable; the adapter supplies fixed arguments.
	var output boundedOutput
	command.Stdout = &output
	command.Stderr = &boundedOutput{}
	if err := command.Run(); err != nil {
		return nil, err
	}
	return output.data, nil
}
