package service

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestWindowFaultsLogTheirCause redirects the process error stream, because the fault log has no other output.
func TestWindowFaultsLogTheirCause(t *testing.T) {
	h := newWindowHTTP(t)
	mux := http.NewServeMux()
	h.state.routes(mux, false)
	if err := h.state.windows.Close(); err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("a", 32)
	for name, request := range map[string]func() *http.Request{
		"deletion": func() *http.Request {
			r := h.request(`{"confirm":"` + id + `"}`)
			r.Method, r.URL.Path = http.MethodDelete, "/api/v1/windows/"+id
			return r
		},
		"public page": func() *http.Request {
			return httptest.NewRequest("GET", "https://localhost/windows/"+id, nil)
		},
	} {
		path := filepath.Join(t.TempDir(), "stderr")
		output, err := os.Create(path) // #nosec G304 -- The test creates this synthetic file.
		if err != nil {
			t.Fatal(err)
		}
		previous := *os.Stderr
		*os.Stderr = *output
		// Earlier faults can use the complete log budget of the current second.
		found := false
		for range 30 {
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, request())
			log, _ := os.ReadFile(path) // #nosec G304 -- The test creates this synthetic file.
			if found = w.Code == 503 && strings.Contains(string(log), "request_id="+w.Header().Get("X-Request-ID")+" error=") && strings.Contains(string(log), "handle is closed"); found {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		*os.Stderr = previous
		_ = output.Close()
		if !found {
			t.Errorf("%s: the server hides the cause of a fault", name)
		}
	}
}
