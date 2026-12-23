package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jonas/go_api/internal/auth"
	"github.com/jonas/go_api/internal/handlers"
)

type noKeys struct{}

func (noKeys) LookupByHash(context.Context, string) (auth.Client, bool) {
	return auth.Client{ID: "1", Name: "test"}, true
}

func TestRoutesUnderPrefix(t *testing.T) {
	h := Routes(noKeys{}, handlers.Plugs{}, handlers.Auth{}, nil, Prefix, LegacyPrefix)
	call := func(path string, key bool) (int, string) {
		req := httptest.NewRequest("GET", path, nil)
		if key {
			req.Header.Set("Authorization", "Bearer sk_test")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}

	if code, body := call("/api/v1/hello?name=Test", true); code != 200 || !strings.Contains(body, "Hello, Test!") {
		t.Fatalf("/api/v1/hello: %d %s", code, body)
	}
	for _, path := range []string{"/healthz", Prefix + "/healthz", LegacyPrefix + "/healthz"} {
		if code, _ := call(path, false); code != 200 {
			t.Fatalf("%s: %d", path, code)
		}
	}

	// Old path: 404 that points to the new one.
	code, body := call("/hello", true)
	var e map[string]string
	_ = json.Unmarshal([]byte(body), &e)
	if code != http.StatusNotFound || !strings.Contains(e["error"], "/api/home/v1/hello") {
		t.Fatalf("/hello: %d %s", code, body)
	}
	for _, path := range []string{"/api/v1/finnsinte", "/api/home/v1/finnsinte"} {
		if code, body := call(path, true); code != 404 || strings.Contains(body, "ligger under") {
			t.Fatalf("unknown under prefix %s: %d %s", path, code, body)
		}
	}
}

func TestPrefixes(t *testing.T) {
	get := func(h http.Handler, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("Authorization", "Bearer sk_test")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	// By default only the main prefix is served.
	if rec := get(Routes(noKeys{}, handlers.Plugs{}, handlers.Auth{}, nil), "/api/v1/hello"); rec.Code != 404 ||
		!strings.Contains(rec.Body.String(), "t.ex. /api/home/v1/hello") {
		t.Fatalf("/api/v1 by default: %d %s", rec.Code, rec.Body.String())
	}
	h := Routes(noKeys{}, handlers.Plugs{}, handlers.Auth{}, nil, Prefix, LegacyPrefix)
	if rec := get(h, "/api/home/v1/hello?name=A"); rec.Code != 200 || rec.Header().Get("Deprecation") != "" {
		t.Fatalf("main prefix: %d, Deprecation %q", rec.Code, rec.Header().Get("Deprecation"))
	}
	if rec := get(h, "/api/v1/hello?name=A"); rec.Code != 200 || rec.Header().Get("Deprecation") != "true" {
		t.Fatalf("old prefix: %d, Deprecation %q", rec.Code, rec.Header().Get("Deprecation"))
	}

	// Path values still work under a prefix, and only the given prefixes are served.
	h = Routes(noKeys{}, handlers.Plugs{}, handlers.Auth{}, nil, "/x/v2")
	if rec := get(h, "/x/v2/hello?name=B"); rec.Code != 200 || !strings.Contains(rec.Body.String(), "Hello, B!") {
		t.Fatalf("/x/v2/hello: %d %s", rec.Code, rec.Body.String())
	}
	if rec := get(h, "/api/v1/hello"); rec.Code != 404 || !strings.Contains(rec.Body.String(), "/x/v2") {
		t.Fatalf("/api/v1 when not configured: %d %s", rec.Code, rec.Body.String())
	}
}

// noAuthKeys rejects every key, to show /alexa doesn't depend on the API key.
type noAuthKeys struct{}

func (noAuthKeys) LookupByHash(context.Context, string) (auth.Client, bool) {
	return auth.Client{}, false
}

func TestAlexaRoute(t *testing.T) {
	alexa := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(299) })
	post := func(h http.Handler, path string) int {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("POST", path, strings.NewReader("{}")))
		return rec.Code
	}
	for _, path := range []string{"/alexa", Prefix + "/alexa", LegacyPrefix + "/alexa"} {
		if code := post(Routes(noAuthKeys{}, handlers.Plugs{}, handlers.Auth{}, alexa, Prefix, LegacyPrefix), path); code != 299 {
			t.Fatalf("POST %s without API key: %d, want the Alexa handler", path, code)
		}
		if code := post(Routes(noAuthKeys{}, handlers.Plugs{}, handlers.Auth{}, nil, Prefix, LegacyPrefix), path); code != http.StatusNotFound && code != http.StatusUnauthorized {
			t.Fatalf("POST %s when Alexa is off: %d, want 404/401", path, code)
		}
	}
}
