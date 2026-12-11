package server

import (
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/jonas/go_api/internal/color"
)

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

// logRequests logs one readable, coloured line per request, e.g.
//
//	17:30:26  GET    /api/v1/hello                    200  27µs
func logRequests(logger *log.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		// Pad before colouring so the ANSI codes don't break column alignment.
		logger.Printf(" %s %-32s %s  %s",
			color.Method(r.Method, fmt.Sprintf("%-6s", r.Method)),
			r.URL.Path,
			color.Status(rec.status, fmt.Sprintf("%d", rec.status)),
			color.Dim(time.Since(start).Round(time.Microsecond).String()),
		)
	})
}
