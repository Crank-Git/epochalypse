package owner

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"mime"
	"net/http"
	"time"
)

const cookieName = "__Host-epochalypse-session"

var ownerPage = template.Must(template.New("owner").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Owner access — epochalypse</title></head>
<body><main><h1>Owner sign-in</h1>{{if .Error}}<p role="alert">Invalid credentials. Try again.</p>{{end}}
<form method="post" action="/owner/sign-in"><label for="password">Password</label>
<input type="hidden" name="csrf_token" value="{{.CSRF}}">
<input id="password" name="password" type="password" autocomplete="current-password" required maxlength="1024">
<button type="submit">Sign in</button></form></main></body></html>`))

// Handler returns the owner routes. The lab option permits local HTTP requests.
func (s *Store) Handler(lab bool) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /owner", s.page)
	mux.HandleFunc("GET /owner/style.css", dashboardStyle)
	mux.Handle("GET /api/v1/dashboard", s.RequireScope("read", http.HandlerFunc(s.dashboardJSON)))
	mux.HandleFunc("GET /api/v1/csrf", csrfBootstrap)
	mux.HandleFunc("POST /api/v1/session", s.signIn)
	mux.Handle("DELETE /api/v1/session", s.RequireOwner(http.HandlerFunc(s.signOut)))
	mux.HandleFunc("POST /owner/sign-in", s.signIn)
	mux.Handle("POST /owner/sign-out", s.RequireOwner(http.HandlerFunc(s.signOut)))
	mux.Handle("GET /api/v1/tokens", s.RequireOwner(http.HandlerFunc(s.listTokens)))
	mux.Handle("POST /api/v1/tokens", s.RequireOwner(http.HandlerFunc(s.createToken)))
	mux.Handle("DELETE /api/v1/tokens/{id}", s.RequireOwner(http.HandlerFunc(s.revokeToken)))
	return SecureHandler(lab, mux)
}

// SecureHandler applies the shared TLS and response safeguards to HTTP routes.
func SecureHandler(lab bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Request-ID", rand.Text())
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
		if !lab && r.TLS == nil {
			webError(w, http.StatusUpgradeRequired, "tls_required", "Use HTTPS.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func webError(w http.ResponseWriter, status int, code, message string) {
	APIError(w, status, code, message, map[string]string{})
}

// APIError writes the shared error format with specific validation fields.
func APIError(w http.ResponseWriter, status int, code, message string, fields map[string]string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{
		"code": code, "message": message, "fields": fields, "request_id": w.Header().Get("X-Request-ID"),
	}})
}

func (s *Store) page(w http.ResponseWriter, r *http.Request) {
	signedIn := false
	if cookie, err := r.Cookie(cookieName); err == nil && len(r.Header.Values("Authorization")) == 0 {
		_, err = s.authenticateSession(cookie.Value, s.webNow, true)
		if err != nil && !errors.Is(err, ErrCredentials) {
			LogFault(w, err)
			dashboardUnavailable(w)
			return
		}
		signedIn = err == nil
	}
	if signedIn {
		s.dashboardHTML(w, r)
		return
	}
	renderSignIn(w, r, false)
}

func renderSignIn(w http.ResponseWriter, r *http.Request, failed bool) {
	token := csrfToken(w, r)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = ownerPage.Execute(w, struct {
		Error bool
		CSRF  string
	}{failed, token})
}

func credentials(w http.ResponseWriter, r *http.Request) (string, error) {
	if r.ContentLength > 8192 {
		return "", &http.MaxBytesError{Limit: 8192}
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	if r.URL.Path == "/owner/sign-in" {
		if err := r.ParseForm(); err != nil {
			return "", err
		}
		return r.PostForm.Get("password"), nil
	}
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		return "", errors.New("require JSON")
	}
	var body struct {
		Password string `json:"password"`
	}
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		return "", err
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return "", errors.New("require one document")
	}
	return body.Password, nil
}

func (s *Store) signIn(w http.ResponseWriter, r *http.Request) {
	if !requireCSRF(w, r) {
		return
	}
	password, err := credentials(w, r)
	if err != nil {
		var sizeError *http.MaxBytesError
		if errors.As(err, &sizeError) {
			webError(w, 413, "request_too_large", "The request exceeds 8192 bytes.")
			return
		}
		webError(w, 400, "invalid_request", "Provide a password in the request body.")
		return
	}
	token, err := s.login.attempt(peerSource(r.RemoteAddr), s.webNow, func(now time.Time) (string, error) {
		return s.SignIn([]byte(password), now)
	})
	if errors.Is(err, errLoginLimited) {
		w.Header().Set("Retry-After", "900")
		webError(w, 429, "invalid_credentials", "Invalid credentials.")
		return
	}
	if errors.Is(err, ErrCredentials) {
		if r.URL.Path == "/owner/sign-in" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(401)
			renderSignIn(w, r, true)
			return
		}
		webError(w, 401, "invalid_credentials", "Invalid credentials.")
		return
	}
	if err != nil {
		LogFault(w, err)
		webError(w, 503, "unavailable", "Owner access is unavailable.")
		return
	}
	setSessionCookie(w, token, 0)
	if r.URL.Path == "/owner/sign-in" {
		http.Redirect(w, r, "/owner", http.StatusSeeOther)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func setSessionCookie(w http.ResponseWriter, token string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: token, Path: "/", Secure: true,
		HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: maxAge})
}

func (s *Store) signOut(w http.ResponseWriter, r *http.Request) {
	cookie, err := r.Cookie(cookieName)
	if err != nil {
		webError(w, 401, "invalid_credentials", "Invalid credentials.")
		return
	}
	if err := s.SignOut(cookie.Value); err != nil {
		if errors.Is(err, ErrCredentials) {
			webError(w, 401, "invalid_credentials", "Invalid credentials.")
			return
		}
		LogFault(w, err)
		webError(w, 503, "unavailable", "Owner access is unavailable.")
		return
	}
	setSessionCookie(w, "", -1)
	if r.URL.Path == "/owner/sign-out" {
		http.Redirect(w, r, "/owner", http.StatusSeeOther)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
