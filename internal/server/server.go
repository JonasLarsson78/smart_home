package server

import (
	"crypto/tls"
	"log"
	"net/http"
	"time"

	"github.com/jonas/go_api/internal/auth"
	"github.com/jonas/go_api/internal/handlers"
)

// New returns an *http.Server with all routes registered.
func New(addr string, logger *log.Logger, keys auth.KeyStore, p handlers.Plugs) *http.Server {
	requireKey := auth.APIKeyAuth(keys)
	mux := http.NewServeMux()
	// Everything except /healthz requires "Authorization: Bearer <api key>".
	route := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, requireKey(h)) }

	mux.HandleFunc("GET /healthz", handlers.Health)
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

	route("GET /sensors", p.Sensors)
	route("GET /sensors/{sid}", p.GetSensor)
	route("PATCH /sensors/{sid}", p.UpdateSensor)
	route("GET /sensors/{sid}/history", p.SensorHistory)
	route("GET /sensors/{sid}/stats", p.SensorStats)

	route("GET /plugs/{id}/timers", p.Timers)
	route("POST /plugs/{id}/timers", p.CreateTimer)
	route("DELETE /timers/{tid}", p.DeleteTimer)

	return &http.Server{
		Addr:              addr,
		Handler:           logRequests(logger, mux),
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12},
		ErrorLog:          logger, // same format for net/http errors (e.g. TLS handshake)
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
}
