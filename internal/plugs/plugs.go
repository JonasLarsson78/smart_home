// Package plugs exposes the Tuya smart plugs stored in the database.
package plugs

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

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

// Connection settings for plugs: a short attempt, and two more if the plug doesn't answer
// (Wi-Fi plugs miss a connection now and then while they sleep or reconnect).
const (
	attemptTimeout = 3 * time.Second
	retries        = 2
	// quickTimeout is all a plug gets that the Tuya cloud says is offline: one attempt, in
	// case it just came back, instead of waiting through the retries.
	quickTimeout = 3 * time.Second
)

// OfflineError is returned when a plug didn't answer, even after retrying.
type OfflineError struct {
	Since time.Time // when it stopped answering
	InApp bool      // the Tuya cloud says it's offline too: it's off the Wi-Fi
	Err   error
}

func (e *OfflineError) Error() string {
	since := e.Since.Local()
	when := since.Format("15:04")
	if since.Format("2006-01-02") != time.Now().Format("2006-01-02") {
		when = since.Format("2/1 15:04")
	}
	if e.InApp {
		return "uttaget är offline sedan " + when + ", även i Tuya-appen – kontrollera att det har ström och Wi-Fi"
	}
	return "uttaget svarar inte – offline sedan " + when + " (API:t försöker igen och letar efter det)"
}

func (e *OfflineError) Unwrap() error { return e.Err }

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

	mu           sync.Mutex
	offlineSince time.Time     // zero while it answers
	cloudOffline bool          // the Tuya cloud said it's offline at the last sync
	onOffline    func(p *Plug) // called (in a goroutine) when it stops answering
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

	// OnOffline is called (in a goroutine) when a plug stops answering, e.g. to start a sync
	// in case it got a new IP address. Set it before the first Set.
	OnOffline func(p *Plug)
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
		dev := &tuya.Device{ID: c.DeviceID, Key: c.Key, IP: c.IP, Version: c.Version,
			Timeout: attemptTimeout, Retries: retries}
		if err := dev.Validate(); err != nil {
			errs = append(errs, fmt.Errorf("uttag %d (%s): %w", c.ID, c.Name, err))
			continue
		}
		list = append(list, &Plug{Num: c.ID, Name: c.Name, IP: c.IP, Version: c.Version, cfg: c, dev: dev, onOffline: r.OnOffline})
	}
	r.list = list
	return errs
}

// SetCloudOnline records which plugs the Tuya cloud says are online (device id → online).
// Plugs missing from the map are left as they are.
func (r *Registry) SetCloudOnline(online map[string]bool) {
	for _, p := range r.List() {
		if on, ok := online[p.DeviceID()]; ok {
			p.mu.Lock()
			p.cloudOffline = !on
			p.mu.Unlock()
		}
	}
}

// Add registers a plug backed by any Device (used by tests).
func (r *Registry) Add(p *Plug) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if p.onOffline == nil {
		p.onOffline = r.OnOffline
	}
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
	ctx, cancel := p.limit(ctx)
	defer cancel()
	dps, err := p.dev.Status(ctx)
	if err = p.note(err); err != nil {
		return Status{}, err
	}
	return p.toStatus(dps), nil
}

func (p *Plug) SetOn(ctx context.Context, on bool) (Status, error) {
	ctx, cancel := p.limit(ctx)
	defer cancel()
	dps, err := p.dev.Set(ctx, map[string]any{dpSwitch: on})
	if err = p.note(err); err != nil {
		return Status{}, err
	}
	return p.toStatus(dps), nil
}

// OfflineSince reports when the plug stopped answering; nil while it answers (or hasn't been
// asked yet).
func (p *Plug) OfflineSince() *time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.offlineSince.IsZero() {
		return nil
	}
	t := p.offlineSince
	return &t
}

// OfflineInApp reports whether the Tuya cloud said at the last sync that the plug is offline,
// i.e. it's off the Wi-Fi rather than just not answering here.
func (p *Plug) OfflineInApp() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cloudOffline
}

// limit gives a plug that is offline in the Tuya app a single short attempt.
func (p *Plug) limit(ctx context.Context) (context.Context, context.CancelFunc) {
	if p.OfflineInApp() {
		return context.WithTimeout(ctx, quickTimeout)
	}
	return ctx, func() {}
}

// note keeps track of whether the plug answers. A plug that didn't answer gives an
// *OfflineError. A cancelled request (the caller gave up) says nothing about the plug.
func (p *Plug) note(err error) error {
	if errors.Is(err, context.Canceled) {
		return err
	}
	unreachable := errors.Is(err, tuya.ErrUnreachable)
	if err != nil && !unreachable {
		return err // it answered, but something else went wrong (key, version ...)
	}
	p.mu.Lock()
	wentOffline := unreachable && p.offlineSince.IsZero()
	switch {
	case err == nil:
		p.offlineSince, p.cloudOffline = time.Time{}, false // it's back, whatever the cloud said
	case wentOffline:
		p.offlineSince = time.Now()
	}
	since, inApp, hook := p.offlineSince, p.cloudOffline, p.onOffline
	p.mu.Unlock()
	if err == nil {
		return nil
	}
	if wentOffline && hook != nil {
		go hook(p)
	}
	return &OfflineError{Since: since, InApp: inApp, Err: err}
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
