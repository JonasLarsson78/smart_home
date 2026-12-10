package handlers

import "net/http"

// Health handles GET /healthz and is used by Docker's healthcheck.
func Health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}
