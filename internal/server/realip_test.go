package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRealIP(t *testing.T) {
	cases := []struct {
		name, remote, realIP, xff, want string
	}{
		{"proxy on the same machine", "127.0.0.1:5000", "203.0.113.7", "", "203.0.113.7:5000"},
		{"via the Docker bridge", "172.18.0.1:5000", "203.0.113.7", "", "203.0.113.7:5000"},
		{"X-Forwarded-For, last entry", "172.17.0.1:5000", "", "1.1.1.1, 203.0.113.7", "203.0.113.7:5000"},
		{"IPv6 client", "[::1]:5000", "2001:db8::1", "", "[2001:db8::1]:5000"},
		{"untrusted sender can't spoof", "198.51.100.2:5000", "203.0.113.7", "", "198.51.100.2:5000"},
		{"LAN device can't spoof", "192.168.1.20:5000", "203.0.113.7", "", "192.168.1.20:5000"},
		{"garbage header is ignored", "127.0.0.1:5000", "not-an-ip", "", "127.0.0.1:5000"},
		{"no header", "127.0.0.1:5000", "", "", "127.0.0.1:5000"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var got string
			h := realIP(DefaultTrustedProxies, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = r.RemoteAddr }))
			r := httptest.NewRequest("GET", "/", nil)
			r.RemoteAddr = c.remote
			if c.realIP != "" {
				r.Header.Set("X-Real-IP", c.realIP)
			}
			if c.xff != "" {
				r.Header.Set("X-Forwarded-For", c.xff)
			}
			h.ServeHTTP(httptest.NewRecorder(), r)
			if got != c.want {
				t.Fatalf("RemoteAddr = %q, want %q", got, c.want)
			}
		})
	}
}
