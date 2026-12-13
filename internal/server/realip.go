package server

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// DefaultTrustedProxies: a reverse proxy on the same machine (e.g. aaPanel's nginx) reaches the
// container from loopback or from Docker's bridge network (172.16.0.0/12).
var DefaultTrustedProxies = []netip.Prefix{
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("::1/128"),
	netip.MustParsePrefix("172.16.0.0/12"),
}

// realIP replaces r.RemoteAddr with the client address the proxy put in X-Real-IP (or the last
// address in X-Forwarded-For), but only when the request comes from a trusted proxy – anyone
// else could just send the header. Login rate limiting and the request log then see the real
// client instead of the proxy.
func realIP(trusted []netip.Prefix, next http.Handler) http.Handler {
	if len(trusted) == 0 {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, port, err := net.SplitHostPort(r.RemoteAddr)
		if err == nil {
			if peer, err := netip.ParseAddr(host); err == nil && containsAddr(trusted, peer.Unmap()) {
				if client, ok := forwardedFor(r.Header); ok {
					r2 := r.Clone(r.Context())
					r2.RemoteAddr = net.JoinHostPort(client.String(), port)
					r = r2
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

func forwardedFor(h http.Header) (netip.Addr, bool) {
	v := strings.TrimSpace(h.Get("X-Real-IP"))
	if v == "" {
		// The proxy appends the address it saw last, so the last entry is the one to trust.
		parts := strings.Split(h.Get("X-Forwarded-For"), ",")
		v = strings.TrimSpace(parts[len(parts)-1])
	}
	a, err := netip.ParseAddr(v)
	if err != nil {
		return netip.Addr{}, false
	}
	return a.Unmap(), true
}

func containsAddr(prefixes []netip.Prefix, a netip.Addr) bool {
	for _, p := range prefixes {
		if p.Contains(a) {
			return true
		}
	}
	return false
}
