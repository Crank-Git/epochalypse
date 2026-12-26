package switchclient

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Crank-Git/epochalypse/internal/switchwire"
)

func diagnosticReplica(t *testing.T, handler http.HandlerFunc) (*HTTPSReplica, switchwire.Agent, *httptest.Server) {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	return &HTTPSReplica{Pins: map[string][32]byte{server.URL: sha256.Sum256(server.Certificate().RawSubjectPublicKeyInfo)}, Roots: roots}, switchwire.Agent{ID: "agent1", Endpoint: server.URL}, server
}

func TestHTTPSReplicaPreservesFailureCause(t *testing.T) {
	p, _, _ := armFixture(t)
	for name, item := range map[string]struct {
		change func(*HTTPSReplica, *httptest.Server)
		want   string
	}{
		"pin":     {func(h *HTTPSReplica, s *httptest.Server) { h.Pins[s.URL] = [32]byte{1} }, "agent TLS key does not match pin"},
		"trust":   {func(h *HTTPSReplica, _ *httptest.Server) { h.Roots = x509.NewCertPool() }, "certificate"},
		"refused": {func(_ *HTTPSReplica, s *httptest.Server) { s.Close() }, "connect"},
		"status":  {func(*HTTPSReplica, *httptest.Server) {}, `status 507: "agent journal has no remaining capacity"`},
	} {
		t.Run(name, func(t *testing.T) {
			h, a, server := diagnosticReplica(t, func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, "agent journal has no remaining capacity", http.StatusInsufficientStorage)
			})
			item.change(h, server)
			if _, err := h.Checkin(context.Background(), a, p.Prepare); err == nil || !strings.Contains(err.Error(), item.want) {
				t.Fatalf("check-in error=%v", err)
			}
			_, err := h.publicManifest(context.Background(), a, "switch")
			if err == nil || !strings.Contains(err.Error(), item.want) {
				t.Fatalf("public error=%v", err)
			}
		})
	}
}

func TestHTTPSReplicaBoundsAndQuotesAgentText(t *testing.T) {
	p, _, _ := armFixture(t)
	h, a, _ := diagnosticReplica(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "\x1b[31m"+strings.Repeat("x", 1<<20), http.StatusConflict)
	})
	_, err := h.Checkin(context.Background(), a, p.Prepare)
	if err == nil || strings.Contains(err.Error(), "\x1b") || len(err.Error()) > 600 {
		t.Fatalf("agent text error length=%d", len(err.Error()))
	}
}

func TestAgentTimeReadsPinnedAgent(t *testing.T) {
	want := time.Date(2026, 12, 26, 1, 2, 3, 0, time.UTC)
	status := http.StatusOK
	h, a, server := diagnosticReplica(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			t.Errorf("path=%s", r.URL.Path)
		}
		w.Header().Set("Date", want.Format(http.TimeFormat))
		w.WriteHeader(status)
	})
	a.Endpoint += "/"
	h.Pins[a.Endpoint] = h.Pins[server.URL]
	if got, err := h.AgentTime(context.Background(), a); err != nil || !got.Equal(want) {
		t.Fatalf("agent time=%v error=%v", got, err)
	}
	status = http.StatusServiceUnavailable
	if _, err := h.AgentTime(context.Background(), a); err == nil {
		t.Fatal("an unhealthy agent supplies a time")
	}
	h.Pins[server.URL] = [32]byte{1}
	if _, err := h.AgentTime(context.Background(), a); err == nil {
		t.Fatal("an unpinned agent supplies a time")
	}
}

func TestContentUploadUsesAgentTimeout(t *testing.T) {
	h := &HTTPSReplica{}
	for operation, want := range map[string]time.Duration{"prepare": 30 * time.Second, "arm": 5 * time.Second, "checkins": 5 * time.Second, "recover": 5 * time.Second} {
		if got := h.timeout(operation); got != want {
			t.Errorf("%s timeout=%v want %v", operation, got, want)
		}
	}
	h.requestTimeout = 20 * time.Second
	if h.timeout("arm") != 20*time.Second {
		t.Error("the test budget has no effect")
	}
}

func TestRecoverNeedsNoCiphertextDownload(t *testing.T) {
	owner, bundle, transport, handlers, _ := publicRecoveryFixture(t)
	for i := range handlers {
		next := handlers[i]
		handlers[i] = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/ciphertext") {
				t.Error("recovery downloads content that the bundle holds")
			}
			next.ServeHTTP(w, r)
		})
	}
	plaintext, err := Recover(context.Background(), bundle, owner, transport)
	if err != nil || string(plaintext) != "independent public recovery" {
		t.Fatalf("recover: %q %v", plaintext, err)
	}
	for i := 1; i < 3; i++ {
		handlers[i] = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "agent publication is unavailable", http.StatusNotFound)
		})
	}
	if _, err := Recover(context.Background(), bundle, owner, transport); err == nil || !strings.Contains(err.Error(), `agent agent-b: agent response status 404: "agent publication is unavailable"`) {
		t.Fatalf("recovery reason=%v", err)
	}
}
