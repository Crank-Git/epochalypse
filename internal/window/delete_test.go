package window

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
)

func TestDeleteRemovesOneWindowWithItsRuns(t *testing.T) {
	s, w := observationStore(t, Limits{MaxObjects: 4, MaxBytes: 1 << 30})
	kept, err := s.Create(validInput(), testNow)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{w.ID, kept.ID} {
		if _, err := s.ReserveRun(id, observationTargets(), testNow); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Create(validInput(), testNow); !errors.Is(err, ErrQuota) {
		t.Fatalf("the quota is not full: %v", err)
	}
	for _, confirmation := range []string{"", kept.ID, strings.ToUpper(w.ID)} {
		if err := s.Delete(context.Background(), w.ID, confirmation); !errors.Is(err, ErrConfirmation) {
			t.Fatalf("confirmation %q: %v", confirmation, err)
		}
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.Delete(canceled, w.ID, w.ID); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled deletion: %v", err)
	}
	if _, err := s.Get(w.ID); err != nil {
		t.Fatalf("a rejected deletion changes the window: %v", err)
	}
	before, _ := s.Revision()
	if err := s.Delete(context.Background(), w.ID, w.ID); err != nil {
		t.Fatal(err)
	}
	if after, _ := s.Revision(); after <= before {
		t.Fatal("deletion keeps the previous DNS records in the cache")
	}
	if err := s.Delete(context.Background(), w.ID, w.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second deletion: %v", err)
	}
	if runs, _, err := s.ListRuns(kept.ID, ""); err != nil || len(runs) != 1 {
		t.Fatalf("deletion changes another window: %v %v", runs, err)
	}
	requireFreeObjects(t, s, 2)
}

func requireFreeObjects(t *testing.T, s *Store, count int) {
	t.Helper()
	for range count {
		if _, err := s.Create(validInput(), testNow); err != nil {
			t.Fatalf("deletion keeps a quota charge: %v", err)
		}
	}
}

func TestConcurrentDeletionLeavesNoOrphanRun(t *testing.T) {
	s, _ := observationStore(t, DefaultLimits())
	for range 40 {
		w, err := s.Create(validInput(), testNow)
		if err != nil {
			t.Fatalf("an orphan run blocks admission: %v", err)
		}
		var group sync.WaitGroup
		group.Go(func() {
			if _, err := s.ReserveRun(w.ID, observationTargets(), testNow); err != nil && !errors.Is(err, ErrNotFound) {
				t.Error(err)
			}
		})
		if err := s.Delete(context.Background(), w.ID, w.ID); err != nil {
			t.Fatal(err)
		}
		group.Wait()
	}
}
