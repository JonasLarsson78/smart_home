package alexa

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Intent names handled by the skill.
const (
	IntentServerStatus = "GetServerStatusIntent"
	IntentGroupOn      = "TurnOnGroupIntent"
	IntentGroupOff     = "TurnOffGroupIntent"
	SlotGroup          = "group" // the group's name, in both group intents
	IntentHelp         = "AMAZON.HelpIntent"
	IntentStop         = "AMAZON.StopIntent"
	IntentCancel       = "AMAZON.CancelIntent"
)

// Texts the skill speaks.
const (
	TextWelcome    = "House panel is ready. Ask me if your server is online, or to turn a group on or off."
	TextHelp       = "You can ask: is my server online? Or say: turn on the office. What would you like to do?"
	TextWhichGroup = "Which group?"
	TextGoodbye    = "Goodbye"
	TextOnline     = "Your server is online"
	TextOffline    = "Your server is not responding"
	TextUnknown    = "Sorry, I can't do that yet"
	statusTimeout  = 3 * time.Second
	groupTimeout   = 6 * time.Second // Alexa waits about 8 s for the answer
)

// ErrGroupNotFound is returned by a GroupSwitcher when no group has the name.
var ErrGroupNotFound = errors.New("group not found")

// GroupResult is the outcome of switching a group.
type GroupResult struct {
	Name   string   // the group's name as stored
	OK     int      // plugs, IR devices and lights that switched
	Failed []string // names of those that didn't answer or can't be used yet
	// Retrying is set when some of them are tried again in the background.
	Retrying bool
}

// GroupSwitcher turns everything in a group, found by name, on or off.
type GroupSwitcher interface {
	SetGroup(ctx context.Context, name string, on bool) (GroupResult, error)
}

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
	Groups GroupSwitcher // nil: the group intents answer that they can't be used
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
		return s.handleIntent(ctx, req.Request.Intent)
	case SessionEndedRequest:
		return Empty()
	default:
		return Empty()
	}
}

func (s Skill) handleIntent(ctx context.Context, intent *Intent) ResponseEnvelope {
	switch intent.Name {
	case IntentServerStatus:
		return Speak(s.serverStatus(ctx), true)
	case IntentGroupOn, IntentGroupOff:
		name := intent.Slots[SlotGroup].Resolved()
		if name == "" {
			return Speak(TextWhichGroup, false) // keep listening for e.g. "turn on the office"
		}
		return Speak(s.switchGroup(ctx, name, intent.Name == IntentGroupOn), true)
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

func (s Skill) switchGroup(ctx context.Context, name string, on bool) string {
	if s.Groups == nil {
		return TextUnknown
	}
	state := "off"
	if on {
		state = "on"
	}
	ctx, cancel := context.WithTimeout(ctx, groupTimeout)
	defer cancel()
	res, err := s.Groups.SetGroup(ctx, name, on)
	switch {
	case errors.Is(err, ErrGroupNotFound):
		return fmt.Sprintf("I couldn't find a group called %s", name)
	case err != nil:
		return fmt.Sprintf("Sorry, I couldn't turn %s %s", name, state)
	case res.OK == 0 && len(res.Failed) == 0:
		return fmt.Sprintf("%s has nothing to switch", res.Name)
	case res.OK == 0:
		return fmt.Sprintf("Sorry, nothing in %s answered", res.Name) + retrying(res)
	case len(res.Failed) > 0:
		return fmt.Sprintf("Turned %s %s, but %s didn't answer", res.Name, state, spokenList(res.Failed)) + retrying(res)
	default:
		return fmt.Sprintf("Turned %s %s", res.Name, state)
	}
}

// retrying is added to the answer when failed members are tried again.
func retrying(res GroupResult) string {
	if res.Retrying {
		return ". I'll keep trying for a few minutes"
	}
	return ""
}

// spokenList names a few devices ("A", "A and B", "A, B and C"), or counts them when there
// are more than three.
func spokenList(names []string) string {
	switch n := len(names); {
	case n == 1:
		return names[0]
	case n <= 3:
		return strings.Join(names[:n-1], ", ") + " and " + names[n-1]
	default:
		return fmt.Sprintf("%d devices", n)
	}
}
