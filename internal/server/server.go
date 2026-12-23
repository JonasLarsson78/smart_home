package server

import (
	"crypto/tls"
	"encoding/json"
	"log"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/jonas/go_api/internal/auth"
	"github.com/jonas/go_api/internal/handlers"
)

// Prefix is where the API routes live by default, e.g. GET /api/home/v1/plugs. "home" names
// this API, so other APIs on the same host get their own prefix (/api/<name>/v1) and nginx
// can send each one to its own program.
const Prefix = "/api/home/v1"

// LegacyPrefix is the old prefix. It is no longer served by default; API_OLD_PREFIXES=/api/v1
// turns it back on (answers then carry "Deprecation: true").
const LegacyPrefix = "/api/v1"

// Options are the parts of the server that aren't routes.
type Options struct {
	CORSOrigins []string     // frontend addresses allowed to call the API from a browser
	Alexa       http.Handler // POST /alexa; nil = not served
	// Prefixes the API is served under: the first is the main one, the rest are old ones
	// that still work. nil = only Prefix.
	Prefixes []string
	// Reverse proxies whose X-Real-IP / X-Forwarded-For is trusted; nil = DefaultTrustedProxies.
	TrustedProxies []netip.Prefix
}

// New returns an *http.Server with all routes registered.
func New(addr string, logger *log.Logger, keys auth.KeyStore, p handlers.Plugs, a handlers.Auth, o Options) *http.Server {
	trusted := o.TrustedProxies
	if trusted == nil {
		trusted = DefaultTrustedProxies
	}
	return &http.Server{
		Addr:              addr,
		Handler:           realIP(trusted, logRequests(logger, cors(o.CORSOrigins, Routes(keys, p, a, o.Alexa, o.Prefixes...)))),
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12},
		ErrorLog:          logger, // same format for net/http errors (e.g. TLS handshake)
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
}

// Routes registers every route under each prefix (the first is the main one; none given =
// Prefix). All API routes require "Authorization: Bearer <api key or login
// token>", except /healthz and <prefix>/healthz (for Docker/monitoring), POST
// <prefix>/auth/login and POST /alexa or <prefix>/alexa (verified by Amazon's request
// signature instead, since Alexa can't send an API key).
func Routes(keys auth.KeyStore, p handlers.Plugs, a handlers.Auth, alexa http.Handler, prefixes ...string) http.Handler {
	if len(prefixes) == 0 {
		prefixes = []string{Prefix}
	}
	api := apiRoutes(keys, p, a, alexa)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", handlers.Health)
	if alexa != nil {
		mux.Handle("POST /alexa", alexa)
	}
	for i, prefix := range prefixes {
		var h http.Handler = http.StripPrefix(prefix, api)
		if i > 0 {
			h = deprecated(h)
		}
		mux.Handle(prefix+"/", h)
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		// Outside every prefix: point to the main one (e.g. an old path from before /api).
		path := r.URL.Path
		if rest, ok := strings.CutPrefix(path, LegacyPrefix); ok && (rest == "" || rest[0] == '/') {
			path = rest // /api/v1/plugs → /api/home/v1/plugs
		}
		writeNotFound(w, "finns inte – alla routes ligger under "+prefixes[0]+", t.ex. "+prefixes[0]+path)
	})
	return mux
}

// deprecated marks answers under an old prefix, so a client can see it should move.
func deprecated(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Deprecation", "true")
		h.ServeHTTP(w, r)
	})
}

// apiRoutes registers the routes without a prefix (e.g. "GET /plugs"); Routes mounts them.
func apiRoutes(keys auth.KeyStore, p handlers.Plugs, a handlers.Auth, alexa http.Handler) http.Handler {
	requireKey := auth.APIKeyAuth(keys)
	mux := http.NewServeMux()
	route := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, requireKey(h)) }

	mux.HandleFunc("GET /healthz", handlers.Health) // reachable through the nginx proxy
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { writeNotFound(w, "finns inte") })
	if alexa != nil {
		// Under the prefix too, so the proxy that forwards the API covers Alexa. Still no API
		// key: Amazon's signature is checked instead.
		mux.Handle("POST /alexa", alexa)
	}

	// Login for the frontend app. Login itself needs no key; the token it returns is used
	// like an API key for every other route.
	mux.HandleFunc("POST /auth/login", a.Login)
	route("POST /auth/logout", a.Logout)
	route("GET /auth/me", a.Me)
	route("GET /hello", handlers.Hello)

	route("GET /plugs", p.List)
	route("POST /plugs/sync", p.SyncNow)
	route("GET /plugs/{id}", p.Get)
	route("PATCH /plugs/{id}", p.Update)
	route("POST /plugs/{id}/on", p.On)
	route("POST /plugs/{id}/off", p.Off)
	route("POST /plugs/{id}/toggle", p.Toggle)

	route("GET /plugs/{id}/history", p.History)
	route("GET /plugs/{id}/status-history", p.StatusHistory)
	route("GET /plugs/{id}/stats", p.Stats)

	route("GET /plugs/{id}/schedules", p.Schedules)
	route("POST /plugs/{id}/schedules", p.CreateSchedule)
	route("PATCH /schedules/{sid}", p.UpdateSchedule)
	route("DELETE /schedules/{sid}", p.DeleteSchedule)

	route("GET /groups", p.Groups)
	route("POST /groups", p.CreateGroup)
	route("GET /groups/{gid}", p.GetGroup)
	route("PATCH /groups/{gid}", p.UpdateGroup)
	route("DELETE /groups/{gid}", p.DeleteGroup)
	route("POST /groups/{gid}/on", p.GroupOn)
	route("POST /groups/{gid}/off", p.GroupOff)
	route("POST /groups/{gid}/toggle", p.GroupToggle)
	route("GET /groups/{gid}/history", p.GroupHistory)
	route("GET /groups/{gid}/schedules", p.GroupSchedules)
	route("POST /groups/{gid}/schedules", p.CreateGroupSchedule)
	route("GET /groups/{gid}/timers", p.GroupTimers)
	route("POST /groups/{gid}/timers", p.CreateGroupTimer)

	route("GET /ir", p.IRDevices)
	route("GET /ir/{iid}", p.GetIRDevice)
	route("PATCH /ir/{iid}", p.UpdateIRDevice)
	route("POST /ir/{iid}/on", p.IROn)
	route("POST /ir/{iid}/off", p.IROff)
	route("POST /ir/{iid}/keys/{key}", p.IRKey)
	route("POST /ir/{iid}/command", p.IRCommand)
	route("GET /lights", p.Lights)
	route("POST /lights/sync", p.SyncLightsNow)
	route("GET /lights/{lid}", p.GetLight)
	route("PATCH /lights/{lid}", p.UpdateLight)
	route("POST /lights/{lid}/on", p.LightOn)
	route("POST /lights/{lid}/off", p.LightOff)
	route("POST /lights/{lid}/toggle", p.LightToggle)
	route("POST /lights/{lid}/set", p.SetLight)
	route("GET /sensors", p.Sensors)
	route("GET /sensors/{sid}", p.GetSensor)
	route("PATCH /sensors/{sid}", p.UpdateSensor)
	route("GET /sensors/{sid}/history", p.SensorHistory)
	route("GET /sensors/{sid}/stats", p.SensorStats)

	route("GET /plugs/{id}/timers", p.Timers)
	route("POST /plugs/{id}/timers", p.CreateTimer)
	route("DELETE /timers/{tid}", p.DeleteTimer)

	return mux
}

// writeNotFound answers an unknown path with JSON.
func writeNotFound(w http.ResponseWriter, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusNotFound)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
