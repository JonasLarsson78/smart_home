package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jonas/go_api/internal/alexa"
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
