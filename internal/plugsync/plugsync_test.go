package plugsync

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"testing"

	"github.com/jonas/go_api/internal/store"
	"github.com/jonas/go_api/internal/tuyacloud"
)

type fakeCloud []tuyacloud.Device

func (c fakeCloud) Devices(context.Context, string) ([]tuyacloud.Device, error) { return c, nil }

type fakeStore struct {
	plugs   []store.Plug
	sensors []store.Sensor
	irs     []store.IRDevice
}

func (s *fakeStore) ListIRDevices(context.Context) ([]store.IRDevice, error) {
	return append([]store.IRDevice(nil), s.irs...), nil
}

func (s *fakeStore) UpsertIRDevice(_ context.Context, x store.IRDevice) error {
	app := cmpOr(x.AppName, x.Name)
	for i, e := range s.irs {
		if e.DeviceID == x.DeviceID {
			if e.AppName == "" || e.Name == e.AppName {
				e.Name = x.Name
			}
			e.AppName, e.Category, e.Product = app, x.Category, x.Product
			s.irs[i] = e
			return nil
		}
	}
	x.ID, x.AppName = len(s.irs)+1, app
	s.irs = append(s.irs, x)
	return nil
}

func (s *fakeStore) ListPlugs(context.Context) ([]store.Plug, error) { return s.plugs, nil }

func (s *fakeStore) ListSensors(context.Context) ([]store.Sensor, error) {
	return append([]store.Sensor(nil), s.sensors...), nil
}

func (s *fakeStore) UpsertSensor(_ context.Context, x store.Sensor) error {
	app := cmpOr(x.AppName, x.Name)
	for i, e := range s.sensors {
		if e.DeviceID == x.DeviceID {
			if e.AppName == "" || e.Name == e.AppName {
				e.Name = x.Name
			}
			e.AppName, e.Category, e.Product = app, x.Category, x.Product
			if x.Scales != "" {
				e.Scales = x.Scales
			}
			s.sensors[i] = e
			return nil
		}
	}
	x.ID, x.AppName = len(s.sensors)+1, app
	s.sensors = append(s.sensors, x)
	return nil
}

func (s *fakeStore) UpsertPlug(_ context.Context, p store.Plug) error {
	for i, e := range s.plugs {
		if e.DeviceID == p.DeviceID {
			app := cmpOr(p.AppName, p.Name)
			if e.AppName == "" || e.Name == e.AppName {
				for _, o := range s.plugs {
					if o.DeviceID != p.DeviceID && o.Name == p.Name {
						return store.ErrDuplicate // (real store saves the rest first)
					}
				}
				e.Name = p.Name
			}
			e.AppName = app
			e.LocalKey = p.LocalKey
			if p.IP != "" {
				e.IP = p.IP
			}
			if p.Version != "" {
				e.Version = p.Version
			}
			s.plugs[i] = e
			return nil
		}
	}
	for _, e := range s.plugs {
		if e.Name == p.Name {
			return store.ErrDuplicate
		}
	}
	p.ID = len(s.plugs) + 1
	p.AppName = cmpOr(p.AppName, p.Name)
	s.plugs = append(s.plugs, p)
	return nil
}

// fakeLAN: device id → ip, key, version as they really are on the network.
type dev struct{ ip, key, version string }

func newSyncer(cloud fakeCloud, st *fakeStore, lan map[string]dev) *Syncer {
	return &Syncer{
		Cloud: cloud, Store: st,
		Subnets: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/24")},
		scan: func(context.Context, []netip.Prefix) ([]netip.Addr, error) {
			var out []netip.Addr
			for _, d := range lan {
				out = append(out, netip.MustParseAddr(d.ip))
			}
			out = append(out, netip.MustParseAddr("10.0.0.200")) // some other Tuya device
			return out, nil
		},
		detect: func(_ context.Context, id, key, ip string) (string, error) {
			if d, ok := lan[id]; ok && d.ip == ip && d.key == key {
				return d.version, nil
			}
			return "", errors.New("wrong key")
		},
		status: func(_ context.Context, id, key, ip, version string) error {
			if d, ok := lan[id]; ok && d.ip == ip && d.key == key && d.version == version {
				return nil
			}
			return errors.New("no answer")
		},
	}
}

func TestSyncAddsNewPlugFromApp(t *testing.T) {
	cloud := fakeCloud{
		{ID: "old", Name: "Kontor", LocalKey: "k1", Category: "cz", Online: true},
		{ID: "new", Name: "Sovrum", LocalKey: "k2", Category: "cz", Online: true},
		{ID: "cam", Name: "Kamera", LocalKey: "k3", Category: "sp"},
	}
	st := &fakeStore{plugs: []store.Plug{{ID: 1, Name: "Kontor", DeviceID: "old", LocalKey: "k1", IP: "10.0.0.80", Version: "3.3"}}}
	lan := map[string]dev{"old": {"10.0.0.80", "k1", "3.3"}, "new": {"10.0.0.79", "k2", "3.4"}}

	rep, err := newSyncer(cloud, st, lan).Sync(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Added) != 1 || rep.Added[0].IP != "10.0.0.79" || rep.Added[0].Version != "3.4" {
		t.Fatalf("added = %+v", rep.Added)
	}
	if len(rep.Updated) != 0 || len(rep.NotFound) != 0 || len(rep.Skipped) != 1 || rep.Plugs != 2 {
		t.Errorf("report = %+v", rep)
	}
	if len(st.plugs) != 2 || st.plugs[1].Name != "Sovrum" || st.plugs[1].IP != "10.0.0.79" {
		t.Errorf("db = %+v", st.plugs)
	}

	// Running again changes nothing.
	rep, _ = newSyncer(cloud, st, lan).Sync(context.Background())
	if len(rep.Added)+len(rep.Updated)+len(rep.NotFound) != 0 {
		t.Errorf("second sync = %+v", rep)
	}
}

func TestSyncFollowsNewIPAndNewKey(t *testing.T) {
	// The plug got a new IP from the router, and was re-paired so its key changed too.
	cloud := fakeCloud{{ID: "p", Name: "Kontor", LocalKey: "new-key", Category: "cz", Online: true}}
	st := &fakeStore{plugs: []store.Plug{{ID: 1, Name: "Mitt namn", AppName: "Kontor", DeviceID: "p", LocalKey: "old-key", IP: "10.0.0.80", Version: "3.3"}}}
	lan := map[string]dev{"p": {"10.0.0.81", "new-key", "3.3"}}

	rep, err := newSyncer(cloud, st, lan).Sync(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Updated) != 1 || rep.Updated[0].IP != "10.0.0.81" || rep.Updated[0].Name != "Mitt namn" {
		t.Fatalf("updated = %+v", rep.Updated)
	}
	if p := st.plugs[0]; p.IP != "10.0.0.81" || p.LocalKey != "new-key" || p.Name != "Mitt namn" {
		t.Errorf("db = %+v (name set via the API must be kept)", p)
	}
	if len(rep.Renamed) != 0 {
		t.Errorf("renamed = %+v", rep.Renamed)
	}
}

func TestSyncFollowsRenameInApp(t *testing.T) {
	cloud := fakeCloud{
		{ID: "a", Name: "Sovrum - Fönster", LocalKey: "ka", Category: "cz", Online: true},
		{ID: "b", Name: "Hall", LocalKey: "kb", Category: "cz", Online: true},
		{ID: "c", Name: "Kök", LocalKey: "kc", Category: "cz", Online: true},
	}
	st := &fakeStore{plugs: []store.Plug{
		{ID: 1, Name: "Sovrum", AppName: "Sovrum", DeviceID: "a", LocalKey: "ka", IP: "10.0.0.1", Version: "3.3"},
		{ID: 2, Name: "Gammalt", DeviceID: "b", LocalKey: "kb", IP: "10.0.0.2", Version: "3.3"},                    // from before app_name existed
		{ID: 3, Name: "Mitt kök", AppName: "Köket", DeviceID: "c", LocalKey: "kc", IP: "10.0.0.3", Version: "3.3"}, // renamed via API
	}}
	lan := map[string]dev{"a": {"10.0.0.1", "ka", "3.3"}, "b": {"10.0.0.2", "kb", "3.3"}, "c": {"10.0.0.3", "kc", "3.3"}}

	rep, err := newSyncer(cloud, st, lan).Sync(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []Rename{{1, "Sovrum", "Sovrum - Fönster"}, {2, "Gammalt", "Hall"}}
	if fmt.Sprint(rep.Renamed) != fmt.Sprint(want) || len(rep.Updated) != 0 {
		t.Fatalf("renamed = %+v, updated = %+v", rep.Renamed, rep.Updated)
	}
	for i, name := range []string{"Sovrum - Fönster", "Hall", "Mitt kök"} {
		if st.plugs[i].Name != name {
			t.Errorf("plug %d = %q, want %q", i+1, st.plugs[i].Name, name)
		}
	}
	if st.plugs[2].AppName != "Kök" {
		t.Errorf("app name not tracked: %+v", st.plugs[2])
	}

	// A second sync changes nothing.
	rep, _ = newSyncer(cloud, st, lan).Sync(context.Background())
	if len(rep.Renamed)+len(rep.Updated)+len(rep.Added) != 0 {
		t.Errorf("second sync = %+v", rep)
	}
}

func TestSyncRenameToTakenNameKeepsOldName(t *testing.T) {
	cloud := fakeCloud{
		{ID: "a", Name: "Hall", LocalKey: "ka", Category: "cz", Online: true},
		{ID: "b", Name: "Hall", LocalKey: "kb", Category: "cz", Online: true},
	}
	st := &fakeStore{plugs: []store.Plug{
		{ID: 1, Name: "Hall", AppName: "Hall", DeviceID: "a", LocalKey: "ka", IP: "10.0.0.1", Version: "3.3"},
		{ID: 2, Name: "Kök", AppName: "Kök", DeviceID: "b", LocalKey: "kb", IP: "10.0.0.2", Version: "3.3"},
	}}
	lan := map[string]dev{"a": {"10.0.0.1", "ka", "3.3"}, "b": {"10.0.0.2", "kb", "3.3"}}
	rep, err := newSyncer(cloud, st, lan).Sync(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Renamed) != 0 || st.plugs[1].Name != "Kök" {
		t.Errorf("renamed = %+v, plug 2 = %+v", rep.Renamed, st.plugs[1])
	}
}

func TestSyncPlugNotOnNetwork(t *testing.T) {
	cloud := fakeCloud{{ID: "x", Name: "Hall", LocalKey: "k", Category: "cz", Online: true}}
	st := &fakeStore{}
	rep, err := newSyncer(cloud, st, map[string]dev{}).Sync(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// Saved without an IP so it shows up as soon as it's found.
	if len(rep.NotFound) != 1 || len(rep.Added) != 1 || st.plugs[0].IP != "" {
		t.Errorf("report = %+v, db = %+v", rep, st.plugs)
	}
}

func TestSyncOfflineInAppIsNotLookedFor(t *testing.T) {
	cloud := fakeCloud{
		{ID: "x", Name: "Hall", LocalKey: "k", Category: "cz"}, // offline in the app
		{ID: "y", Name: "Kök", LocalKey: "ky", Category: "cz", Online: true},
	}
	st := &fakeStore{plugs: []store.Plug{
		{ID: 1, Name: "Hall", AppName: "Hall", DeviceID: "x", LocalKey: "k", IP: "10.0.0.5", Version: "3.3"},
		{ID: 2, Name: "Kök", AppName: "Kök", DeviceID: "y", LocalKey: "ky", IP: "10.0.0.6", Version: "3.3"},
	}}
	s := newSyncer(cloud, st, map[string]dev{"y": {"10.0.0.6", "ky", "3.3"}})
	var got map[string]bool
	s.CloudOnline = func(m map[string]bool) { got = m }
	tried := map[string]bool{}
	detect := s.detect
	s.detect = func(ctx context.Context, id, key, ip string) (string, error) {
		tried[id] = true
		return detect(ctx, id, key, ip)
	}
	rep, err := s.Sync(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Offline) != 1 || rep.Offline[0] != "Hall" || len(rep.NotFound) != 0 || len(rep.Updated) != 0 {
		t.Errorf("report = %+v", rep)
	}
	if tried["x"] {
		t.Error("looked for a plug that is offline in the app")
	}
	if st.plugs[0].IP != "10.0.0.5" {
		t.Errorf("offline plug lost its address: %+v", st.plugs[0])
	}
	if got["x"] || !got["y"] || len(got) != 2 {
		t.Errorf("CloudOnline got %v", got)
	}
}

func TestSyncOfflineInAppStillAnsweringIsFound(t *testing.T) {
	// The cloud's flag lags behind: a plug that answers at its address counts as found.
	cloud := fakeCloud{{ID: "x", Name: "Hall", LocalKey: "k", Category: "cz"}}
	st := &fakeStore{plugs: []store.Plug{{ID: 1, Name: "Hall", AppName: "Hall", DeviceID: "x", LocalKey: "k", IP: "10.0.0.5", Version: "3.3"}}}
	rep, err := newSyncer(cloud, st, map[string]dev{"x": {"10.0.0.5", "k", "3.3"}}).Sync(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Offline)+len(rep.NotFound) != 0 {
		t.Errorf("report = %+v", rep)
	}
}

func TestSyncDryRunSavesNothing(t *testing.T) {
	cloud := fakeCloud{{ID: "new", Name: "Sovrum", LocalKey: "k2", Category: "cz", Online: true}}
	st := &fakeStore{}
	s := newSyncer(cloud, st, map[string]dev{"new": {"10.0.0.79", "k2", "3.3"}})
	s.DryRun = true
	rep, _ := s.Sync(context.Background())
	if len(rep.Added) != 1 || len(st.plugs) != 0 {
		t.Errorf("report = %+v, db = %+v", rep, st.plugs)
	}
}

func TestNetworksPreferKnownPlugs(t *testing.T) {
	s := &Syncer{Subnets: []netip.Prefix{netip.MustParsePrefix("10.1.0.0/24")}}
	got := s.networks([]store.Plug{{IP: "192.168.50.80"}, {IP: "192.168.50.79"}, {IP: ""}})
	if len(got) != 2 || got[0].String() != "10.1.0.0/24" || got[1].String() != "192.168.50.0/24" {
		t.Errorf("networks = %v", got)
	}
	if !virtual("docker0") || !virtual("br-1a2b") || virtual("eth0") || virtual("wlp2s0") {
		t.Error("virtual() misclassified an interface")
	}
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

type scalingCloud struct {
	fakeCloud
	calls int
}

func (c *scalingCloud) Scales(context.Context, string) (map[string]int, error) {
	c.calls++
	return map[string]int{"va_temperature": 1}, nil
}

func TestSyncAddsAndRenamesSensors(t *testing.T) {
	cloud := &scalingCloud{fakeCloud: fakeCloud{
		{ID: "t1", Name: "Vardagsrum - Termometer", Category: "wsdcg", ProductName: "T & H Sensor"},
		{ID: "x", Name: "Dörrklocka", Category: "wxml"},
	}}
	st := &fakeStore{}
	s := newSyncer(fakeCloud{}, st, nil)
	s.Cloud = cloud

	rep, err := s.Sync(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Sensors != 1 || len(rep.SensorsAdded) != 1 || fmt.Sprint(rep.Skipped) != "[Dörrklocka]" {
		t.Fatalf("report = %+v", rep)
	}
	if x := st.sensors[0]; x.Name != "Vardagsrum - Termometer" || x.Scales != `{"va_temperature":1}` || x.Category != "wsdcg" {
		t.Fatalf("sensor = %+v", x)
	}

	// Nothing changed: no writes, no extra cloud calls.
	if rep, _ = s.Sync(context.Background()); len(rep.SensorsAdded)+len(rep.SensorsRenamed) != 0 || cloud.calls != 1 {
		t.Fatalf("second sync = %+v, scale calls = %d", rep, cloud.calls)
	}

	// Renamed in the app.
	cloud.fakeCloud[0].Name = "Vardagsrum"
	rep, _ = s.Sync(context.Background())
	if fmt.Sprint(rep.SensorsRenamed) != "[{1 Vardagsrum - Termometer Vardagsrum}]" || st.sensors[0].Name != "Vardagsrum" {
		t.Fatalf("rename: %+v, %+v", rep.SensorsRenamed, st.sensors[0])
	}
	if st.sensors[0].Scales != `{"va_temperature":1}` {
		t.Errorf("scales lost: %+v", st.sensors[0])
	}
}

func TestSyncAddsAndRenamesIRDevices(t *testing.T) {
	cloud := fakeCloud{
		{ID: "ir-hub", Name: "Smart IR", Category: "wnykq"},
		{ID: "tv1", Name: "TV", Category: "infrared_tv", ProductName: "TV"},
		{ID: "box1", Name: "TV Box", Category: "infrared_box", ProductName: "TV box"},
	}
	st := &fakeStore{}
	s := newSyncer(cloud, st, nil)

	rep, err := s.Sync(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if rep.IRDevices != 2 || len(rep.IRDevicesAdded) != 2 || fmt.Sprint(rep.Skipped) != "[Smart IR]" {
		t.Fatalf("report = %+v", rep)
	}
	if x := st.irs[0]; x.Name != "TV" || x.DeviceID != "tv1" || x.Category != "infrared_tv" {
		t.Fatalf("ir device = %+v", x)
	}
	if rep, _ = s.Sync(context.Background()); len(rep.IRDevicesAdded)+len(rep.IRDevicesRenamed) != 0 {
		t.Fatalf("second sync = %+v", rep)
	}
	cloud[1].Name = "LG"
	rep, _ = s.Sync(context.Background())
	if fmt.Sprint(rep.IRDevicesRenamed) != "[{1 TV LG}]" || st.irs[0].Name != "LG" {
		t.Fatalf("rename: %+v, %+v", rep.IRDevicesRenamed, st.irs[0])
	}
}
