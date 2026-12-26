package owner

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The first clock reader is the slowest, so a clock value from outside the transaction reaches the store late.
func TestParallelRequestsKeepTheOwnerSession(t *testing.T) {
	for _, route := range []string{"guard", "page"} {
		t.Run(route, func(t *testing.T) {
			s := sessionStore(t)
			start := time.Now().UTC()
			token, err := s.SignIn([]byte("synthetic"), start)
			if err != nil {
				t.Fatal(err)
			}
			var calls atomic.Int64
			s.webNow = func() time.Time {
				call := calls.Add(1)
				if call == 1 {
					time.Sleep(50 * time.Millisecond)
				}
				return start.Add(time.Duration(call) * time.Millisecond)
			}
			handler := http.HandlerFunc(s.page)
			if route == "guard" {
				handler = s.RequireOwner(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP
			}
			var wg sync.WaitGroup
			for range 4 {
				wg.Go(func() {
					r := httptest.NewRequest("GET", "https://localhost/owner", nil)
					r.Header.Set("Cookie", cookieName+"="+token)
					handler(httptest.NewRecorder(), r)
				})
			}
			wg.Wait()
			if _, err := s.Authenticate(token, start.Add(time.Second)); err != nil {
				t.Fatalf("parallel requests sign the owner out: %v", err)
			}
			if calls.Load() < 4 {
				t.Fatalf("requests ignore the session clock: %d reads", calls.Load())
			}
		})
	}
}
