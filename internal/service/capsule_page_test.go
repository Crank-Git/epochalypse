package service

import (
	"github.com/Crank-Git/epochalypse/internal/capsule"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCapsuleControlsRequireOwnerAndDiscloseTrustBeforeUpload(t *testing.T) {
	h := newCapsuleHTTP(t)
	for _, path := range []string{"/owner/capsules", "/owner/capsules.js"} {
		request := httptest.NewRequest("GET", "https://localhost"+path, nil)
		denied := httptest.NewRecorder()
		h.handler.ServeHTTP(denied, request)
		if denied.Code != 401 {
			t.Fatalf("anonymous %s: %d", path, denied.Code)
		}
		request.AddCookie(&http.Cookie{Name: "__Host-epochalypse-session", Value: h.session, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
		response := httptest.NewRecorder()
		h.handler.ServeHTTP(response, request)
		if response.Code != 200 {
			t.Fatalf("owner %s: %d %s", path, response.Code, response.Body)
		}
		if path == "/owner/capsules" {
			body := response.Body.String()
			if !strings.Contains(body, `<option value="tlock">`) || strings.Index(body, "plaintext through the server") > strings.Index(body, `<form`) {
				t.Fatal("tlock selection or pre-upload disclosure is absent")
			}
			for _, text := range []string{"Web preparation passes plaintext through the server", "server operator", "outage", "public data", "4 bytes", "tlock", "Create draft", "Publish capsule", "Export recovery bundle", "Delete local content", "Repeat the exact capsule identifier", "ciphertext only"} {
				if !strings.Contains(body, text) {
					t.Fatalf("missing %q", text)
				}
			}
			if !strings.Contains(response.Header().Get("Content-Security-Policy"), "script-src 'self'") {
				t.Fatal("script policy")
			}
		}
	}
}

func TestCapsulePageListsRetainedCapsulesAfterAReload(t *testing.T) {
	h := newCapsuleHTTP(t)
	record, err := h.api.store.Create(capsule.Input{Mode: capsule.ServerHeld, Kind: capsule.Text, Title: "<b>draft</b>", ReleaseAt: h.clock.Add(time.Hour)}, strings.NewReader("text"), *h.clock)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest("GET", "https://localhost/owner/capsules", nil)
	request.AddCookie(&http.Cookie{Name: "__Host-epochalypse-session", Value: h.session, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	response := httptest.NewRecorder()
	h.handler.ServeHTTP(response, request)
	body := response.Body.String()
	if response.Code != 200 || !strings.Contains(body, `data-open="`+record.ID+`"`) || !strings.Contains(body, "&lt;b&gt;draft&lt;/b&gt;") || !strings.Contains(body, "Private draft. Mode: server-held") {
		t.Fatalf("retained capsule is absent: %d %s", response.Code, body)
	}
}
