package agent

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/Crank-Git/epochalypse/internal/switchwire"
)

func TestOpenReadsRetainedJournalFixtures(t *testing.T) {
	for _, version := range []string{"authority-v1", "authority-v2"} {
		t.Run(version, func(t *testing.T) {
			config := authorityTestConfig(t)
			config.MaxRecordBytes = 1024
			if err := Initialize(config); err != nil {
				t.Fatal(err)
			}
			for name, target := range map[string]string{
				authorityJournalName:    filepath.Join(config.Directory, authorityJournalName),
				authorityCheckpointName: filepath.Join(config.CheckpointDirectory, authorityCheckpointName),
			} {
				data, err := os.ReadFile(filepath.Join("testdata", version, name)) // #nosec G304 -- The test reads its tracked fixture.
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(target, data, 0o600); err != nil { // #nosec G703 -- The target is in the test's temporary directory.
					t.Fatal(err)
				}
			}
			journal, err := Open(config)
			if err != nil {
				t.Fatalf("fixture: %v", err)
			}
			want := authorityTestState()
			want.Generation = 3
			state, err := journal.Snapshot()
			if err != nil || !equalAuthorityState(state, want) {
				t.Fatalf("fixture state=%+v error=%v", state, err)
			}
			want.Generation = 4
			if _, err := journal.Commit(want); err != nil {
				t.Fatal(err)
			}
			if err := journal.Close(); err != nil {
				t.Fatal(err)
			}
			journal, err = Open(config)
			if err != nil {
				t.Fatalf("reopen after commit: %v", err)
			}
			defer func() { _ = journal.Close() }()
			if state, err = journal.Snapshot(); err != nil || !equalAuthorityState(state, want) {
				t.Fatalf("extended state=%+v error=%v", state, err)
			}
		})
	}
}

func TestJournalRetainsLargeContentAcrossManyCheckins(t *testing.T) {
	config := authorityTestConfig(t)
	config.MaxJournalBytes = 5 << 20
	if err := Initialize(config); err != nil {
		t.Fatal(err)
	}
	journal, err := Open(config)
	if err != nil {
		t.Fatal(err)
	}
	state := authorityTestState()
	state.Ciphertext = bytes.Repeat([]byte("ciphertext"), 40<<10)
	for state.Generation <= 100 {
		if _, err := journal.Commit(state); err != nil {
			t.Fatalf("generation %d: %v", state.Generation, err)
		}
		state.Generation++
	}
	state.Generation--
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	journal, err = Open(config)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = journal.Close() }()
	retained, err := journal.Snapshot()
	if err != nil || !equalAuthorityState(retained, state) {
		t.Fatalf("restart changes retained content: generation=%d error=%v", retained.Generation, err)
	}
}

func TestJournalStoresChangedContent(t *testing.T) {
	config := authorityTestConfig(t)
	if err := Initialize(config); err != nil {
		t.Fatal(err)
	}
	journal, err := Open(config)
	if err != nil {
		t.Fatal(err)
	}
	var state State
	for generation, content := range [][]byte{[]byte("first"), []byte("first"), []byte("second"), nil, []byte("third")} {
		state = authorityTestState()
		state.Generation, state.Ciphertext = uint64(generation+1), content // #nosec G115 -- The loop index is small and positive.
		if _, err := journal.Commit(state); err != nil {
			t.Fatal(err)
		}
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	journal, err = Open(config)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = journal.Close() }()
	if retained, err := journal.Snapshot(); err != nil || !equalAuthorityState(retained, state) {
		t.Fatalf("changed content is lost: %+v %v", retained, err)
	}
}

func TestOpenRejectsInvalidContentInheritance(t *testing.T) {
	for name, change := range map[string]func(first, second *diskRecord){
		"version one":        func(_, r *diskRecord) { r.Version = authorityFormatVersion },
		"own content":        func(_, r *diskRecord) { r.State.Ciphertext = []byte("replacement") },
		"no flag":            func(_, r *diskRecord) { r.InheritsCiphertext = false },
		"no prior content":   func(first, _ *diskRecord) { first.State.Ciphertext = nil },
		"unknown version":    func(_, r *diskRecord) { r.Version = authorityInheritVersion + 1 },
		"first record alone": func(first, _ *diskRecord) { first.Version, first.InheritsCiphertext = authorityInheritVersion, true },
	} {
		t.Run(name, func(t *testing.T) {
			config := authorityTestConfig(t)
			if err := Initialize(config); err != nil {
				t.Fatal(err)
			}
			state := authorityTestState()
			first := diskRecord{Version: authorityFormatVersion, Generation: 1, PreviousSHA256: hex.EncodeToString(make([]byte, sha256.Size)), State: state}
			state.Generation, state.Ciphertext = 2, nil
			second := diskRecord{Version: authorityInheritVersion, Generation: 2, InheritsCiphertext: true, State: state}
			change(&first, &second)
			data, hash := encodeJournalTestRecord(t, first)
			second.PreviousSHA256 = hex.EncodeToString(hash[:])
			tail, _ := encodeJournalTestRecord(t, second)
			assertInvalidJournalRetained(t, config, append(data, tail...))
		})
	}
}

func TestRemainingCheckinsIsLowerBoundForEachLimit(t *testing.T) {
	for name, limit := range map[string]func(*Journal, int64){
		"records": func(j *Journal, _ int64) { j.config.MaxJournalRecords = j.state.Generation + 12 },
		"bytes": func(j *Journal, size int64) {
			j.config.MaxJournalBytes = size + 3*(int64(j.config.MaxRecordBytes)+48) + 100<<10
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, tr, next := armedCheckinFixture(t)
			info, err := f.journal.journal.Stat()
			if err != nil {
				t.Fatal(err)
			}
			limit(f.journal, info.Size())
			promised, armed := f.journal.remainingCheckins()
			if !armed || promised == 0 {
				t.Fatalf("remaining check-ins=%d armed=%t", promised, armed)
			}
			accepted := uint64(0)
			for ; accepted < 1000; accepted++ {
				request, err := switchwire.SignFrame(next, f.ownerKey)
				if err != nil {
					t.Fatal(err)
				}
				response := sendCheckin(t, tr, request)
				if response.Code == http.StatusInsufficientStorage {
					break
				}
				if response.Code != http.StatusOK {
					t.Fatalf("check-in %d status=%d body=%s", accepted, response.Code, response.Body)
				}
				remaining, err := strconv.ParseUint(response.Header().Get(switchwire.RemainingCheckinsHeader), 10, 64)
				if err != nil || remaining+accepted+1 < promised {
					t.Fatalf("check-in %d reports %d after a promise of %d: %v", accepted, remaining, promised, err)
				}
				next.State.Sequence++
			}
			if accepted < promised || accepted == 1000 {
				t.Fatalf("accepted check-ins=%d promised=%d", accepted, promised)
			}
			if remaining, armed := f.journal.remainingCheckins(); !armed || remaining != 0 {
				t.Fatalf("exhausted journal reports %d", remaining)
			}
		})
	}
}

func TestReadinessReportsRemainingCheckinsOnlyWhenArmed(t *testing.T) {
	f, tr, _ := armedCheckinFixture(t)
	service := &Service{journal: f.journal, transitions: tr, synthetic: true}
	if report := service.Readiness(); report.RemainingCheckins == nil || *report.RemainingCheckins == 0 {
		t.Fatalf("armed report=%+v", report)
	}
	tr.clock = func() (Reading, error) { return Reading{}, errors.New("clock loss") }
	if err := tr.Publish(); !errors.Is(err, ErrClock) {
		t.Fatal(err)
	}
	if report := service.Readiness(); report.RemainingCheckins != nil {
		t.Fatal("a latched agent promises check-ins")
	}
}
