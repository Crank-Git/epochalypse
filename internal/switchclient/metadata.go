package switchclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Crank-Git/epochalypse/internal/switchwire"
)

// Metadata retrieves bounded public metadata through the existing TLS identity pins.
func (h *HTTPSReplica) Metadata(ctx context.Context, endpoint, path string) ([]byte, int, error) {
	if path != "/healthz" && path != "/readyz" && path != "/version" {
		return nil, 0, errors.New("invalid metadata path")
	}
	data, response, err := h.metadata(ctx, endpoint, path)
	if response == nil {
		return nil, 0, err
	}
	return data, response.StatusCode, err
}

// AgentTime reads the time of one pinned agent. It supplies a plausibility check and no release authority.
func (h *HTTPSReplica) AgentTime(ctx context.Context, a switchwire.Agent) (time.Time, error) {
	_, response, err := h.metadata(ctx, strings.TrimRight(a.Endpoint, "/"), "/healthz")
	if err != nil {
		return time.Time{}, err
	}
	if response.StatusCode != http.StatusOK {
		return time.Time{}, fmt.Errorf("agent health status %d", response.StatusCode)
	}
	return http.ParseTime(response.Header.Get("Date"))
}

func (h *HTTPSReplica) metadata(ctx context.Context, endpoint, path string) ([]byte, *http.Response, error) {
	transport, err := h.transport(switchwire.Agent{Endpoint: endpoint})
	if err != nil {
		return nil, nil, err
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("metadata redirect refused") }}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+path, nil)
	if err != nil {
		return nil, nil, errors.New("invalid metadata endpoint")
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, nil, fmt.Errorf("metadata HTTPS request fails: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(response.Body, 4097))
	if err != nil || len(data) > 4096 {
		return nil, response, errors.Join(errors.New("invalid metadata response"), err)
	}
	return data, response, nil
}
