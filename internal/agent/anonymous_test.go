package agent

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Crank-Git/epochalypse/internal/switchwire"
)

// startUnfinishedBody sends a request whose body stays open until the test ends.
func startUnfinishedBody(t *testing.T, handler http.Handler, operation string) {
	t.Helper()
	reader, writer := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/agent/v1/switches/switch-1/"+operation, reader))
	}()
	// The handler reads the first byte, so the request holds every resource that it takes before the body.
	written := make(chan struct{})
	go func() { defer close(written); _, _ = writer.Write([]byte("{")) }()
	select {
	case <-written:
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("the handler ignores the request body")
	}
	t.Cleanup(func() { _ = writer.Close(); <-done })
}

func TestUnfinishedAnonymousBodiesDoNotBlockACheckin(t *testing.T) {
	for _, operation := range []string{"prepare", "arm", "checkins"} {
		t.Run(operation, func(t *testing.T) {
			f, tr, frame := armedCheckinFixture(t)
			for range 8 {
				startUnfinishedBody(t, tr.Handler(), operation)
			}
			request, err := switchwire.SignFrame(frame, f.ownerKey)
			if err != nil {
				t.Fatal(err)
			}
			if w := sendCheckin(t, tr, request); w.Code != http.StatusOK {
				t.Fatalf("anonymous bodies block the owner: %d %s", w.Code, w.Body)
			}
		})
	}
}

func TestAnonymousRequestsNeverReadTheClock(t *testing.T) {
	f, tr, frame := armedCheckinFixture(t)
	request, err := switchwire.SignFrame(frame, f.ownerKey)
	if err != nil {
		t.Fatal(err)
	}
	if w := sendCheckin(t, tr, request); w.Code != http.StatusOK {
		t.Fatal(w.Code)
	}
	calls := 0
	tr.clock = func() (Reading, error) { calls++; return Reading{}, ErrClock }
	handler := (&Service{journal: f.journal, transitions: tr}).Handler()
	for _, path := range []string{"/version", "/readyz", "/healthz", "/agent/v1/public/switches/switch-1", "/agent/v1/public/switches/switch-1/ciphertext"} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
	}
	// The public manifest contains the accepted request, so any client can send it again.
	if w := sendCheckin(t, tr, request); w.Code != http.StatusOK {
		t.Fatalf("exact replay: %d %s", w.Code, w.Body)
	}
	if state, err := f.journal.Snapshot(); err != nil || calls != 0 || state.UnsafeClock {
		t.Fatalf("anonymous requests read the clock %d times: %v", calls, err)
	}
}

func TestReplaysDoNotBlockANewCheckin(t *testing.T) {
	f, tr, frame := armedCheckinFixture(t)
	first, err := switchwire.SignFrame(frame, f.ownerKey)
	if err != nil {
		t.Fatal(err)
	}
	if w := sendCheckin(t, tr, first); w.Code != http.StatusOK {
		t.Fatal(w.Code)
	}
	tr.replaySlots <- struct{}{}
	if w := sendCheckin(t, tr, first); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("replays have no bound: %d", w.Code)
	}
	frame.State.Sequence, frame.State.Deadline = 3, 4701
	next, err := switchwire.SignFrame(frame, f.ownerKey)
	if err != nil {
		t.Fatal(err)
	}
	if w := sendCheckin(t, tr, next); w.Code != http.StatusOK {
		t.Fatalf("replays block the owner: %d %s", w.Code, w.Body)
	}
}

func TestCheckinBodyHasASmallBound(t *testing.T) {
	_, tr, _ := armedCheckinFixture(t)
	body, err := json.Marshal(transitionRequest{Ciphertext: make([]byte, maxOwnerBody)})
	if err != nil {
		t.Fatal(err)
	}
	for _, operation := range []string{"arm", "checkins"} {
		w := httptest.NewRecorder()
		tr.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/agent/v1/switches/switch-1/"+operation, bytes.NewReader(body)))
		if w.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("%s reads a large anonymous body: %d", operation, w.Code)
		}
	}
}
