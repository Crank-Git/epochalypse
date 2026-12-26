package service

import (
	"bytes"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestWindowFaultsLogTheirCause(t *testing.T) {
	h := newWindowHTTP(t)
	mux := http.NewServeMux()
	h.state.routes(mux, false)
	if err := h.state.windows.Close(); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(previous) })
	id := strings.Repeat("a", 32)
	deletion := h.request(`{"confirm":"` + id + `"}`)
	deletion.Method, deletion.URL.Path = http.MethodDelete, "/api/v1/windows/"+id
	for name, request := range map[string]*http.Request{
		"deletion":    deletion,
		"public page": httptest.NewRequest("GET", "https://localhost/windows/"+id, nil),
	} {
		// Earlier faults can use the complete log budget of the current second.
		time.Sleep(time.Until(time.Now().Truncate(time.Second).Add(time.Second)))
		output.Reset()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, request)
		if line := output.String(); w.Code != 503 || !strings.Contains(line, "request_id="+w.Header().Get("X-Request-ID")+" error=") || !strings.Contains(line, "handle is closed") {
			t.Errorf("%s returns %d and logs %q", name, w.Code, line)
		}
	}
}
