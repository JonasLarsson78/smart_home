package handlers

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"unicode"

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
	Log   *log.Logger // optional; logs which members didn't answer and why
	// Retry, if set, tries plugs and lights that didn't answer again in the background (like
	// schedules do). It must not block, and must not use the request's context.
	Retry func(members []control.Member, a plugs.Action, o control.Origin, what string)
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
		a.logf(" Alexa: hittar ingen grupp som heter %q", name)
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
	o := control.Origin{Source: control.SourceAlexa, GroupID: &g.ID}
	var retry []control.Member
	for i, r := range a.Plugs.Control.RunGroup(ctx, members, act, o) {
		if !r.OK && members[i].Retryable() {
			retry = append(retry, members[i])
		}
		switch {
		case r.OK:
			res.OK++
			if r.Pending {
				a.logf(" Alexa: %s %s – %s: skickat, väntar fortfarande på bekräftelse", g.Name, act, r.Name)
			}
		default:
			res.Failed = append(res.Failed, r.Name)
			a.logf(" Alexa: %s %s – %s (%s) svarade inte: %s", g.Name, act, r.Name, memberKind(r), r.Error)
		}
	}
	if len(retry) > 0 && a.Retry != nil {
		a.Retry(retry, act, o, "Alexa "+g.Name+" "+string(act))
		res.Retrying = true
	}
	return res, nil
}

func (a AlexaGroups) logf(format string, args ...any) {
	if a.Log != nil {
		a.Log.Printf(format, args...)
	}
}

// memberKind names what a group member is, for the log.
func memberKind(r control.Result) string {
	switch {
	case r.IR:
		return "IR-apparat"
	case r.Light:
		return "lampa"
	default:
		return "uttag"
	}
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

// spokenName normalises a group name for comparing with what Alexa heard: lower case,
// without a leading "the", and only letters and digits, so "T.V.", "t. v." and "tv" match,
// as do "living room" and "livingroom".
func spokenName(s string) string {
	s = strings.ToLower(strings.Join(strings.Fields(s), " "))
	s = strings.TrimPrefix(s, "the ")
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return r
		}
		return -1
	}, s)
}
