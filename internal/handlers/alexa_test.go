package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jonas/go_api/internal/alexa"
	"github.com/jonas/go_api/internal/store"
)

const testSkillID = "amzn1.ask.skill.00000000-0000-0000-0000-000000000000"

func TestAlexaHandler(t *testing.T) {
	h := Alexa{
		Verifier: &alexa.Verifier{SkillID: testSkillID, SkipSignature: true},
		Skill:    alexa.Skill{Status: alexa.StatusFunc(func(context.Context) error { return nil })},
	}
	call := func(body string) (int, map[string]any) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("POST", "/alexa", strings.NewReader(body)))
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	req := func(skill string) string {
		return `{"version":"1.0","session":{"application":{"applicationId":"` + skill + `"}},
		  "context":{"System":{"application":{"applicationId":"` + skill + `"}}},
		  "request":{"type":"IntentRequest","requestId":"r","timestamp":"2026-12-13T10:00:00Z",
		             "intent":{"name":"GetServerStatusIntent"}}}`
	}

	code, out := call(req(testSkillID))
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	resp := out["response"].(map[string]any)
	if out["version"] != "1.0" || resp["outputSpeech"].(map[string]any)["text"] != alexa.TextOnline || resp["shouldEndSession"] != true {
		t.Fatalf("response = %v", out)
	}

	if code, _ := call(req("amzn1.ask.skill.other")); code != http.StatusBadRequest {
		t.Fatalf("wrong skill: %d, want 400", code)
	}
	if code, _ := call("not json"); code != http.StatusBadRequest {
		t.Fatalf("bad JSON: %d, want 400", code)
	}
}

func TestSpokenName(t *testing.T) {
	for in, want := range map[string]string{
		"Kontor":            "kontor",
		"the  Living Room ": "livingroom",
		"The kitchen":       "kitchen",
		"theater":           "theater",
		"T.V.":              "tv",
		"t. v.":             "tv",
		"the TV":            "tv",
		"Kök":               "kök",
	} {
		if got := spokenName(in); got != want {
			t.Errorf("spokenName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFindSpokenGroup(t *testing.T) {
	office, tv := "Office", "tv"
	groups := []store.Group{
		{ID: 1, Name: "Kontor", AlexaName: &office},
		{ID: 2, Name: "Kök"},
		{ID: 3, Name: "office"}, // the Alexa name wins over another group's name
		{ID: 6, Name: "TV", AlexaName: &tv},
	}
	for heard, want := range map[string]int{
		"office":     1,
		"the office": 1,
		"kontor":     1,
		"Kök":        2,
		"garage":     0,
		"tv":         6,
		"t.v.":       6,
		"the T. V.":  6,
		"":           0,
	} {
		got := 0
		if g := findSpokenGroup(groups, heard); g != nil {
			got = g.ID
		}
		if got != want {
			t.Errorf("findSpokenGroup(%q) = %d, want %d", heard, got, want)
		}
	}
}

func TestIRKeys(t *testing.T) {
	for _, tt := range []struct {
		in   any
		want string // "" = error
	}{
		{"menu", "menu"},
		{" Menu ", "menu"},
		{"none", "-"},
		{[]any{}, "-"},
		{[]any{"menu", "OK"}, "menu,ok"},
		{[]any{"menu", 1}, ""},
		{"a,b", ""},
		{"", ""},
		{3.0, ""},
	} {
		keys, err := irKeys(tt.in)
		got := strings.Join(keys, ",")
		if err == nil && got == "" {
			got = "-"
		}
		if err != nil {
			got = ""
		}
		if got != tt.want {
			t.Errorf("irKeys(%v) = %q, %v; want %q", tt.in, got, err, tt.want)
		}
	}
}
