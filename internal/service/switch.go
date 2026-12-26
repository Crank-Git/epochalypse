package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Crank-Git/epochalypse/internal/capsule"
	"github.com/Crank-Git/epochalypse/internal/installation"
	"github.com/Crank-Git/epochalypse/internal/owner"
	"github.com/Crank-Git/epochalypse/internal/switches"
)

type switchAPI struct {
	store *switches.Store
	now   func() time.Time
	slots chan struct{}
	// production refuses new switch authority until the maintainer accepts production use.
	production bool
}

func (api *switchAPI) routes(mux *http.ServeMux, owners *owner.Store, lab bool) {
	api.ownerControls(mux, owners, lab)
	for _, path := range []string{"/api/v1/switches", "/api/v1/switches/{id}"} {
		mux.Handle(path, owner.SecureHandler(lab, owners.RequireScope("switch:write", http.HandlerFunc(api.serve))))
	}
	mux.Handle("/api/v1/switches/{id}/arm", owner.SecureHandler(lab, owners.RequireScope("switch:write", http.HandlerFunc(api.armEvidence))))
	mux.Handle("/api/v1/switches/{id}/checkins", owner.SecureHandler(lab, owners.RequireAnyScope(http.HandlerFunc(api.armEvidence), "switch:checkin", "switch:write")))
}

func (api *switchAPI) armEvidence(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	r = r.WithContext(ctx)
	if err := http.NewResponseController(w).SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		switchDomainError(w, err)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		switchError(w, 405, "method_not_allowed", "Use POST.")
		return
	}
	if api.store == nil || api.slots == nil {
		switchDomainError(w, switches.ErrUnavailable)
		return
	}
	// Check-in evidence stays available, because it belongs to existing authority.
	if api.production && strings.HasSuffix(r.URL.Path, "/arm") {
		switchDomainError(w, errProductionSwitch)
		return
	}
	select {
	case api.slots <- struct{}{}:
		defer func() { <-api.slots }()
	default:
		switchError(w, 429, "too_many_requests", "Switch work is busy. Try again.")
		return
	}
	record, err := api.observeEvidence(w, r)
	if err != nil {
		switchDomainError(w, err)
		return
	}
	status := http.StatusAccepted
	if record.State == switches.StateArmed {
		status = http.StatusOK
	}
	switchJSON(w, status, api.view(record))
}

var errProductionSwitch = errors.New("production switch use is disabled")

func (api *switchAPI) observeEvidence(w http.ResponseWriter, r *http.Request) (switches.Record, error) {
	if strings.HasSuffix(r.URL.Path, "/checkins") {
		var evidence switches.RenewalEvidence
		if err := switchEvidenceBody(w, r, &evidence); err != nil {
			return switches.Record{}, err
		}
		return api.store.ObserveRenewal(r.Context(), r.PathValue("id"), evidence)
	}
	evidence, err := switchArmBody(w, r)
	if err != nil {
		return switches.Record{}, err
	}
	return api.store.ObserveArm(r.Context(), r.PathValue("id"), evidence)
}

type switchView struct {
	switches.Record
	Status  *switches.RenewalStatus `json:"renewal_status,omitempty"`
	Release *switches.ReleaseStatus `json:"release_status,omitempty"`
}

// Passed reports that the retained evidence permits a release.
func (v switchView) Passed() bool { return v.Release != nil && v.Release.Passed }

func (api *switchAPI) view(record switches.Record) switchView {
	return switchView{Record: record, Status: record.RenewalStatus(), Release: record.ReleaseStatus(api.now())}
}

func switchArmBody(w http.ResponseWriter, r *http.Request) (switches.ArmEvidence, error) {
	var evidence switches.ArmEvidence
	if err := switchEvidenceBody(w, r, &evidence); err != nil {
		return evidence, err
	}
	if evidence.OwnerKey == [32]byte{} {
		return evidence, switches.ErrInput
	}
	return evidence, nil
}

func switchEvidenceBody(w http.ResponseWriter, r *http.Request, evidence any) error {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" || r.URL.RawQuery != "" {
		return switches.ErrInput
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, switches.MaxRecordBytes))
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if !utf8.Valid(data) || decoder.Decode(evidence) != nil || decoder.Decode(&struct{}{}) != io.EOF {
		return switches.ErrInput
	}
	return nil
}

func (api *switchAPI) serve(w http.ResponseWriter, r *http.Request) {
	method := "POST"
	if r.PathValue("id") != "" {
		method = "GET, DELETE"
	}
	if !slices.Contains(strings.Split(method, ", "), r.Method) {
		w.Header().Set("Allow", method)
		switchError(w, 405, "method_not_allowed", "Use "+method+".")
		return
	}
	if r.URL.RawQuery != "" {
		switchDomainError(w, switches.ErrInput)
		return
	}
	if api.store == nil || api.slots == nil {
		switchDomainError(w, switches.ErrUnavailable)
		return
	}
	select {
	case api.slots <- struct{}{}:
		defer func() { <-api.slots }()
	default:
		w.Header().Set("Retry-After", "1")
		switchError(w, 429, "too_many_requests", "Switch work is busy. Try again.")
		return
	}
	api.work(w, r)
}

func (api *switchAPI) work(w http.ResponseWriter, r *http.Request) {
	controller := http.NewResponseController(w)
	deadline := time.Now().Add(10 * time.Second)
	for _, err := range []error{controller.SetReadDeadline(deadline), controller.SetWriteDeadline(deadline.Add(5 * time.Second))} {
		if err != nil && !errors.Is(err, http.ErrNotSupported) {
			switchDomainError(w, err)
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	r = r.WithContext(ctx)
	if err := ctx.Err(); err != nil {
		switchDomainError(w, err)
		return
	}
	if r.Method == "POST" {
		api.create(w, r)
		return
	}
	if r.Method == "DELETE" {
		api.delete(w, r)
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1))
	if err != nil || len(data) != 0 {
		switchDomainError(w, switches.ErrInput)
		return
	}
	record, err := api.store.Get(r.PathValue("id"))
	if err != nil {
		switchDomainError(w, err)
		return
	}
	switchJSON(w, 200, api.view(record))
}

func (api *switchAPI) delete(w http.ResponseWriter, r *http.Request) {
	confirmation, err := deleteConfirmation(w, r)
	if errors.Is(err, capsule.ErrInput) {
		err = switches.ErrInput
	}
	if err == nil {
		err = api.store.Delete(r.Context(), r.PathValue("id"), confirmation)
	}
	if err != nil {
		switchDomainError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (api *switchAPI) create(w http.ResponseWriter, r *http.Request) {
	if api.production {
		switchDomainError(w, errProductionSwitch)
		return
	}
	input, err := switchBody(w, r)
	if err != nil {
		switchDomainError(w, err)
		return
	}
	record, err := api.store.Create(r.Context(), input, api.now())
	if err != nil {
		switchDomainError(w, err)
		return
	}
	w.Header().Set("Location", "/api/v1/switches/"+record.ID)
	switchJSON(w, 201, record)
}

func switchBody(w http.ResponseWriter, r *http.Request) (switches.Input, error) {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		return switches.Input{}, switches.ErrInput
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
	if err != nil {
		return switches.Input{}, err
	}
	if !utf8.Valid(data) {
		return switches.Input{}, switches.ErrInput
	}
	var input switches.Input
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return input, switches.ErrInput
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&input) != nil || decoder.Decode(&struct{}{}) != io.EOF {
		return switches.Input{}, switches.ErrInput
	}
	return input, nil
}

func switchJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func switchError(w http.ResponseWriter, status int, code, message string) {
	owner.APIError(w, status, code, message, map[string]string{})
}

func switchDomainError(w http.ResponseWriter, err error) {
	var size *http.MaxBytesError
	switch {
	case errors.Is(err, switches.ErrInput):
		switchError(w, 400, "invalid_request", "Provide valid switch configuration or authenticated switch evidence.")
	case errors.As(err, &size):
		switchError(w, 413, "request_too_large", "The switch request exceeds its byte limit.")
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		switchError(w, 408, "request_timeout", "The switch request times out.")
	case errors.Is(err, errProductionSwitch):
		switchError(w, 403, "production_disabled", "Production switch use is disabled. Existing switches remain available.")
	case errors.Is(err, switches.ErrNotFound):
		switchError(w, 404, "not_found", "The switch does not exist.")
	case errors.Is(err, switches.ErrArmed):
		switchError(w, 409, "conflict", "The switch has arm evidence. Delete only an unarmed draft.")
	case errors.Is(err, installation.ErrQuota):
		switchError(w, 409, "quota_exceeded", "The retained state quota is full.")
	default:
		owner.LogFault(w, err)
		switchError(w, 503, "unavailable", "The switch service is unavailable.")
	}
}
