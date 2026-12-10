package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type memStore map[string]Client

func (m memStore) LookupByHash(_ context.Context, h string) (Client, bool) {
	c, ok := m[h]
	return c, ok
}

func TestNewAPIKey(t *testing.T) {
	plain, hash, err := NewAPIKey()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(plain, KeyPrefix) {
		t.Errorf("key %q missing prefix", plain)
	}
	if hash != HashKey(plain) || strings.Contains(hash, plain) {
		t.Error("hash must be SHA-256 of key and not contain it")
	}
	other, _, _ := NewAPIKey()
	if other == plain {
		t.Error("keys must be unique")
	}
}

func TestAPIKeyAuth(t *testing.T) {
	good, goodHash, _ := NewAPIKey()
	revoked, revokedHash, _ := NewAPIKey()
	store := memStore{
		goodHash:    {ID: "1", Name: "client-a", Hash: goodHash},
		revokedHash: {ID: "2", Name: "old", Hash: revokedHash, Revoked: true},
	}

	var gotClient string
	h := APIKeyAuth(store)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, _ := ClientFromContext(r.Context())
		gotClient = c.Name
	}))

	tests := []struct {
		name, header string
		want         int
	}{
		{"valid key", "Bearer " + good, http.StatusOK},
		{"no header", "", http.StatusUnauthorized},
		{"wrong scheme", "Basic " + good, http.StatusUnauthorized},
		{"empty key", "Bearer ", http.StatusUnauthorized},
		{"unknown key", "Bearer sk_nope", http.StatusUnauthorized},
		{"revoked key", "Bearer " + revoked, http.StatusUnauthorized},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotClient = ""
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			if tc.header != "" {
				req.Header.Set("Authorization", tc.header)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d", rec.Code, tc.want)
			}
			if tc.want == http.StatusOK && gotClient != "client-a" {
				t.Errorf("client in context = %q, want client-a", gotClient)
			}
		})
	}
}
