// Package plugsync keeps the plugs and sensors tables in step with the Tuya account: plugs
// and sensors added in the Smart Life / Tuya app are added, and plugs that changed IP address
// or local key (after re-pairing) are found again. Used by the API in the background and by cmd/tuyasetup.
package plugsync

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/jonas/go_api/internal/sensors"
	"github.com/jonas/go_api/internal/store"
	"github.com/jonas/go_api/internal/tuya"
	"github.com/jonas/go_api/internal/tuyacloud"
)

// PlugCategories are the Tuya categories handled as plugs (data point 1 = on/off).
var PlugCategories = map[string]bool{"cz": true, "pc": true, "kg": true, "tdq": true}

// IsIRDevice reports whether a Tuya category is a device under an IR blaster (infrared_tv,
// infrared_box, infrared_stb ...), controlled through the cloud.
func IsIRDevice(category string) bool { return strings.HasPrefix(category, "infrared_") }

type Cloud interface {
	Devices(ctx context.Context, anyDeviceID string) ([]tuyacloud.Device, error)
}

type Store interface {
	ListPlugs(ctx context.Context) ([]store.Plug, error)
	UpsertPlug(ctx context.Context, p store.Plug) error
	ListSensors(ctx context.Context) ([]store.Sensor, error)
	UpsertSensor(ctx context.Context, x store.Sensor) error
	ListIRDevices(ctx context.Context) ([]store.IRDevice, error)
	UpsertIRDevice(ctx context.Context, x store.IRDevice) error
}

// scaler is implemented by the real cloud client: the decimals of a device's values.
type scaler interface {
	Scales(ctx context.Context, deviceID string) (map[string]int, error)
}

type Syncer struct {
	Cloud      Cloud
	Store      Store
	DeviceHint string         // TUYA_DEVICE_ID, only needed for some Tuya projects
	Subnets    []netip.Prefix // LAN_SUBNET; the /24 of known plugs and local interfaces are added
	Listen     time.Duration  // how long to listen for UDP broadcasts first (0 = skip)
	DryRun     bool

	// Reachable reports whether a plug currently answers at its stored address. Optional:
	// the API passes a check that goes through its own connection to the plug, so the two
	// don't compete for the device's few connection slots.
	Reachable func(ctx context.Context, deviceID string) bool

	// CloudOnline, if set, gets whether each plug is online according to the Tuya cloud
	// (device id → online) as soon as the device list has been fetched, before the slow part
	// of the sync. The API uses it to give up quickly on plugs that are off the Wi-Fi.
	CloudOnline func(online map[string]bool)

	Progress func(format string, args ...any) // optional, for the setup command

	mu sync.Mutex // one sync at a time

	// Replaced in tests.
	scan   func(context.Context, []netip.Prefix) ([]netip.Addr, error)
	detect func(ctx context.Context, id, key, ip string) (string, error)
	status func(ctx context.Context, id, key, ip, version string) error
}

type Report struct {
	Plugs    int          `json:"plugs"`               // plugs in the Tuya account
	Added    []store.Plug `json:"added,omitempty"`     // new in the database
	Updated  []store.Plug `json:"updated,omitempty"`   // new IP address, version or key
	Renamed  []Rename     `json:"renamed,omitempty"`   // plugs that took a new name from the app
	NotFound []string     `json:"not_found,omitempty"` // names of plugs not found on the network
	Offline  []string     `json:"offline,omitempty"`   // names of plugs offline in the Tuya app too (not looked for)
	Skipped  []string     `json:"skipped,omitempty"`   // devices that are neither plugs nor sensors

	Sensors        int            `json:"sensors"`                   // sensors in the Tuya account
	SensorsAdded   []store.Sensor `json:"sensors_added,omitempty"`   // new in the database
	SensorsRenamed []Rename       `json:"sensors_renamed,omitempty"` // took a new name from the app

	IRDevices        int              `json:"ir_devices"`                   // IR devices (TV ...) in the Tuya account
	IRDevicesAdded   []store.IRDevice `json:"ir_devices_added,omitempty"`   // new in the database
	IRDevicesRenamed []Rename         `json:"ir_devices_renamed,omitempty"` // took a new name from the app
}

// Rename is a plug that was renamed in the Tuya app.
type Rename struct {
	ID   int    `json:"id"`
	From string `json:"from"`
	To   string `json:"to"`
}

type located struct{ ip, version string }

func (s *Syncer) Sync(ctx context.Context) (Report, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var rep Report

	// 1. The Tuya account: ids, names and local keys
	s.progress("Hämtar enheter från Tuya-molnet...")
	devices, err := s.Cloud.Devices(ctx, s.DeviceHint)
	if err != nil {
		return rep, fmt.Errorf("Tuya-molnet: %w", err)
	}
	var cloud, sensorDevs, irDevs []tuyacloud.Device
	for _, d := range devices {
		switch {
		case PlugCategories[d.Category]:
			cloud = append(cloud, d)
		case sensors.Categories[d.Category]:
			sensorDevs = append(sensorDevs, d)
		case IsIRDevice(d.Category):
			irDevs = append(irDevs, d)
		default:
			rep.Skipped = append(rep.Skipped, d.Name)
		}
	}
	rep.Sensors = len(sensorDevs)
	rep.IRDevices = len(irDevs)
	rep.Plugs = len(cloud)
	s.progress("  %d uttag i kontot", len(cloud))
	if s.CloudOnline != nil {
		online := make(map[string]bool, len(cloud))
		for _, d := range cloud {
			online[d.ID] = d.Online
		}
		s.CloudOnline(online)
	}

	existing, err := s.Store.ListPlugs(ctx)
	if err != nil {
		return rep, err
	}
	known := map[string]store.Plug{}
	for _, p := range existing {
		known[p.DeviceID] = p
	}

	// 2. Which plugs answer where the database says they are?
	found := map[string]located{}
	taken := map[string]bool{} // IPs that belong to a plug that answered
	var missing []tuyacloud.Device
	for _, d := range cloud {
		p, ok := known[d.ID]
		if ok && p.IP != "" && s.answers(ctx, d, p) {
			found[d.ID] = located{p.IP, p.Version}
			taken[p.IP] = true
			continue
		}
		if !d.Online {
			continue // off the Wi-Fi (no power?): it isn't on the network to be found
		}
		missing = append(missing, d)
	}

	// 3. Look for the rest on the network
	if len(missing) > 0 {
		s.locate(ctx, missing, existing, known, found, taken)
	}

	// 4. Save what's new or changed
	for _, d := range cloud {
		loc, ok := found[d.ID]
		p, isKnown := known[d.ID]
		switch {
		case ok:
		case !d.Online:
			rep.Offline = append(rep.Offline, d.Name)
		default:
			rep.NotFound = append(rep.NotFound, d.Name)
		}
		// The name follows the app unless it has been changed via the API.
		followsApp := isKnown && (p.AppName == "" || p.Name == p.AppName)
		rename := followsApp && p.Name != d.Name
		moved := ok && (p.IP != loc.ip || p.Version != loc.version)
		changed := !isKnown || p.LocalKey != d.LocalKey || moved || p.AppName != d.Name
		if !changed {
			continue
		}
		np := store.Plug{Name: d.Name, DeviceID: d.ID, LocalKey: d.LocalKey, IP: loc.ip, Version: loc.version}
		if !s.DryRun {
			err := s.Store.UpsertPlug(ctx, np)
			if errors.Is(err, store.ErrDuplicate) {
				if isKnown { // the new app name is taken by another plug: keep the old name
					err, rename = nil, false
				} else {
					np.Name, np.AppName = d.Name+" ("+d.ID[len(d.ID)-4:]+")", d.Name
					err = s.Store.UpsertPlug(ctx, np)
				}
			}
			if err != nil {
				return rep, fmt.Errorf("kunde inte spara %s: %w", d.Name, err)
			}
		}
		if !isKnown {
			rep.Added = append(rep.Added, np)
			continue
		}
		np.ID, np.Name = p.ID, p.Name
		if rename {
			np.Name = d.Name
			rep.Renamed = append(rep.Renamed, Rename{ID: p.ID, From: p.Name, To: d.Name})
		}
		if p.LocalKey != d.LocalKey || moved {
			rep.Updated = append(rep.Updated, np)
		}
	}
	if err := s.syncSensors(ctx, sensorDevs, &rep); err != nil {
		return rep, err
	}
	return rep, s.syncIR(ctx, irDevs, &rep)
}

// syncIR adds new IR devices and follows renames in the app, like for sensors. They are
// controlled through the cloud, so there's nothing to find on the network.
func (s *Syncer) syncIR(ctx context.Context, devs []tuyacloud.Device, rep *Report) error {
	existing, err := s.Store.ListIRDevices(ctx)
	if err != nil {
		return err
	}
	known := map[string]store.IRDevice{}
	for _, x := range existing {
		known[x.DeviceID] = x
	}
	for _, d := range devs {
		x, isKnown := known[d.ID]
		rename := isKnown && (x.AppName == "" || x.Name == x.AppName) && x.Name != d.Name
		if isKnown && x.AppName == d.Name && x.Category == d.Category && x.Product == d.ProductName {
			continue
		}
		nx := store.IRDevice{Name: d.Name, DeviceID: d.ID, Category: d.Category, Product: d.ProductName}
		if !s.DryRun {
			err := s.Store.UpsertIRDevice(ctx, nx)
			if errors.Is(err, store.ErrDuplicate) {
				if isKnown {
					err, rename = nil, false
				} else {
					nx.Name, nx.AppName = d.Name+" ("+d.ID[len(d.ID)-4:]+")", d.Name
					err = s.Store.UpsertIRDevice(ctx, nx)
				}
			}
			if err != nil {
				return fmt.Errorf("kunde inte spara IR-apparaten %s: %w", d.Name, err)
			}
		}
		switch {
		case !isKnown:
			rep.IRDevicesAdded = append(rep.IRDevicesAdded, nx)
		case rename:
			rep.IRDevicesRenamed = append(rep.IRDevicesRenamed, Rename{ID: x.ID, From: x.Name, To: d.Name})
		}
	}
	return nil
}

// syncSensors adds new sensors and follows renames in the app, like for plugs. Sensors are
// read through the cloud, so there's nothing to find on the network.
func (s *Syncer) syncSensors(ctx context.Context, devs []tuyacloud.Device, rep *Report) error {
	existing, err := s.Store.ListSensors(ctx)
	if err != nil {
		return err
	}
	known := map[string]store.Sensor{}
	for _, x := range existing {
		known[x.DeviceID] = x
	}
	for _, d := range devs {
		x, isKnown := known[d.ID]
		rename := isKnown && (x.AppName == "" || x.Name == x.AppName) && x.Name != d.Name
		if isKnown && x.AppName == d.Name && x.Category == d.Category && x.Product == d.ProductName {
			continue
		}
		ns := store.Sensor{Name: d.Name, DeviceID: d.ID, Category: d.Category, Product: d.ProductName}
		if sc, ok := s.Cloud.(scaler); ok && !isKnown {
			if m, err := sc.Scales(ctx, d.ID); err == nil {
				ns.Scales = sensors.EncodeScales(m)
			}
		}
		if !s.DryRun {
			err := s.Store.UpsertSensor(ctx, ns)
			if errors.Is(err, store.ErrDuplicate) {
				if isKnown {
					err, rename = nil, false
				} else {
					ns.Name, ns.AppName = d.Name+" ("+d.ID[len(d.ID)-4:]+")", d.Name
					err = s.Store.UpsertSensor(ctx, ns)
				}
			}
			if err != nil {
				return fmt.Errorf("kunde inte spara sensorn %s: %w", d.Name, err)
			}
		}
		switch {
		case !isKnown:
			rep.SensorsAdded = append(rep.SensorsAdded, ns)
		case rename:
			rep.SensorsRenamed = append(rep.SensorsRenamed, Rename{ID: x.ID, From: x.Name, To: d.Name})
		}
	}
	return nil
}

// answers checks a known plug at its stored address.
func (s *Syncer) answers(ctx context.Context, d tuyacloud.Device, p store.Plug) bool {
	if s.Reachable != nil && p.LocalKey == d.LocalKey {
		return s.Reachable(ctx, d.ID)
	}
	cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	return s.statusFn()(cctx, d.ID, d.LocalKey, p.IP, p.Version) == nil
}

func (s *Syncer) statusFn() func(ctx context.Context, id, key, ip, version string) error {
	if s.status != nil {
		return s.status
	}
	return func(ctx context.Context, id, key, ip, version string) error {
		dev := &tuya.Device{ID: id, Key: key, IP: ip, Version: version, Timeout: 4 * time.Second}
		_, err := dev.Status(ctx)
		return err
	}
}

func (s *Syncer) locate(ctx context.Context, missing []tuyacloud.Device, existing []store.Plug,
	known map[string]store.Plug, found map[string]located, taken map[string]bool) {

	// a) Broadcasts: cheap and gives the version directly, but often blocked.
	if s.Listen > 0 {
		s.progress("Lyssnar efter uttag på nätverket (%s)...", s.Listen)
		want := map[string]bool{}
		for _, d := range missing {
			want[d.ID] = true
		}
		var mu sync.Mutex
		lctx, stop := context.WithTimeout(ctx, s.Listen)
		_ = tuya.Discover(lctx, func(f tuya.Found) {
			mu.Lock()
			defer mu.Unlock()
			if want[f.ID] {
				found[f.ID] = located{f.IP, f.Version}
				taken[f.IP] = true
				delete(want, f.ID)
				if len(want) == 0 {
					stop()
				}
			}
		})
		stop()
	}
	var rest []tuyacloud.Device
	for _, d := range missing {
		if _, ok := found[d.ID]; !ok {
			rest = append(rest, d)
		}
	}
	if len(rest) == 0 {
		return
	}

	// b) Find everything with the Tuya port open and try each plug's key.
	nets := s.networks(existing)
	s.progress("Söker igenom %s efter Tuya-enheter...", formatNets(nets))
	scan := tuya.Scan
	if s.scan != nil {
		scan = s.scan
	}
	addrs, err := scan(ctx, nets)
	if err != nil && ctx.Err() == nil {
		s.progress("  %v", err)
	}
	var candidates []string
	for _, a := range addrs {
		if !taken[a.String()] {
			candidates = append(candidates, a.String())
		}
	}
	s.progress("  %d Tuya-enheter att prova: %s", len(candidates), strings.Join(candidates, ", "))

	detect := tuya.DetectVersion
	if s.detect != nil {
		detect = s.detect
	}
	for _, d := range rest {
		// Its old address first: after re-pairing it usually keeps the IP but gets a new key.
		order := candidates
		if p, ok := known[d.ID]; ok && p.IP != "" {
			order = append([]string{p.IP}, without(candidates, p.IP)...)
		}
		for _, ip := range order {
			if taken[ip] || ctx.Err() != nil {
				continue
			}
			dctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			v, err := detect(dctx, d.ID, d.LocalKey, ip)
			cancel()
			if err == nil {
				s.progress("  %s: %s (v%s)", d.Name, ip, v)
				found[d.ID] = located{ip, v}
				taken[ip] = true
				break
			}
		}
	}
}

// networks returns the networks to scan: LAN_SUBNET and the /24 around every known plug.
// Only when neither exists (the very first plug, outside Docker) are this machine's own
// networks used – skipping Docker's and other virtual bridges.
func (s *Syncer) networks(existing []store.Plug) []netip.Prefix {
	seen := map[netip.Prefix]bool{}
	var out []netip.Prefix
	add := func(p netip.Prefix) {
		p = p.Masked()
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	for _, p := range s.Subnets {
		add(p)
	}
	for _, p := range existing {
		if a, err := netip.ParseAddr(p.IP); err == nil && a.Is4() {
			add(netip.PrefixFrom(a, 24))
		}
	}
	if len(out) > 0 {
		return out
	}
	ifaces, _ := net.Interfaces()
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 || virtual(ifc.Name) {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok {
				if ip, ok := netip.AddrFromSlice(n.IP); ok {
					if ip = ip.Unmap(); ip.Is4() && ip.IsPrivate() {
						add(netip.PrefixFrom(ip, 24))
					}
				}
			}
		}
	}
	return out
}

func virtual(name string) bool {
	for _, p := range []string{"docker", "br-", "veth", "virbr", "vboxnet", "vmnet", "tun", "tap", "wg", "zt", "tailscale"} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

func (s *Syncer) progress(format string, args ...any) {
	if s.Progress != nil {
		s.Progress(format, args...)
	}
}

func without(list []string, x string) []string {
	out := make([]string, 0, len(list))
	for _, v := range list {
		if v != x {
			out = append(out, v)
		}
	}
	return out
}

func formatNets(nets []netip.Prefix) string {
	s := ""
	for i, n := range nets {
		if i > 0 {
			s += ", "
		}
		s += n.String()
	}
	return s
}
