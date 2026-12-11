package handlers

import (
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jonas/go_api/internal/auth"
	"github.com/jonas/go_api/internal/store"
)

// Auth serves login for the frontend app: e-mail + password gives a bearer token
// ("st_..."), used like an API key in "Authorization: Bearer <token>".
type Auth struct {
	Store   *store.Store
	Limiter *auth.LoginLimiter
}

type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

type loginResponse struct {
	Token     string     `json:"token"`
	ExpiresAt time.Time  `json:"expires_at"` // extended every time the token is used
	User      store.User `json:"user"`
}

var errLogin = errors.New("fel e-post eller lösenord")

// Login handles POST /auth/login {"email":"...","password":"..."}. No API key needed.
func (a Auth) Login(w http.ResponseWriter, r *http.Request) {
	var req loginRequest
	if !decode(w, r, &req) {
		return
	}
	email := store.NormalizeEmail(req.Email)
	if email == "" || req.Password == "" {
		writeError(w, http.StatusBadRequest, errors.New("email och password krävs"))
		return
	}
	keys := []string{"ip:" + clientIP(r), "email:" + email}
	if ok, wait := a.Limiter.Allowed(keys...); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		writeError(w, http.StatusTooManyRequests, errors.New("för många misslyckade inloggningar – försök igen om en stund"))
		return
	}

	u, err := a.Store.UserByEmail(r.Context(), email)
	switch {
	case errors.Is(err, store.ErrNotFound):
		auth.CheckDummy(req.Password) // same time as a real check: don't reveal which e-mails exist
		a.Limiter.Fail(keys...)
		writeError(w, http.StatusUnauthorized, errLogin)
		return
	case err != nil:
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	ok, err := auth.CheckPassword(u.PasswordHash, req.Password)
	if err != nil || !ok || u.Disabled {
		a.Limiter.Fail(keys...)
		writeError(w, http.StatusUnauthorized, errLogin)
		return
	}
	a.Limiter.Reset(keys...)

	token, hash, err := auth.NewSessionToken()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	expires, err := a.Store.CreateSession(r.Context(), u.ID, hash, r.UserAgent(), auth.SessionTTL)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	now := time.Now().UTC()
	u.LastLoginAt = &now
	writeJSON(w, http.StatusOK, loginResponse{Token: token, ExpiresAt: expires, User: u})
}

// Logout handles POST /auth/logout: the token in the request stops working.
func (a Auth) Logout(w http.ResponseWriter, r *http.Request) {
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !strings.HasPrefix(token, auth.SessionPrefix) {
		writeError(w, http.StatusBadRequest, errors.New("bara inloggningar (st_...) kan loggas ut – API-nycklar spärras med cmd/apikey"))
		return
	}
	if err := a.Store.DeleteSession(r.Context(), auth.HashKey(token)); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Me handles GET /auth/me: who the token belongs to.
func (a Auth) Me(w http.ResponseWriter, r *http.Request) {
	c, _ := auth.ClientFromContext(r.Context())
	if id, ok := strings.CutPrefix(c.ID, "u"); ok {
		if n, err := strconv.Atoi(id); err == nil {
			u, err := a.Store.UserByID(r.Context(), n)
			if err != nil {
				writeStoreError(w, err, "användaren")
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"type": "user", "user": u})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"type": "api_key", "name": c.Name})
}

// clientIP is the address the request came from (without port).
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
