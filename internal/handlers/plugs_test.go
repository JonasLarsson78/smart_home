package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jonas/go_api/internal/control"
	"github.com/jonas/go_api/internal/plugs"
	"github.com/jonas/go_api/internal/store"
)

type memEvents struct{ events []store.Event }

func (m *memEvents) InsertEvent(_ context.Context, e store.Event) error {
	m.events = append(m.events, e)
	return nil
}

type fakeDevice struct {
	dps  map[string]any
	fail bool
}

func (f *fakeDevice) Status(context.Context) (map[string]any, error) {
	if f.fail {
		return nil, errors.New("offline")
	}
	return f.dps, nil
}

func (f *fakeDevice) Set(_ context.Context, dps map[string]any) (map[string]any, error) {
	if f.fail {
		return nil, errors.New("offline")
	}
	for k, v := range dps {
		f.dps[k] = v
	}
	return f.dps, nil
}

func TestPlugs(t *testing.T) {
	dev := &fakeDevice{dps: map[string]any{"1": false, "19": 235.0, "20": 2301.0, "18": 120.0}}
	reg := &plugs.Registry{}
	reg.Add(plugs.New(1, "lampa", dev))
	reg.Add(plugs.New(2, "trasig", &fakeDevice{fail: true}))
	events := &memEvents{}
	h := Plugs{Registry: reg, Control: &control.Controller{Events: events}}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /plugs/{id}", h.Get)
	mux.HandleFunc("POST /plugs/{id}/on", h.On)
	mux.HandleFunc("POST /plugs/{id}/off", h.Off)
	mux.HandleFunc("POST /plugs/{id}/toggle", h.Toggle)

	call := func(method, path string) (int, plugs.Status) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
		var s plugs.Status
		_ = json.NewDecoder(rec.Body).Decode(&s)
		return rec.Code, s
	}

	code, s := call("GET", "/plugs/1")
	if code != 200 || s.On || s.PowerW == nil || *s.PowerW != 23.5 || *s.VoltageV != 230.1 || *s.CurrentMA != 120 {
		t.Fatalf("GET: %d %+v", code, s)
	}
	if _, s = call("POST", "/plugs/lampa/on"); !s.On {
		t.Fatal("on (by name) did not switch on")
	}
	if _, s = call("POST", "/plugs/1/toggle"); s.On {
		t.Fatal("toggle did not switch off")
	}
	if _, s = call("POST", "/plugs/1/toggle"); !s.On {
		t.Fatal("toggle did not switch back on")
	}
	if _, s = call("POST", "/plugs/1/off"); s.On {
		t.Fatal("off did not switch off")
	}
	if code, _ = call("GET", "/plugs/9"); code != 404 {
		t.Fatalf("unknown plug: %d, want 404", code)
	}
	if code, _ = call("GET", "/plugs/2"); code != 502 {
		t.Fatalf("offline plug: %d, want 502", code)
	}
	if code, _ = call("POST", "/plugs/2/on"); code != 502 {
		t.Fatalf("offline plug on: %d, want 502", code)
	}

	// Every action is recorded, including the failed one.
	if len(events.events) != 5 {
		t.Fatalf("recorded %d events, want 5", len(events.events))
	}
	last := events.events[4]
	if last.Success || last.Error == nil || last.PlugID != 2 || last.Source != "api" {
		t.Errorf("failed event = %+v", last)
	}
	if first := events.events[0]; !first.Success || first.IsOn == nil || !*first.IsOn || first.Action != "on" {
		t.Errorf("first event = %+v", first)
	}
}

func TestListShowsOnOff(t *testing.T) {
	reg := &plugs.Registry{}
	reg.Add(plugs.New(1, "lampa", &fakeDevice{dps: map[string]any{"1": true, "19": 235.0}}))
	reg.Add(plugs.New(2, "släckt", &fakeDevice{dps: map[string]any{"1": false}}))
	reg.Add(plugs.New(3, "trasig", &fakeDevice{fail: true}))
	rec := httptest.NewRecorder()
	Plugs{Registry: reg}.List(rec, httptest.NewRequest("GET", "/plugs", nil))

	var got []map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil || rec.Code != 200 || len(got) != 3 {
		t.Fatalf("%d %v %v", rec.Code, err, got)
	}
	if g := got[0]; g["id"] != 1.0 || g["name"] != "lampa" || g["on"] != true || g["power_w"] != 23.5 {
		t.Errorf("plug 1 = %v", g)
	}
	if g := got[1]; g["on"] != false || g["error"] != nil {
		t.Errorf("plug 2 = %v", g)
	}
	if g := got[2]; g["on"] != nil || g["error"] != "svarar inte" {
		t.Errorf("plug 3 = %v", g)
	}
}
