package switchclient

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Crank-Git/epochalypse/internal/switchcontent"
	"github.com/Crank-Git/epochalypse/internal/switchwire"
)

// Recover returns authenticated content through independent public agents.
func Recover(ctx context.Context, bundle Bundle, owner ed25519.PublicKey, source *HTTPSReplica) ([]byte, error) {
	if source == nil {
		return nil, errors.New("public recovery transport is absent")
	}
	if err := validateBundle(bundle, owner); err != nil {
		return nil, err
	}
	enrollment, err := switchwire.AdmitCertificate(bundle.Plan.Certificate, bundle.Plan.CertificateSignature, owner)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	results := make(chan recoveredAgent, 3)
	for _, a := range enrollment.Agents {
		go func() {
			share, err := source.recoverAgent(ctx, a, bundle, enrollment)
			results <- recoveredAgent{id: a.ID, share: share, err: err}
		}()
	}
	var shares [][]byte
	var failures []error
	defer func() {
		for _, share := range shares {
			clear(share)
		}
	}()
	for range enrollment.Agents {
		result := <-results
		if result.err != nil {
			failures = append(failures, fmt.Errorf("agent %s: %w", result.id, result.err))
			continue
		}
		shares = append(shares, result.share)
	}
	for i := range shares {
		for j := i + 1; j < len(shares); j++ {
			// The validated bundle holds the ciphertext, so a slow connection needs only the small manifests.
			plaintext, err := switchcontent.Recover(bundle.Plan.Ciphertext, [][]byte{shares[i], shares[j]})
			if err == nil {
				return plaintext, nil
			}
			failures = append(failures, err)
		}
	}
	return nil, fmt.Errorf("two authenticated release shares are unavailable: %w", errors.Join(failures...))
}

type recoveredAgent struct {
	id    string
	share []byte
	err   error
}

func (h *HTTPSReplica) recoverAgent(ctx context.Context, a switchwire.Agent, b Bundle, enrollment switchwire.AdmittedEnrollment) ([]byte, error) {
	manifestBytes, err := h.publicManifest(ctx, a, b.Plan.State.Switch)
	if err != nil {
		return nil, err
	}
	var manifest switchwire.PublicManifest
	d := json.NewDecoder(bytes.NewReader(manifestBytes))
	d.DisallowUnknownFields()
	if d.Decode(&manifest) != nil || d.Decode(&struct{}{}) != io.EOF {
		return nil, errors.New("invalid public manifest")
	}
	return validatePublicManifest(manifest, a, b, enrollment)
}

func validatePublicManifest(m switchwire.PublicManifest, a switchwire.Agent, b Bundle, enrollment switchwire.AdmittedEnrollment) ([]byte, error) {
	if m.Version != 1 || !bytes.Equal(m.Certificate, b.Plan.Certificate) || !bytes.Equal(m.CertificateSignature, b.Plan.CertificateSignature) {
		return nil, errors.New("public enrollment is invalid")
	}
	if m.Release == nil {
		return nil, errors.New("the agent publishes no release")
	}
	accepted, err := switchwire.VerifyOwnerRequest(m.Accepted, enrollment)
	if err != nil || (accepted.Operation != switchwire.OperationArm && accepted.Operation != switchwire.OperationCheckin) || accepted.Phase != switchwire.PhaseArmed || !validPublicSuccessor(b.Plan.State, accepted.State) {
		return nil, errors.New("public accepted state is invalid")
	}
	release, err := switchwire.VerifyEnvelope(*m.Release, map[string]ed25519.PublicKey{a.ID: ed25519.PublicKey(a.SigningKey[:])})
	if err != nil || release.Operation != switchwire.OperationRelease || release.State != accepted.State || release.Phase != switchwire.PhaseStopped || release.Entries[0].Key != a.SigningKey {
		return nil, errors.New("public release signature or binding is invalid")
	}
	return bytes.Clone(release.Entries[0].Data), nil
}

func validPublicSuccessor(before, after switchwire.State) bool {
	seq, deadline := before.Sequence, before.Deadline
	before.Sequence, before.Deadline = after.Sequence, after.Deadline
	return before == after && after.Sequence >= seq && after.Deadline >= deadline
}

func (h *HTTPSReplica) publicManifest(ctx context.Context, a switchwire.Agent, id string) ([]byte, error) {
	const limit = 64 << 10
	transport, err := h.transport(a)
	if err != nil {
		return nil, err
	}
	defer transport.CloseIdleConnections()
	endpoint, err := url.Parse(a.Endpoint)
	if err != nil || endpoint.RawQuery != "" {
		return nil, errors.New("invalid public endpoint")
	}
	endpoint.Path = strings.TrimRight(endpoint.Path, "/") + "/agent/v1/public/switches/" + id
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil, errors.New("invalid public request")
	}
	client := &http.Client{Transport: transport, Timeout: h.timeout("recover"), CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return errors.New("public redirect refused") }}
	response, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("public HTTPS request fails: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return nil, statusError(response)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read public manifest: %w", err)
	}
	if len(data) > limit {
		return nil, errors.New("public manifest exceeds limit")
	}
	return data, nil
}
