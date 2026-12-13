// Package control runs actions on plugs and records them in the event log. It is shared by
// the HTTP handlers, schedules and timers so every switch ends up in the history.
package control

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/jonas/go_api/internal/auth"
	"github.com/jonas/go_api/internal/plugs"
	"github.com/jonas/go_api/internal/store"
)

type Source string

const (
	SourceAPI      Source = "api"
	SourceSchedule Source = "schedule"
	SourceTimer    Source = "timer"
	SourceAlexa    Source = "alexa"
)

// Origin describes who/what triggered an action.
type Origin struct {
	Source  Source
	Client  *auth.Client // nil for schedules, timers and Alexa
	GroupID *int         // set when the action was done through a group
}

// EventStore is the part of the store control needs.
type EventStore interface {
	InsertEvent(ctx context.Context, e store.Event) error
}

type Controller struct {
	Events EventStore
	Log    *log.Logger
}

// Run performs the action on one plug and records it.
func (c *Controller) Run(ctx context.Context, p *plugs.Plug, a plugs.Action, o Origin) (plugs.Status, error) {
	status, err := p.Do(ctx, a)
	c.record(ctx, p.Num, a, o, &status, err)
	return status, err
}

func (c *Controller) record(ctx context.Context, plugID int, a plugs.Action, o Origin, status *plugs.Status, err error) {
	e := store.Event{PlugID: plugID, Action: string(a), Source: string(o.Source), Success: err == nil, GroupID: o.GroupID}
	if o.Client != nil {
		e.ClientID, e.ClientName = &o.Client.ID, &o.Client.Name
	}
	if err == nil {
		e.IsOn = &status.On
	} else {
		msg := err.Error()
		e.Error = &msg
	}
	// Record even if the request was cancelled.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if rerr := c.Events.InsertEvent(ctx, e); rerr != nil && c.Log != nil {
		c.Log.Printf(" kunde inte spara händelse: %v", rerr)
	}
}

// Result is the outcome for one plug in a group action.
type Result struct {
	ID    int    `json:"id"`
	Name  string `json:"name"`
	OK    bool   `json:"ok"`
	On    *bool  `json:"on,omitempty"`
	Error string `json:"error,omitempty"`
}

// Member is a plug in a group; Plug is nil if it couldn't be loaded (e.g. no IP yet).
type Member struct {
	ID   int
	Name string
	Plug *plugs.Plug
}

// RunGroup performs the action on all members in parallel. Toggle is decided for the group as
// a whole: if any plug is on, all are switched off; otherwise all are switched on. Without
// that, a room with one lamp on and one off would just swap them.
func (c *Controller) RunGroup(ctx context.Context, members []Member, a plugs.Action, o Origin) []Result {
	if a == plugs.ActionToggle {
		a = plugs.ActionOn
		for _, s := range c.statuses(ctx, members) {
			if s != nil && s.On {
				a = plugs.ActionOff
				break
			}
		}
	}

	results := make([]Result, len(members))
	var wg sync.WaitGroup
	for i, m := range members {
		results[i] = Result{ID: m.ID, Name: m.Name}
		if m.Plug == nil {
			results[i].Error = "uttaget kan inte användas än – kontrollera ip och version"
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			s, err := c.Run(ctx, m.Plug, a, o)
			if err != nil {
				results[i].Error = err.Error()
				return
			}
			results[i].OK, results[i].On = true, &s.On
		}()
	}
	wg.Wait()
	return results
}

// statuses reads all members in parallel; nil for plugs that couldn't be read.
func (c *Controller) statuses(ctx context.Context, members []Member) []*plugs.Status {
	out := make([]*plugs.Status, len(members))
	var wg sync.WaitGroup
	for i, m := range members {
		if m.Plug == nil {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if s, err := m.Plug.Status(ctx); err == nil {
				out[i] = &s
			}
		}()
	}
	wg.Wait()
	return out
}

// Statuses is the exported form, used by GET /groups/{gid}.
func (c *Controller) Statuses(ctx context.Context, members []Member) []Result {
	st := c.statuses(ctx, members)
	out := make([]Result, len(members))
	for i, m := range members {
		out[i] = Result{ID: m.ID, Name: m.Name}
		switch {
		case m.Plug == nil:
			out[i].Error = "uttaget kan inte användas än – kontrollera ip och version"
		case st[i] == nil:
			out[i].Error = "svarar inte"
		default:
			out[i].OK, out[i].On = true, &st[i].On
		}
	}
	return out
}

// GroupStore is what GroupMembers needs from the store.
type GroupStore interface {
	ListPlugs(ctx context.Context) ([]store.Plug, error)
}

// GroupMembers returns the group's plugs in order. Plug is nil for plugs that couldn't be
// loaded into the registry (e.g. no IP yet).
func GroupMembers(ctx context.Context, st GroupStore, reg *plugs.Registry, g store.Group) ([]Member, error) {
	all, err := st.ListPlugs(ctx)
	if err != nil {
		return nil, err
	}
	names := make(map[int]string, len(all))
	for _, p := range all {
		names[p.ID] = p.Name
	}
	out := make([]Member, 0, len(g.PlugIDs))
	for _, id := range g.PlugIDs {
		m := Member{ID: id, Name: names[id]}
		if p, err := reg.ByID(id); err == nil {
			m.Plug = p
		}
		out = append(out, m)
	}
	return out, nil
}
