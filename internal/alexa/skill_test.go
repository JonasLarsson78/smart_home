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

type fakeGroups struct {
	res     GroupResult
	err     error
	gotName string
	gotOn   bool
}

func (f *fakeGroups) SetGroup(_ context.Context, name string, on bool) (GroupResult, error) {
	f.gotName, f.gotOn = name, on
	return f.res, f.err
}

func TestSkillGroups(t *testing.T) {
	groupIntent := func(name string, slot Slot) *RequestEnvelope {
		return &RequestEnvelope{Request: Request{Type: IntentRequest,
			Intent: &Intent{Name: name, Slots: map[string]Slot{SlotGroup: slot}}}}
	}
	matched := Slot{Name: SlotGroup, Value: "office", Resolutions: &Resolutions{PerAuthority: []Resolution{{
		Values: []ResolutionValue{{Value: EntityValue{Name: "Kontor"}}},
	}}}}
	matched.Resolutions.PerAuthority[0].Status.Code = "ER_SUCCESS_MATCH"

	tests := []struct {
		name     string
		groups   *fakeGroups // nil = no GroupSwitcher
		req      *RequestEnvelope
		text     string
		end      bool
		wantName string
		wantOn   bool
	}{
		{"on", &fakeGroups{res: GroupResult{Name: "Kontor", OK: 2}}, groupIntent(IntentGroupOn, Slot{Value: "kontor"}),
			"Turned Kontor on", true, "kontor", true},
		{"off", &fakeGroups{res: GroupResult{Name: "Kontor", OK: 2}}, groupIntent(IntentGroupOff, Slot{Value: "kontor"}),
			"Turned Kontor off", true, "kontor", false},
		{"synonym resolved", &fakeGroups{res: GroupResult{Name: "Kontor", OK: 1}}, groupIntent(IntentGroupOn, matched),
			"Turned Kontor on", true, "Kontor", true},
		{"partly failed", &fakeGroups{res: GroupResult{Name: "TV", OK: 2, Failed: []string{"TV Backlight 3 Lite"}}}, groupIntent(IntentGroupOn, Slot{Value: "tv"}),
			"Turned TV on, but TV Backlight 3 Lite didn't answer", true, "tv", true},
		{"retrying", &fakeGroups{res: GroupResult{Name: "Vardagsrum", OK: 5, Failed: []string{"Vardagsrum - Vitrinskåp"}, Retrying: true}}, groupIntent(IntentGroupOff, Slot{Value: "living room"}),
			"Turned Vardagsrum off, but Vardagsrum - Vitrinskåp didn't answer. I'll keep trying for a few minutes", true, "living room", false},
		{"two failed", &fakeGroups{res: GroupResult{Name: "TV", OK: 1, Failed: []string{"Apple TV", "LG"}}}, groupIntent(IntentGroupOn, Slot{Value: "tv"}),
			"Turned TV on, but Apple TV and LG didn't answer", true, "tv", true},
		{"many failed", &fakeGroups{res: GroupResult{Name: "Vardagsrum", OK: 1, Failed: []string{"a", "b", "c", "d"}}}, groupIntent(IntentGroupOff, Slot{Value: "living room"}),
			"Turned Vardagsrum off, but 4 devices didn't answer", true, "living room", false},
		{"all failed", &fakeGroups{res: GroupResult{Name: "Kontor", Failed: []string{"a", "b"}}}, groupIntent(IntentGroupOff, Slot{Value: "kontor"}),
			"Sorry, nothing in Kontor answered", true, "kontor", false},
		{"empty group", &fakeGroups{res: GroupResult{Name: "Kontor"}}, groupIntent(IntentGroupOn, Slot{Value: "kontor"}),
			"Kontor has nothing to switch", true, "kontor", true},
		{"not found", &fakeGroups{err: ErrGroupNotFound}, groupIntent(IntentGroupOn, Slot{Value: "garage"}),
			"I couldn't find a group called garage", true, "garage", true},
		{"error", &fakeGroups{err: errors.New("db down")}, groupIntent(IntentGroupOff, Slot{Value: "garage"}),
			"Sorry, I couldn't turn garage off", true, "garage", false},
		{"no slot", &fakeGroups{}, groupIntent(IntentGroupOn, Slot{}), TextWhichGroup, false, "", false},
		{"no switcher", nil, groupIntent(IntentGroupOn, Slot{Value: "kontor"}), TextUnknown, true, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			skill := Skill{}
			if tt.groups != nil {
				skill.Groups = tt.groups
			}
			resp := skill.Handle(context.Background(), tt.req)
			s := resp.Response.OutputSpeech
			if s == nil || s.Text != tt.text {
				t.Fatalf("speech = %+v, want %q", s, tt.text)
			}
			if *resp.Response.ShouldEndSession != tt.end {
				t.Errorf("shouldEndSession = %v, want %v", *resp.Response.ShouldEndSession, tt.end)
			}
			if tt.groups != nil && (tt.groups.gotName != tt.wantName || tt.groups.gotOn != tt.wantOn) {
				t.Errorf("SetGroup(%q, %v), want (%q, %v)", tt.groups.gotName, tt.groups.gotOn, tt.wantName, tt.wantOn)
			}
		})
	}
}
