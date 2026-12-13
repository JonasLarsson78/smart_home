// Package alexa implements a self-hosted Alexa Custom Skill endpoint: the request and
// response models (this file), Amazon's request verification (verify.go) and intent
// routing (skill.go).
package alexa

// Request types sent by Alexa.
const (
	LaunchRequest       = "LaunchRequest"
	IntentRequest       = "IntentRequest"
	SessionEndedRequest = "SessionEndedRequest"
)

// RequestEnvelope is the JSON body Alexa POSTs to the endpoint.
type RequestEnvelope struct {
	Version string   `json:"version"`
	Session *Session `json:"session,omitempty"`
	Context *Context `json:"context,omitempty"`
	Request Request  `json:"request"`
}

// Session is present for LaunchRequest, IntentRequest and SessionEndedRequest.
type Session struct {
	New         bool        `json:"new"`
	SessionID   string      `json:"sessionId"`
	Application Application `json:"application"`
}

// Application identifies the skill the request is for.
type Application struct {
	ApplicationID string `json:"applicationId"`
}

// Context carries device and application state.
type Context struct {
	System System `json:"System"`
}

// System is context.System.
type System struct {
	Application Application `json:"application"`
}

// Request is the "request" object.
type Request struct {
	Type      string  `json:"type"`
	RequestID string  `json:"requestId"`
	Timestamp string  `json:"timestamp"` // ISO 8601, e.g. 2026-12-13T10:00:00Z
	Locale    string  `json:"locale,omitempty"`
	Intent    *Intent `json:"intent,omitempty"` // IntentRequest only
	Reason    string  `json:"reason,omitempty"` // SessionEndedRequest only
}

// Intent is the intent the user invoked.
type Intent struct {
	Name  string          `json:"name"`
	Slots map[string]Slot `json:"slots,omitempty"`
}

// Slot is one intent slot value.
type Slot struct {
	Name        string       `json:"name"`
	Value       string       `json:"value,omitempty"`
	Resolutions *Resolutions `json:"resolutions,omitempty"` // custom slot types only
}

// Resolutions is Alexa's entity resolution: what the spoken value matched among the slot
// type's values and synonyms.
type Resolutions struct {
	PerAuthority []Resolution `json:"resolutionsPerAuthority"`
}

// Resolution is the match against one authority (the slot type).
type Resolution struct {
	Status struct {
		Code string `json:"code"` // ER_SUCCESS_MATCH, ER_SUCCESS_NO_MATCH, ...
	} `json:"status"`
	Values []ResolutionValue `json:"values"`
}

// ResolutionValue wraps one matched slot type value.
type ResolutionValue struct {
	Value EntityValue `json:"value"`
}

// EntityValue is a slot type value: its canonical name and optional id.
type EntityValue struct {
	Name string `json:"name"`
	ID   string `json:"id,omitempty"`
}

// Resolved returns the slot type value the spoken words matched (so a synonym gives the
// canonical name), or the spoken value when nothing matched.
func (s Slot) Resolved() string {
	if s.Resolutions != nil {
		for _, r := range s.Resolutions.PerAuthority {
			if r.Status.Code == "ER_SUCCESS_MATCH" && len(r.Values) > 0 {
				return r.Values[0].Value.Name
			}
		}
	}
	return s.Value
}

// ResponseEnvelope is the JSON the endpoint answers with.
type ResponseEnvelope struct {
	Version  string   `json:"version"`
	Response Response `json:"response"`
}

// Response is the "response" object. Both fields are omitted for an empty response.
type Response struct {
	OutputSpeech     *OutputSpeech `json:"outputSpeech,omitempty"`
	ShouldEndSession *bool         `json:"shouldEndSession,omitempty"`
}

// OutputSpeech is what Alexa says.
type OutputSpeech struct {
	Type string `json:"type"` // "PlainText"
	Text string `json:"text"`
}

// Speak returns a PlainText response. end closes the session; otherwise Alexa keeps
// listening for a follow-up.
func Speak(text string, end bool) ResponseEnvelope {
	return ResponseEnvelope{Version: "1.0", Response: Response{
		OutputSpeech:     &OutputSpeech{Type: "PlainText", Text: text},
		ShouldEndSession: &end,
	}}
}

// Empty returns a response with nothing to say (used for SessionEndedRequest).
func Empty() ResponseEnvelope { return ResponseEnvelope{Version: "1.0"} }
