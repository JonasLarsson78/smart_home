package alexa

import (
	"context"
	"errors"
	"testing"
)

func TestSkillRouting(t *testing.T) {
	online := StatusFunc(func(context.Context) error { return nil })
	offline := StatusFunc(func(context.Context) error { return errors.New("db down") })

	intent := func(name string) *RequestEnvelope {
		return &RequestEnvelope{Request: Request{Type: IntentRequest, Intent: &Intent{Name: name}}}
	}
	tests := []struct {
		name   string
		status StatusChecker
		req    *RequestEnvelope
		text   string // "" = empty response
		end    bool
	}{
		{"launch", online, &RequestEnvelope{Request: Request{Type: LaunchRequest}}, TextWelcome, false},
		{"status online", online, intent(IntentServerStatus), TextOnline, true},
		{"status offline", offline, intent(IntentServerStatus), TextOffline, true},
		{"status without checker", nil, intent(IntentServerStatus), TextOffline, true},
		{"help", online, intent(IntentHelp), TextHelp, false},
		{"stop", online, intent(IntentStop), TextGoodbye, true},
		{"cancel", online, intent(IntentCancel), TextGoodbye, true},
		{"unknown intent", online, intent("TurnOnTheMoonIntent"), TextUnknown, false},
		{"intent missing", online, &RequestEnvelope{Request: Request{Type: IntentRequest}}, TextUnknown, false},
		{"session ended", online, &RequestEnvelope{Request: Request{Type: SessionEndedRequest}}, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := Skill{Status: tt.status}.Handle(context.Background(), tt.req)
			if resp.Version != "1.0" {
				t.Errorf("version = %q", resp.Version)
			}
			if tt.text == "" {
				if resp.Response.OutputSpeech != nil || resp.Response.ShouldEndSession != nil {
					t.Errorf("want empty response, got %+v", resp.Response)
				}
				return
			}
			s := resp.Response.OutputSpeech
			if s == nil || s.Type != "PlainText" || s.Text != tt.text {
				t.Fatalf("speech = %+v, want %q", s, tt.text)
			}
			if resp.Response.ShouldEndSession == nil || *resp.Response.ShouldEndSession != tt.end {
				t.Errorf("shouldEndSession = %v, want %v", resp.Response.ShouldEndSession, tt.end)
			}
		})
	}
}
