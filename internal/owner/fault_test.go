package owner

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func captureFaults(t *testing.T) *bytes.Buffer {
	t.Helper()
	var output bytes.Buffer
	previous := faultLog.Writer()
	faultLog.SetOutput(&output)
	faultBudget.second, faultBudget.lines = 0, 0
	t.Cleanup(func() { faultLog.SetOutput(previous) })
	return &output
}

func TestServerFaultLogsCauseUnderResponseIdentifier(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Initialize([]byte("synthetic")); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	output := captureFaults(t)
	request := httptest.NewRequest(http.MethodGet, "https://localhost/api/v1/dashboard", nil)
	request.AddCookie(&http.Cookie{Name: cookieName, Value: strings.Repeat("s", 43), Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	w := httptest.NewRecorder()
	store.Handler(false).ServeHTTP(w, request)
	var body struct {
		Error struct {
			RequestID string `json:"request_id"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != http.StatusServiceUnavailable || body.Error.RequestID == "" {
		t.Fatalf("fault response: %d %s %v", w.Code, w.Body, err)
	}
	if line := output.String(); strings.Count(line, "\n") != 1 || !strings.Contains(line, "request_id="+body.Error.RequestID+" ") || !strings.Contains(line, "database not open") || strings.Contains(line, "sssss") {
		t.Fatalf("fault log=%q", line)
	}
	if strings.Contains(w.Body.String(), "database not open") {
		t.Fatal("the response exposes the internal cause")
	}
}

func TestServerFaultLogHasRateLimitAndOneLineForEachFault(t *testing.T) {
	output := captureFaults(t)
	faultBudget.second = time.Now().Unix()
	for range 5 * maxFaultLines {
		LogFault(httptest.NewRecorder(), errors.New("first\nsecond"))
	}
	// The loop can cross into the next second.
	if lines := strings.Count(output.String(), "\n"); lines < maxFaultLines || lines > 2*maxFaultLines {
		t.Fatalf("fault log lines=%d", lines)
	}
}
