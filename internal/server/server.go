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

// Prefix is where all API routes live, e.g. GET /api/v1/plugs.
const Prefix = "/api/v1"

// Options are the parts of the server that aren't routes.
type Options struct {
	CORSOrigins []string     // frontend addresses allowed to call the API from a browser
	Alexa       http.Handler // POST /alexa; nil = not served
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
		Handler:           realIP(trusted, logRequests(logger, cors(o.CORSOrigins, Routes(keys, p, a, o.Alexa)))),
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12},
		ErrorLog:          logger, // same format for net/http errors (e.g. TLS handshake)
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
}

// Routes registers every route. All API routes are under Prefix and require
// "Authorization: Bearer <api key or login token>", except /healthz or Prefix+/healthz (for
// Docker/monitoring), POST /auth/login and POST /alexa or Prefix+/alexa (verified by Amazon's
// request signature instead, since Alexa can't send an API key).
func Routes(keys auth.KeyStore, p handlers.Plugs, a handlers.Auth, alexa http.Handler) http.Handler {
	requireKey := auth.APIKeyAuth(keys)
	mux := http.NewServeMux()
	route := func(pattern string, h http.HandlerFunc) {
		method, path, _ := strings.Cut(pattern, " ")
		mux.Handle(method+" "+Prefix+path, requireKey(h))
	}

	mux.HandleFunc("GET /healthz", handlers.Health)
	mux.HandleFunc("GET "+Prefix+"/healthz", handlers.Health) // reachable through the /api/v1 proxy
	mux.HandleFunc("/", notFound)
	if alexa != nil {
		mux.Handle("POST /alexa", alexa)
		// Same endpoint under the API prefix, so a reverse proxy that forwards /api/v1/ (e.g.
		// aaPanel) covers Alexa too. Still no API key: Amazon's signature is checked instead.
		mux.Handle("POST "+Prefix+"/alexa", alexa)
	}

	// Login for the frontend app. Login itself needs no key; the token it returns is used
	// like an API key for every other route.
	mux.HandleFunc("POST "+Prefix+"/auth/login", a.Login)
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

// notFound answers unknown paths with JSON, and points old paths (before /api/v1) to the
// new ones.
func notFound(w http.ResponseWriter, r *http.Request) {
	msg := "finns inte"
	if !strings.HasPrefix(r.URL.Path, Prefix+"/") {
		msg = "finns inte – alla routes ligger under " + Prefix + ", t.ex. " + Prefix + r.URL.Path
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusNotFound)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
