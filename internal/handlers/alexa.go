package handlers

import (
	"errors"
	"io"
	"log"
	"net/http"

	"github.com/jonas/go_api/internal/alexa"
)

// maxAlexaBody caps the request body; Alexa requests are a few KB.
const maxAlexaBody = 128 << 10

// Alexa handles POST /alexa for the Alexa Custom Skill. It is not behind the API key
// middleware: Amazon's request signature is checked instead.
type Alexa struct {
	Verifier *alexa.Verifier
	Skill    alexa.Skill
	Log      *log.Logger // optional; logs why a request was rejected
}

func (h Alexa) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxAlexaBody))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "kunde inte läsa anropet"})
		return
	}
	req, err := h.Verifier.Verify(r.Context(), r.Header, body)
	if err != nil {
		if h.Log != nil {
			h.Log.Printf(" Alexa: nekade anrop: %v", err)
		}
		status := http.StatusBadRequest
		if !errors.Is(err, alexa.ErrVerify) {
			status = http.StatusInternalServerError
		}
		writeJSON(w, status, map[string]string{"error": "verification failed"})
		return
	}
	writeJSON(w, http.StatusOK, h.Skill.Handle(r.Context(), req))
}
