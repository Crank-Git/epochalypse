package service

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Crank-Git/epochalypse/internal/switches"
)

func ownerSwitchPage(t *testing.T, h capsuleHTTPFixture, api *switchAPI) string {
	t.Helper()
	mux := http.NewServeMux()
	api.ownerControls(mux, h.state.owner, false)
	request := httptest.NewRequest(http.MethodGet, "https://service.example/owner/switches", nil)
	request.AddCookie(&http.Cookie{Name: "__Host-epochalypse-session", Value: h.session, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, request)
	if w.Code != http.StatusOK {
		t.Fatalf("switch page: %d %s", w.Code, w.Body)
	}
	return w.Body.String()
}

func TestSwitchShowsSignedReleaseBoundary(t *testing.T) {
	h, token := newSwitchHTTP(t)
	draft := decodeSwitchRecord(t, h.send(countdownRequest(http.MethodPost, "/api/v1/switches", `{}`, token)))
	if draft.ReleaseStatus(time.Now()) != nil {
		t.Fatal("a draft reports a release boundary")
	}
	arm, proof := signedSwitchRenewalEvidence(t, draft, true)
	partial := proof
	partial.ConfirmedRequest, partial.ConfirmedReceipts = arm.Request, arm.Armed
	partial.Receipts = proof.Receipts[:2]
	direct := partial
	direct.Receipts = proof.Receipts
	armed := draft.CreatedAt.Unix() + draft.IntervalSeconds
	for _, tc := range []struct {
		name, path string
		evidence   any
		deadline   int64
		active     string
	}{
		{"armed", "/arm", arm, armed, "Armed — three matching durable receipts"},
		{"uncertain renewal", "/checkins", partial, armed, "Uncertain outcome — incomplete receipts do not prove rejection."},
		{"receipts of an unconfirmed request", "/checkins", direct, armed + 1, "Renewed — three matching durable receipts confirm the request."},
		{"confirmed renewal", "/checkins", proof, armed + 1, "Renewed — three matching durable receipts confirm the request."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, err := json.Marshal(tc.evidence)
			if err != nil {
				t.Fatal(err)
			}
			w := h.send(countdownRequest(http.MethodPost, "/api/v1/switches/"+draft.ID+tc.path, string(data), token))
			var view struct {
				Release *switches.ReleaseStatus `json:"release_status"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil || view.Release == nil {
				t.Fatalf("release status: %d %s %v", w.Code, w.Body, err)
			}
			boundary := tc.deadline + draft.GraceSeconds
			if *view.Release != (switches.ReleaseStatus{Deadline: tc.deadline, Boundary: boundary}) {
				t.Fatalf("release status=%+v, want deadline %d", *view.Release, tc.deadline)
			}
			api := &switchAPI{store: h.state.switches, slots: make(chan struct{}, 1)}
			api.now = func() time.Time { return time.Unix(boundary-1, 0) }
			if page := ownerSwitchPage(t, h, api); !strings.Contains(page, tc.active) || strings.Contains(page, "Release boundary passed") {
				t.Fatalf("page before the boundary: %s", page)
			}
			api.now = func() time.Time { return time.Unix(boundary, 0) }
			page := ownerSwitchPage(t, h, api)
			if !strings.Contains(page, "Release boundary passed — the agents can publish the content now.") || strings.Contains(page, tc.active) {
				t.Fatalf("page after the boundary: %s", page)
			}
		})
	}
}

func TestProductionServerRefusesOnlyNewSwitchAuthority(t *testing.T) {
	h, token := newSwitchHTTP(t)
	draft := decodeSwitchRecord(t, h.send(countdownRequest(http.MethodPost, "/api/v1/switches", `{}`, token)))
	arm, proof := signedSwitchRenewalEvidence(t, draft, true)
	armData, err := json.Marshal(arm)
	if err != nil {
		t.Fatal(err)
	}
	proofData, err := json.Marshal(proof)
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/switches/" + draft.ID
	production := func() capsuleHTTPFixture {
		h.state.production = true
		mux := http.NewServeMux()
		h.state.routes(mux, false)
		h.handler = mux
		return h
	}
	lab := h
	h = production()
	for target, body := range map[string]string{"/api/v1/switches": `{}`, path + "/arm": string(armData)} {
		w := h.send(countdownRequest(http.MethodPost, target, body, token))
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "production_disabled") {
			t.Fatalf("production permits %s: %d %s", target, w.Code, w.Body)
		}
	}
	if w := lab.send(countdownRequest(http.MethodPost, path+"/arm", string(armData), token)); w.Code != 200 {
		t.Fatalf("lab arm evidence: %d %s", w.Code, w.Body)
	}
	if w := h.send(countdownRequest(http.MethodPost, path+"/checkins", string(proofData), token)); w.Code != 200 {
		t.Fatalf("production blocks check-in evidence: %d %s", w.Code, w.Body)
	}
	if w := h.send(countdownRequest(http.MethodGet, path, "", token)); w.Code != 200 {
		t.Fatalf("production blocks status: %d %s", w.Code, w.Body)
	}
}

func TestOpenMainStateSelectsProductionSwitchPolicy(t *testing.T) {
	for environment, want := range map[string]bool{"lab": false, "production": true} {
		state, err := openMainState(Config{Environment: environment, StateDir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		if state.production != want {
			t.Fatalf("%s production policy=%t", environment, state.production)
		}
		state.close()
	}
}
