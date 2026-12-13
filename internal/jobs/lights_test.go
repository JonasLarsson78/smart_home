package jobs

import (
	"context"
	"testing"

	"github.com/jonas/go_api/internal/govee"
	"github.com/jonas/go_api/internal/store"
)

type fakeGovee struct{ devs []govee.Device }

func (f *fakeGovee) Devices(context.Context) ([]govee.Device, error) { return f.devs, nil }

// lightStore mimics UpsertLight: the name follows the app unless renamed via the API.
type lightStore struct{ lights []store.Light }

func (s *lightStore) ListLights(context.Context) ([]store.Light, error) {
	return append([]store.Light(nil), s.lights...), nil
}

func (s *lightStore) UpsertLight(_ context.Context, x store.Light) error {
	app := x.AppName
	if app == "" {
		app = x.Name
	}
	for i := range s.lights {
		l := &s.lights[i]
		if l.Device == x.Device {
			if l.AppName == "" || l.Name == l.AppName {
				l.Name = x.Name
			}
			l.AppName, l.SKU = app, x.SKU
			return nil
		}
	}
	s.lights = append(s.lights, store.Light{ID: len(s.lights) + 1, Name: x.Name, AppName: app, Device: x.Device, SKU: x.SKU})
	return nil
}

func TestLightSync(t *testing.T) {
	power := []govee.Capability{{Type: govee.TypeOnOff, Instance: govee.InstPower}}
	g := &fakeGovee{devs: []govee.Device{
		{SKU: "H6099", Device: "AA", Name: "TV Backlight", Capabilities: power},
		{SKU: "H5179", Device: "BB", Name: "Termometer"}, // no on/off
	}}
	st := &lightStore{}
	ls := &LightSync{Govee: g, Store: st}
	ctx := context.Background()

	rep, err := ls.Sync(ctx)
	if err != nil || rep.Lights != 1 || len(rep.Added) != 1 || len(rep.Skipped) != 1 || len(st.lights) != 1 {
		t.Fatalf("first sync = %+v, %v (%+v)", rep, err, st.lights)
	}
	if rep, _ := ls.Sync(ctx); len(rep.Added)+len(rep.Renamed) != 0 {
		t.Fatalf("nothing changed, got %+v", rep)
	}

	g.devs[0].Name = "Lamplist"
	if rep, _ := ls.Sync(ctx); len(rep.Renamed) != 1 || st.lights[0].Name != "Lamplist" {
		t.Fatalf("rename in app = %+v (%+v)", rep, st.lights)
	}

	st.lights[0].Name = "TV-ljus" // renamed via the API: kept
	g.devs[0].Name = "Strip"
	if rep, _ := ls.Sync(ctx); len(rep.Renamed) != 0 || st.lights[0].Name != "TV-ljus" {
		t.Fatalf("API name should be kept: %+v (%+v)", rep, st.lights)
	}
}
