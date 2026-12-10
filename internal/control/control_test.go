package control

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/jonas/go_api/internal/auth"
	"github.com/jonas/go_api/internal/plugs"
	"github.com/jonas/go_api/internal/store"
)

type fakeDev struct {
	mu   sync.Mutex
	on   bool
	fail bool
}

func (f *fakeDev) Status(context.Context) (map[string]any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return nil, errors.New("offline")
	}
	return map[string]any{"1": f.on}, nil
}

func (f *fakeDev) Set(_ context.Context, dps map[string]any) (map[string]any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return nil, errors.New("offline")
	}
	f.on = dps["1"].(bool)
	return map[string]any{"1": f.on}, nil
}

type memEvents struct {
	mu     sync.Mutex
	events []store.Event
}

func (m *memEvents) InsertEvent(_ context.Context, e store.Event) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.events = append(m.events, e)
	return nil
}

func TestRunGroup(t *testing.T) {
	a, b, broken := &fakeDev{on: true}, &fakeDev{}, &fakeDev{fail: true}
	members := []Member{
		{ID: 1, Name: "a", Plug: plugs.New(1, "a", a)},
		{ID: 2, Name: "b", Plug: plugs.New(2, "b", b)},
		{ID: 3, Name: "trasig", Plug: plugs.New(3, "trasig", broken)},
		{ID: 4, Name: "utan ip"}, // not loaded
	}
	ev := &memEvents{}
	c := &Controller{Events: ev}
	gid := 7
	o := Origin{Source: SourceAPI, Client: &auth.Client{ID: "x", Name: "jonas"}, GroupID: &gid}
	ctx := context.Background()

	// One is on → toggle switches everything off.
	res := c.RunGroup(ctx, members, plugs.ActionToggle, o)
	if a.on || b.on {
		t.Fatalf("toggle with one on should switch all off: a=%v b=%v", a.on, b.on)
	}
	if !res[0].OK || res[2].OK || res[2].Error == "" || res[3].OK || res[3].Error == "" {
		t.Fatalf("results = %+v", res)
	}
	// All off → toggle switches everything on.
	c.RunGroup(ctx, members, plugs.ActionToggle, o)
	if !a.on || !b.on {
		t.Fatal("toggle with all off should switch all on")
	}
	c.RunGroup(ctx, members, plugs.ActionOff, o)
	if a.on || b.on {
		t.Fatal("off failed")
	}

	// 3 runs × 3 loaded plugs (the unloaded one is never attempted) = 9 events, all with the group.
	if len(ev.events) != 9 {
		t.Fatalf("events = %d, want 9", len(ev.events))
	}
	for _, e := range ev.events {
		if e.GroupID == nil || *e.GroupID != 7 || e.ClientName == nil || *e.ClientName != "jonas" {
			t.Fatalf("event missing group/client: %+v", e)
		}
	}

	st := c.Statuses(ctx, members)
	if !st[0].OK || *st[0].On || st[2].OK || st[3].OK {
		t.Fatalf("statuses = %+v", st)
	}
}
