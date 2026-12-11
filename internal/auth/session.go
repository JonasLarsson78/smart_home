package auth

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"time"
)

// SessionPrefix marks login tokens (API keys start with KeyPrefix).
const SessionPrefix = "st_"

// SessionTTL is how long a login lasts without being used; every use extends it.
const SessionTTL = 30 * 24 * time.Hour

// NewSessionToken returns a random login token and the hash to store (same scheme as API keys:
// only the hash is saved, so a leaked database can't be used to log in).
func NewSessionToken() (plain, hash string, err error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", "", fmt.Errorf("generate token: %w", err)
	}
	plain = SessionPrefix + base64.RawURLEncoding.EncodeToString(b)
	return plain, HashKey(plain), nil
}
