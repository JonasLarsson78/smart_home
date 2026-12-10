// Package auth implements machine-to-machine authentication with API keys.
//
// Only a SHA-256 hash of each key is stored, so a leaked key store cannot be
// used to call the API (the same idea as hashing passwords).
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// KeyPrefix makes keys easy to recognise (e.g. in secret scanners and logs).
const KeyPrefix = "sk_"

// Client is an API consumer identified by an API key.
type Client struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Hash      string    `json:"hash"`
	Revoked   bool      `json:"revoked"`
	CreatedAt time.Time `json:"created_at"`
}

// KeyStore looks up clients by the hash of their API key.
// Swap the file-based implementation for a database later without touching the middleware.
type KeyStore interface {
	LookupByHash(ctx context.Context, hash string) (Client, bool)
}

// NewAPIKey generates a random key. Show plain to the client once; store only hash.
func NewAPIKey() (plain, hash string, err error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", "", fmt.Errorf("generate key: %w", err)
	}
	plain = KeyPrefix + base64.RawURLEncoding.EncodeToString(b)
	return plain, HashKey(plain), nil
}

// HashKey returns the hex-encoded SHA-256 hash of a key.
func HashKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

type clientCtxKey struct{}

// ClientFromContext returns the authenticated client set by APIKeyAuth.
func ClientFromContext(ctx context.Context) (Client, bool) {
	c, ok := ctx.Value(clientCtxKey{}).(Client)
	return c, ok
}

// APIKeyAuth requires a valid, non-revoked key in "Authorization: Bearer <key>".
func APIKeyAuth(store KeyStore) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			if !ok || key == "" {
				unauthorized(w)
				return
			}
			client, found := store.LookupByHash(r.Context(), HashKey(key))
			if !found || client.Revoked {
				unauthorized(w)
				return
			}
			ctx := context.WithValue(r.Context(), clientCtxKey{}, client)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="api"`)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = w.Write([]byte(`{"error":"unauthorized"}` + "\n"))
}
