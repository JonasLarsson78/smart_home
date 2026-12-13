package control

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jonas/go_api/internal/auth"
	"github.com/jonas/go_api/internal/govee"
	"github.com/jonas/go_api/internal/plugs"
	"github.com/jonas/go_api/internal/store"
	"github.com/jonas/go_api/internal/tuyacloud"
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

type fakeIR struct {
	mu   sync.Mutex
	sent []string // "device:code=value"
	fail string   // device id that fails
}

func (f *fakeIR) SendCommands(_ context.Context, deviceID string, cmds []tuyacloud.Command) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if deviceID == f.fail {
		return errors.New("offline")
	}
	for _, c := range cmds {
		f.sent = append(f.sent, fmt.Sprintf("%s:%s=%v", deviceID, c.Code, c.Value))
	}
	return nil
}

func TestRunGroupIR(t *testing.T) {
	ir := &fakeIR{}
	c := &Controller{Events: &memEvents{}, IR: ir}
	members := []Member{
		{ID: 2, Name: "Apple TV", IRDeviceID: "box", IROn: []string{"menu", "ok"}, IROff: []string{}},
		{ID: 1, Name: "LG", IRDeviceID: "tv", IROn: []string{}, IROff: []string{"power"}},
	}
	ctx := context.Background()

	res := c.RunGroup(ctx, members, plugs.ActionOn, Origin{Source: SourceAPI})
	if got := strings.Join(ir.sent, " "); got != "box:option=menu box:option=ok" {
		t.Fatalf("on sent %q", got)
	}
	if !res[0].OK || !res[0].IR || strings.Join(res[0].Keys, ",") != "menu,ok" || !res[1].OK || len(res[1].Keys) != 0 {
		t.Fatalf("on results = %+v", res)
	}

	ir.sent = nil
	c.RunGroup(ctx, members, plugs.ActionOff, Origin{Source: SourceAPI})
	if got := strings.Join(ir.sent, " "); got != "tv:switch=false" {
		t.Fatalf("off sent %q", got)
	}

	// Toggle on a group of only IR devices switches on.
	ir.sent = nil
	c.RunGroup(ctx, members, plugs.ActionToggle, Origin{Source: SourceAPI})
	if got := strings.Join(ir.sent, " "); got != "box:option=menu box:option=ok" {
		t.Fatalf("toggle sent %q", got)
	}

	ir.fail = "tv"
	res = c.RunGroup(ctx, members, plugs.ActionOff, Origin{Source: SourceAPI})
	if res[1].OK || res[1].Error == "" {
		t.Fatalf("failure not reported: %+v", res[1])
	}

	// Without the cloud, IR devices fail with ErrNoIR.
	res = (&Controller{Events: &memEvents{}}).RunGroup(ctx, members[1:], plugs.ActionOff, Origin{Source: SourceAPI})
	if res[0].OK || !strings.Contains(res[0].Error, ErrNoIR.Error()) {
		t.Fatalf("no cloud: %+v", res[0])
	}
}

func TestIRKeyCommand(t *testing.T) {
	if c := IRKeyCommand("power", false); c.Code != "switch" || c.Value != false {
		t.Errorf("power off = %+v", c)
	}
	if c := IRKeyCommand("menu", true); c.Code != "option" || c.Value != "menu" {
		t.Errorf("menu = %+v", c)
	}
}

type fakeLights struct {
	mu   sync.Mutex
	sent []string // "device:instance=value"
	on   map[string]bool
	fail string // device that fails
}

func (f *fakeLights) Control(_ context.Context, _, device string, cap govee.Capability, value any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if device == f.fail {
		return errors.New("offline")
	}
	f.sent = append(f.sent, fmt.Sprintf("%s:%s=%v", device, cap.Instance, value))
	if cap.Instance == govee.InstPower {
		f.on[device] = value == 1
	}
	return nil
}

func (f *fakeLights) State(_ context.Context, _, device string) (govee.State, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	on := f.on[device]
	return govee.State{On: &on}, nil
}

func TestSetLightOrder(t *testing.T) {
	l := &fakeLights{on: map[string]bool{}}
	c := &Controller{Events: &memEvents{}, Lights: l}
	on, off, b, col := true, false, 40, "#ff8800"
	ctx := context.Background()
	if err := c.SetLight(ctx, "H6099", "d", LightSettings{On: &on, Brightness: &b, Color: &col}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(l.sent, " "); got != "d:powerSwitch=1 d:brightness=40 d:colorRgb=16746496" {
		t.Fatalf("on sent %q", got)
	}
	l.sent = nil
	if err := c.SetLight(ctx, "H6099", "d", LightSettings{On: &off, Brightness: &b}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(l.sent, " "); got != "d:brightness=40 d:powerSwitch=0" {
		t.Fatalf("off sent %q", got)
	}
	if err := (&Controller{}).SetLight(ctx, "H6099", "d", LightSettings{On: &on}); !errors.Is(err, ErrNoLights) {
		t.Fatalf("without client: %v", err)
	}
}

func TestRunGroupLights(t *testing.T) {
	l := &fakeLights{on: map[string]bool{}}
	c := &Controller{Events: &memEvents{}, Lights: l}
	k := 2700
	members := []Member{
		{ID: 1, Name: "TV Backlight", LightDevice: "strip", LightSKU: "H6099", LightOn: LightSettings{Kelvin: &k}},
		{ID: 2, Name: "Golvlampa", LightDevice: "floor", LightSKU: "H6008"},
	}
	ctx := context.Background()

	res := c.RunGroup(ctx, members, plugs.ActionOn, Origin{Source: SourceAPI})
	for _, r := range res {
		if !r.OK || !r.Light || r.On == nil || !*r.On {
			t.Fatalf("on results = %+v", res)
		}
	}
	sort.Strings(l.sent)
	if got := strings.Join(l.sent, " "); got != "floor:powerSwitch=1 strip:colorTemperatureK=2700 strip:powerSwitch=1" {
		t.Fatalf("on sent %q", got)
	}

	// Toggle: a light is on, so the group is switched off – without brightness or colour.
	l.sent = nil
	c.RunGroup(ctx, members, plugs.ActionToggle, Origin{Source: SourceAPI})
	sort.Strings(l.sent)
	if got := strings.Join(l.sent, " "); got != "floor:powerSwitch=0 strip:powerSwitch=0" {
		t.Fatalf("toggle sent %q", got)
	}

	l.fail = "floor"
	res = c.RunGroup(ctx, members, plugs.ActionOn, Origin{Source: SourceAPI})
	if !res[0].OK || res[1].OK || res[1].Error == "" {
		t.Fatalf("with a failing light = %+v", res)
	}

	st := c.Statuses(ctx, members)
	if !st[0].OK || st[0].On == nil || !*st[0].On {
		t.Fatalf("statuses = %+v", st)
	}
	if st := (&Controller{}).Statuses(ctx, members); st[0].OK || st[0].Error == "" {
		t.Fatalf("statuses without client = %+v", st)
	}
}

// slowLights takes a while to confirm, like the Govee cloud, and fails if its context ends.
type slowLights struct {
	fakeLights
	delay time.Duration
	err   error // returned after the delay
	done  chan struct{}
}

func (s *slowLights) Control(ctx context.Context, sku, device string, cap govee.Capability, value any) error {
	defer close(s.done)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(s.delay):
	}
	if s.err != nil {
		return s.err
	}
	return s.fakeLights.Control(ctx, sku, device, cap, value)
}

func TestRunGroupSlowLightFinishesInBackground(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{{"confirmed later", nil}, {"fails later", errors.New("Govee: 500")}} {
		t.Run(tc.name, func(t *testing.T) {
			l := &slowLights{fakeLights: fakeLights{on: map[string]bool{}}, delay: 300 * time.Millisecond, err: tc.err, done: make(chan struct{})}
			logs := &syncWriter{}
			c := &Controller{Events: &memEvents{}, Lights: l, Log: log.New(logs, "", 0)}
			members := []Member{{ID: 1, Name: "TV Backlight 3 Lite", LightDevice: "strip", LightSKU: "H6099"}}
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()

			res := c.RunGroup(ctx, members, plugs.ActionOn, Origin{Source: SourceAlexa})
			if !res[0].OK || !res[0].Pending || res[0].Error != "" {
				t.Fatalf("result = %+v", res[0])
			}
			<-l.done // the command wasn't cancelled with the caller's context
			time.Sleep(20 * time.Millisecond)
			l.mu.Lock()
			on := l.on["strip"]
			l.mu.Unlock()
			if tc.err == nil && (!on || logs.String() != "") {
				t.Errorf("on = %v, log = %q", on, logs.String())
			}
			if tc.err != nil && !strings.Contains(logs.String(), "TV Backlight 3 Lite") {
				t.Errorf("late failure not logged: %q", logs.String())
			}
		})
	}
}

type syncWriter struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncWriter) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestRunGroupAlexaWaitsLessForLights(t *testing.T) {
	old := alexaLightWait
	alexaLightWait = 50 * time.Millisecond
	defer func() { alexaLightWait = old }()
	members := []Member{{ID: 1, Name: "TV Backlight 3 Lite", LightDevice: "strip", LightSKU: "H6099"}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second) // plenty of time left
	defer cancel()

	l := &slowLights{fakeLights: fakeLights{on: map[string]bool{}}, delay: 300 * time.Millisecond, done: make(chan struct{})}
	c := &Controller{Events: &memEvents{}, Lights: l}
	start := time.Now()
	res := c.RunGroup(ctx, members, plugs.ActionOn, Origin{Source: SourceAlexa})
	if took := time.Since(start); !res[0].OK || !res[0].Pending || took > 250*time.Millisecond {
		t.Fatalf("alexa: result %+v after %v", res[0], took)
	}
	<-l.done

	// Others wait for the answer.
	l = &slowLights{fakeLights: fakeLights{on: map[string]bool{}}, delay: 300 * time.Millisecond, done: make(chan struct{})}
	c.Lights = l
	res = c.RunGroup(ctx, members, plugs.ActionOn, Origin{Source: SourceAPI})
	if !res[0].OK || res[0].Pending {
		t.Fatalf("api: result %+v", res[0])
	}
}
