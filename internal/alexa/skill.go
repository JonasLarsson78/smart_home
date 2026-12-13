package alexa

import (
	"context"
	"time"
)

// Intent names handled by the skill.
const (
	IntentServerStatus = "GetServerStatusIntent"
	IntentHelp         = "AMAZON.HelpIntent"
	IntentStop         = "AMAZON.StopIntent"
	IntentCancel       = "AMAZON.CancelIntent"
)

// Texts the skill speaks.
const (
	TextWelcome   = "Jonas home is ready. Ask me if your server is online."
	TextHelp      = "You can ask: is my server online? What would you like to do?"
	TextGoodbye   = "Goodbye"
	TextOnline    = "Your server is online"
	TextOffline   = "Your server is not responding"
	TextUnknown   = "Sorry, I can't do that yet"
	statusTimeout = 3 * time.Second
)

// StatusChecker reports whether the server's dependencies (e.g. the database) answer.
type StatusChecker interface {
	Check(ctx context.Context) error
}

// StatusFunc adapts a function to StatusChecker.
type StatusFunc func(ctx context.Context) error

// Check calls f.
func (f StatusFunc) Check(ctx context.Context) error { return f(ctx) }

// Skill routes verified Alexa requests to answers. To add an intent: add a case in
// handleIntent and a service field here.
type Skill struct {
	Status StatusChecker
}

// Handle returns the response for a verified request.
func (s Skill) Handle(ctx context.Context, req *RequestEnvelope) ResponseEnvelope {
	switch req.Request.Type {
	case LaunchRequest:
		return Speak(TextWelcome, false)
	case IntentRequest:
		if req.Request.Intent == nil {
			return Speak(TextUnknown, false)
		}
		return s.handleIntent(ctx, req.Request.Intent.Name)
	case SessionEndedRequest:
		return Empty()
	default:
		return Empty()
	}
}

func (s Skill) handleIntent(ctx context.Context, name string) ResponseEnvelope {
	switch name {
	case IntentServerStatus:
		return Speak(s.serverStatus(ctx), true)
	case IntentHelp:
		return Speak(TextHelp, false)
	case IntentStop, IntentCancel:
		return Speak(TextGoodbye, true)
	default:
		return Speak(TextUnknown, false)
	}
}

func (s Skill) serverStatus(ctx context.Context) string {
	if s.Status == nil {
		return TextOffline
	}
	ctx, cancel := context.WithTimeout(ctx, statusTimeout)
	defer cancel()
	if err := s.Status.Check(ctx); err != nil {
		return TextOffline
	}
	return TextOnline
}
