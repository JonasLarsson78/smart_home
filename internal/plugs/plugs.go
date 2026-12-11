// Package plugs exposes the Tuya smart plugs stored in the database.
package plugs

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"

	"github.com/jonas/go_api/internal/tuya"
)

// Standard Tuya data points for smart plugs with energy monitoring.
// Some models use other numbers; the raw values are always returned in Status.DPS.
const (
	dpSwitch  = "1"
	dpCurrent = "18" // mA
	dpPower   = "19" // W × 10
	dpVoltage = "20" // V × 10
)

var ErrNotFound = errors.New("uttaget finns inte")

// Device is what a plug needs from the Tuya client (an interface so it can be faked in tests).
type Device interface {
	Status(ctx context.Context) (map[string]any, error)
	Set(ctx context.Context, dps map[string]any) (map[string]any, error)
}

// Config describes one plug.
type Config struct {
	ID       int
	Name     string
	DeviceID string
	Key      string
	IP       string
	Version  string
}

type Plug struct {
	Num     int    `json:"id"`
	Name    string `json:"name"`
	IP      string `json:"ip"`
	Version string `json:"version"`
	cfg     Config
	dev     Device
}

type Status struct {
	ID        int            `json:"id"`
	Name      string         `json:"name"`
	On        bool           `json:"on"`
	PowerW    *float64       `json:"power_w,omitempty"`
	VoltageV  *float64       `json:"voltage_v,omitempty"`
	CurrentMA *float64       `json:"current_ma,omitempty"`
	DPS       map[string]any `json:"dps"`
}

// Registry is the current set of plugs. It is safe for concurrent use and can be replaced
// at runtime with Set (e.g. after the database changed).
type Registry struct {
	mu   sync.RWMutex
	list []*Plug
}

// Set replaces the plugs. Unchanged plugs keep their device, so in-flight requests and
// per-device locking are unaffected. Plugs without an IP address (not found on the network
// yet – the sync keeps looking) are left out quietly; other invalid entries are skipped and
// returned as errors.
func (r *Registry) Set(cfgs []Config) []error {
	r.mu.Lock()
	defer r.mu.Unlock()
	old := map[int]*Plug{}
	for _, p := range r.list {
		old[p.Num] = p
	}
	var list []*Plug
	var errs []error
	for _, c := range cfgs {
		if p, ok := old[c.ID]; ok && p.cfg == c {
			list = append(list, p)
			continue
		}
		if c.IP == "" {
			continue
		}
		dev := &tuya.Device{ID: c.DeviceID, Key: c.Key, IP: c.IP, Version: c.Version}
		if err := dev.Validate(); err != nil {
			errs = append(errs, fmt.Errorf("uttag %d (%s): %w", c.ID, c.Name, err))
			continue
		}
		list = append(list, &Plug{Num: c.ID, Name: c.Name, IP: c.IP, Version: c.Version, cfg: c, dev: dev})
	}
	r.list = list
	return errs
}

// Add registers a plug backed by any Device (used by tests).
func (r *Registry) Add(p *Plug) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.list = append(r.list, p)
}

// New creates a plug backed by dev.
// DeviceID is the Tuya device id.
func (p *Plug) DeviceID() string { return p.cfg.DeviceID }

func New(num int, name string, dev Device) *Plug { return &Plug{Num: num, Name: name, dev: dev} }

func (r *Registry) List() []*Plug {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return append([]*Plug{}, r.list...)
}

// Get finds a plug by number ("1") or name.
func (r *Registry) Get(idOrName string) (*Plug, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, p := range r.list {
		if strconv.Itoa(p.Num) == idOrName || p.Name == idOrName {
			return p, nil
		}
	}
	return nil, ErrNotFound
}

// ByID finds a plug by its number.
func (r *Registry) ByID(id int) (*Plug, error) { return r.Get(strconv.Itoa(id)) }

func (p *Plug) Status(ctx context.Context) (Status, error) {
	dps, err := p.dev.Status(ctx)
	if err != nil {
		return Status{}, err
	}
	return p.toStatus(dps), nil
}

func (p *Plug) SetOn(ctx context.Context, on bool) (Status, error) {
	dps, err := p.dev.Set(ctx, map[string]any{dpSwitch: on})
	if err != nil {
		return Status{}, err
	}
	return p.toStatus(dps), nil
}

func (p *Plug) Toggle(ctx context.Context) (Status, error) {
	s, err := p.Status(ctx)
	if err != nil {
		return Status{}, err
	}
	return p.SetOn(ctx, !s.On)
}

// Action is something that can be done to a plug.
type Action string

const (
	ActionOn     Action = "on"
	ActionOff    Action = "off"
	ActionToggle Action = "toggle"
)

func ParseAction(s string) (Action, error) {
	switch a := Action(s); a {
	case ActionOn, ActionOff, ActionToggle:
		return a, nil
	}
	return "", fmt.Errorf("ogiltig action %q (on, off eller toggle)", s)
}

func (p *Plug) Do(ctx context.Context, a Action) (Status, error) {
	switch a {
	case ActionOn:
		return p.SetOn(ctx, true)
	case ActionOff:
		return p.SetOn(ctx, false)
	case ActionToggle:
		return p.Toggle(ctx)
	}
	return Status{}, fmt.Errorf("ogiltig action %q", a)
}

func (p *Plug) toStatus(dps map[string]any) Status {
	s := Status{ID: p.Num, Name: p.Name, DPS: dps}
	s.On, _ = dps[dpSwitch].(bool)
	s.PowerW = scaled(dps, dpPower, 10)
	s.VoltageV = scaled(dps, dpVoltage, 10)
	s.CurrentMA = scaled(dps, dpCurrent, 1)
	return s
}

func scaled(dps map[string]any, key string, div float64) *float64 {
	v, ok := dps[key].(float64)
	if !ok {
		return nil
	}
	v /= div
	return &v
}
