package handlers

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"

	"github.com/jonas/go_api/internal/alexa"
	"github.com/jonas/go_api/internal/control"
	"github.com/jonas/go_api/internal/plugs"
	"github.com/jonas/go_api/internal/store"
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

// AlexaGroups lets the Alexa skill switch groups (alexa.GroupSwitcher), through the same
// group control as POST /groups/{gid}/on|off, recorded with source "alexa".
type AlexaGroups struct {
	Plugs Plugs
}

// SetGroup finds the group by its Alexa name, or else its name, ignoring case, extra spaces
// and a leading "the".
func (a AlexaGroups) SetGroup(ctx context.Context, name string, on bool) (alexa.GroupResult, error) {
	groups, err := a.Plugs.Store.ListGroups(ctx)
	if err != nil {
		return alexa.GroupResult{}, err
	}
	g := findSpokenGroup(groups, name)
	if g == nil {
		return alexa.GroupResult{}, alexa.ErrGroupNotFound
	}
	members, err := a.Plugs.members(ctx, *g)
	if err != nil {
		return alexa.GroupResult{}, err
	}
	act := plugs.ActionOff
	if on {
		act = plugs.ActionOn
	}
	res := alexa.GroupResult{Name: g.Name}
	for _, r := range a.Plugs.Control.RunGroup(ctx, members, act, control.Origin{Source: control.SourceAlexa, GroupID: &g.ID}) {
		if r.OK {
			res.OK++
		} else {
			res.Failed++
		}
	}
	return res, nil
}

// findSpokenGroup returns the group whose Alexa name, or else name, is what Alexa heard.
func findSpokenGroup(groups []store.Group, heard string) *store.Group {
	want := spokenName(heard)
	if want == "" {
		return nil
	}
	for i := range groups {
		if groups[i].AlexaName != nil && spokenName(*groups[i].AlexaName) == want {
			return &groups[i]
		}
	}
	for i := range groups {
		if spokenName(groups[i].Name) == want {
			return &groups[i]
		}
	}
	return nil
}

// spokenName normalises a group name for comparing with what Alexa heard.
func spokenName(s string) string {
	s = strings.ToLower(strings.Join(strings.Fields(s), " "))
	return strings.TrimPrefix(s, "the ")
}
