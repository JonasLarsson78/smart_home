package plugsync

import (
	"context"
	"errors"
	"net/netip"
	"testing"

	"github.com/jonas/go_api/internal/store"
	"github.com/jonas/go_api/internal/tuyacloud"
)

type fakeCloud []tuyacloud.Device

func (c fakeCloud) Devices(context.Context, string) ([]tuyacloud.Device, error) { return c, nil }

type fakeStore struct{ plugs []store.Plug }

func (s *fakeStore) ListPlugs(context.Context) ([]store.Plug, error) { return s.plugs, nil }

func (s *fakeStore) UpsertPlug(_ context.Context, p store.Plug) error {
	for i, e := range s.plugs {
		if e.DeviceID == p.DeviceID {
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
		{ID: "old", Name: "Kontor", LocalKey: "k1", Category: "cz"},
		{ID: "new", Name: "Sovrum", LocalKey: "k2", Category: "cz"},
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
	cloud := fakeCloud{{ID: "p", Name: "Kontor", LocalKey: "new-key", Category: "cz"}}
	st := &fakeStore{plugs: []store.Plug{{ID: 1, Name: "Mitt namn", DeviceID: "p", LocalKey: "old-key", IP: "10.0.0.80", Version: "3.3"}}}
	lan := map[string]dev{"p": {"10.0.0.81", "new-key", "3.3"}}

	rep, err := newSyncer(cloud, st, lan).Sync(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Updated) != 1 || rep.Updated[0].IP != "10.0.0.81" || rep.Updated[0].Name != "Mitt namn" {
		t.Fatalf("updated = %+v", rep.Updated)
	}
	if p := st.plugs[0]; p.IP != "10.0.0.81" || p.LocalKey != "new-key" || p.Name != "Mitt namn" {
		t.Errorf("db = %+v (name must be kept)", p)
	}
}

func TestSyncPlugNotOnNetwork(t *testing.T) {
	cloud := fakeCloud{{ID: "x", Name: "Hall", LocalKey: "k", Category: "cz"}}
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

func TestSyncDryRunSavesNothing(t *testing.T) {
	cloud := fakeCloud{{ID: "new", Name: "Sovrum", LocalKey: "k2", Category: "cz"}}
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
