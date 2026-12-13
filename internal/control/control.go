// Package control runs actions on plugs and records them in the event log. It is shared by
// the HTTP handlers, schedules and timers so every switch ends up in the history.
package control

import (
	"context"
	"errors"
	"log"
	"sync"
	"time"

	"github.com/jonas/go_api/internal/auth"
	"github.com/jonas/go_api/internal/govee"
	"github.com/jonas/go_api/internal/plugs"
	"github.com/jonas/go_api/internal/store"
	"github.com/jonas/go_api/internal/tuyacloud"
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

// IRSender sends commands to IR devices through the Tuya cloud (the tuyacloud client).
type IRSender interface {
	SendCommands(ctx context.Context, deviceID string, cmds []tuyacloud.Command) error
}

// ErrNoIR is returned for IR devices when the Tuya cloud isn't configured.
var ErrNoIR = errors.New("IR-apparater kräver TUYA_ACCESS_ID/TUYA_ACCESS_SECRET")

// irGap is the pause between IR devices in a group, so the blaster sends one code at a time.
const irGap = 400 * time.Millisecond

// LightClient controls lights through the Govee cloud (the govee client).
type LightClient interface {
	Control(ctx context.Context, sku, device string, cap govee.Capability, value any) error
	State(ctx context.Context, sku, device string) (govee.State, error)
}

// lightTimeout is how long a light's command may take. The Govee cloud often takes 6–8 s to
// answer, longer than e.g. Alexa can wait: the command then finishes in the background.
const lightTimeout = 20 * time.Second

// alexaLightWait is how long Alexa waits for a light before answering. The command is still
// carried out (see lightTimeout); waiting longer only delays the answer, and Alexa gives up
// after about 8 s.
var alexaLightWait = 4 * time.Second // a var so tests can shorten it

// ErrNoLights is returned for lights when the Govee API key isn't configured.
var ErrNoLights = errors.New("lampor kräver GOVEE_API_KEY")

type Controller struct {
	Events EventStore
	Log    *log.Logger
	IR     IRSender    // nil: IR devices can't be switched
	Lights LightClient // nil: lights can't be switched
}

// LightSettings is what to set on a light; nil fields are left as they are. Color is "#rrggbb".
// Color and Kelvin exclude each other.
type LightSettings struct {
	On         *bool   `json:"on,omitempty"`
	Brightness *int    `json:"brightness,omitempty"`
	Color      *string `json:"color,omitempty"`
	Kelvin     *int    `json:"kelvin,omitempty"`
}

// SetLight applies settings to a light: switching on comes first, so the rest shows at once;
// switching off comes last, so a brightness or colour doesn't turn it on again.
func (c *Controller) SetLight(ctx context.Context, sku, device string, s LightSettings) error {
	if c.Lights == nil {
		return ErrNoLights
	}
	power := func(on bool) error {
		v := 0
		if on {
			v = 1
		}
		return c.Lights.Control(ctx, sku, device, govee.Capability{Type: govee.TypeOnOff, Instance: govee.InstPower}, v)
	}
	if s.On != nil && *s.On {
		if err := power(true); err != nil {
			return err
		}
	}
	if s.Brightness != nil {
		if err := c.Lights.Control(ctx, sku, device, govee.Capability{Type: govee.TypeRange, Instance: govee.InstBright}, *s.Brightness); err != nil {
			return err
		}
	}
	if s.Color != nil {
		rgb, err := govee.ParseRGB(*s.Color)
		if err != nil {
			return err
		}
		if err := c.Lights.Control(ctx, sku, device, govee.Capability{Type: govee.TypeColor, Instance: govee.InstColorRGB}, rgb); err != nil {
			return err
		}
	}
	if s.Kelvin != nil {
		if err := c.Lights.Control(ctx, sku, device, govee.Capability{Type: govee.TypeColor, Instance: govee.InstKelvin}, *s.Kelvin); err != nil {
			return err
		}
	}
	if s.On != nil && !*s.On {
		return power(false)
	}
	return nil
}

// LightState reads a light's state.
func (c *Controller) LightState(ctx context.Context, sku, device string) (govee.State, error) {
	if c.Lights == nil {
		return govee.State{}, ErrNoLights
	}
	return c.Lights.State(ctx, sku, device)
}

// KeyPower is the IR key for the power code (Tuya "switch"); other keys are option keys.
const KeyPower = "power"

// IRKeyCommand turns a key into a Tuya instruction: "power" is {"switch": on}, any other key
// (e.g. "menu", "ok", "mute", "hdmi1") is {"option": key}.
func IRKeyCommand(key string, on bool) tuyacloud.Command {
	switch key {
	case KeyPower:
		return tuyacloud.Command{Code: "switch", Value: on}
	default:
		return tuyacloud.Command{Code: "option", Value: key}
	}
}

// SwitchIR turns an IR device on or off. IR only sends the code: whether the device was
// already on isn't known, and many devices use the same power code for both.
func (c *Controller) SwitchIR(ctx context.Context, deviceID string, on bool) error {
	return c.SendIR(ctx, deviceID, IRKeyCommand(KeyPower, on))
}

// SendIR sends one standard instruction to an IR device, e.g. {"code":"volume_control","value":1}.
func (c *Controller) SendIR(ctx context.Context, deviceID string, cmd tuyacloud.Command) error {
	if c.IR == nil {
		return ErrNoIR
	}
	return c.IR.SendCommands(ctx, deviceID, []tuyacloud.Command{cmd})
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

// Result is the outcome for one plug or IR device in a group action.
type Result struct {
	ID    int      `json:"id"`
	Name  string   `json:"name"`
	IR    bool     `json:"ir,omitempty"`    // an IR device: ID is an IR device id, and On is never known
	Light bool     `json:"light,omitempty"` // a light: ID is a light id
	Keys  []string `json:"keys,omitempty"`  // IR: the keys that were pressed, in order
	OK    bool     `json:"ok"`
	On    *bool    `json:"on,omitempty"`
	Error string   `json:"error,omitempty"`
	// Pending is set for a light whose command was sent but not yet confirmed by the Govee
	// cloud when the caller stopped waiting. It counts as OK; a late failure is logged.
	Pending bool `json:"pending,omitempty"`
	// OfflineSince is when a plug stopped answering, if that's why it failed.
	OfflineSince *time.Time `json:"offline_since,omitempty"`
}

// Member is a plug, an IR device or a light in a group. For a plug, Plug is nil if it couldn't
// be loaded (e.g. no IP yet). For an IR device, IRDeviceID is set, ID is the IR device's id and
// IROn/IROff are the keys pressed, in order, when the group is switched on/off. For a light,
// LightDevice and LightSKU are set, ID is the light's id and LightOn is what to set when the
// group is switched on.
type Member struct {
	ID          int
	Name        string
	Plug        *plugs.Plug
	IRDeviceID  string
	IROn, IROff []string
	LightDevice string
	LightSKU    string
	LightOn     LightSettings
}

// IsIR reports whether the member is an IR device.
func (m Member) IsIR() bool { return m.IRDeviceID != "" }

// IsLight reports whether the member is a light.
func (m Member) IsLight() bool { return m.LightDevice != "" }

// Retryable reports whether a member that failed may be tried again later: plugs and lights,
// which are set to a state. IR keys aren't pressed again: they may not be idempotent.
func (m Member) Retryable() bool { return !m.IsIR() && (m.Plug != nil || m.IsLight()) }

// RunGroup performs the action on all members: plugs and lights in parallel, IR devices one at
// a time in order (one blaster sends one code at a time), all at once. Toggle is decided for
// the group as a whole: if any plug or light is on, all are switched off; otherwise all are
// switched on. Without that, a room with one lamp on and one off would just swap them. IR
// devices have no known state, so a group of only IR devices is switched on.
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
	var irIdx []int
	for i, m := range members {
		results[i] = Result{ID: m.ID, Name: m.Name, IR: m.IsIR(), Light: m.IsLight()}
		if m.IsIR() {
			irIdx = append(irIdx, i)
			continue
		}
		if m.IsLight() {
			wg.Add(1)
			go func() {
				defer wg.Done()
				on := a == plugs.ActionOn
				set := LightSettings{On: &on}
				if on {
					set.Brightness, set.Color, set.Kelvin = m.LightOn.Brightness, m.LightOn.Color, m.LightOn.Kelvin
				}
				// The command isn't cancelled with ctx: Govee would often have switched the
				// light anyway, and the caller would be told it failed.
				done := make(chan error, 1)
				go func() {
					lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lightTimeout)
					defer cancel()
					done <- c.SetLight(lctx, m.LightSKU, m.LightDevice, set)
				}()
				var gaveUp <-chan time.Time // Alexa answers sooner than her own deadline
				if o.Source == SourceAlexa {
					t := time.NewTimer(alexaLightWait)
					defer t.Stop()
					gaveUp = t.C
				}
				select {
				case err := <-done:
					if err != nil {
						results[i].Error = err.Error()
						return
					}
					results[i].OK, results[i].On = true, &on
				case <-ctx.Done():
				case <-gaveUp:
				}
				if !results[i].OK && results[i].Error == "" { // stopped waiting: it finishes in the background
					results[i].OK, results[i].On, results[i].Pending = true, &on, true
					go func() {
						if err := <-done; err != nil && c.Log != nil {
							c.Log.Printf(" Lampan %s: Govee svarade till slut med fel: %v", m.Name, err)
						}
					}()
				}
			}()
			continue
		}
		if m.Plug == nil {
			results[i].Error = "uttaget kan inte användas än – kontrollera ip och version"
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			s, err := c.Run(ctx, m.Plug, a, o)
			if err != nil {
				results[i].Error, results[i].OfflineSince = err.Error(), m.Plug.OfflineSince()
				return
			}
			results[i].OK, results[i].On = true, &s.On
		}()
	}
	if len(irIdx) > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			on := a == plugs.ActionOn
			sent := 0
			for _, i := range irIdx {
				keys := members[i].IROff
				if on {
					keys = members[i].IROn
				}
				results[i].OK = true // also when there's nothing to press for this device
				for _, key := range keys {
					if sent > 0 { // one code at a time through the blaster
						select {
						case <-ctx.Done():
						case <-time.After(irGap):
						}
					}
					sent++
					if err := c.SendIR(ctx, members[i].IRDeviceID, IRKeyCommand(key, on)); err != nil {
						results[i].OK, results[i].Error = false, key+": "+err.Error()
						break
					}
					results[i].Keys = append(results[i].Keys, key)
				}
			}
		}()
	}
	wg.Wait()
	return results
}

// statuses reads all plugs and lights in parallel; nil for those that couldn't be read.
func (c *Controller) statuses(ctx context.Context, members []Member) []*plugs.Status {
	out := make([]*plugs.Status, len(members))
	var wg sync.WaitGroup
	for i, m := range members {
		if m.IsLight() && c.Lights != nil {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if s, err := c.Lights.State(ctx, m.LightSKU, m.LightDevice); err == nil && s.On != nil {
					out[i] = &plugs.Status{On: *s.On}
				}
			}()
			continue
		}
		if m.Plug == nil { // also IR devices and lights without GOVEE_API_KEY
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
		out[i] = Result{ID: m.ID, Name: m.Name, IR: m.IsIR(), Light: m.IsLight()}
		switch {
		case m.IsIR():
			out[i].OK = true // nothing to read: IR devices have no state
		case m.IsLight() && c.Lights == nil:
			out[i].Error = ErrNoLights.Error()
		case m.IsLight() && st[i] == nil:
			out[i].Error = "svarar inte"
		case m.IsLight():
			out[i].OK, out[i].On = true, &st[i].On
		case m.Plug == nil:
			out[i].Error = "uttaget kan inte användas än – kontrollera ip och version"
		case st[i] == nil:
			out[i].Error, out[i].OfflineSince = "svarar inte", m.Plug.OfflineSince()
		default:
			out[i].OK, out[i].On = true, &st[i].On
		}
	}
	return out
}

// GroupStore is what GroupMembers needs from the store.
type GroupStore interface {
	ListPlugs(ctx context.Context) ([]store.Plug, error)
	ListIRDevices(ctx context.Context) ([]store.IRDevice, error)
	ListLights(ctx context.Context) ([]store.Light, error)
}

// GroupMembers returns the group's plugs, then its IR devices, then its lights, in order. Plug is nil for plugs
// that couldn't be loaded into the registry (e.g. no IP yet).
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
	if len(g.IR) > 0 {
		irs, err := st.ListIRDevices(ctx)
		if err != nil {
			return nil, err
		}
		byID := make(map[int]store.IRDevice, len(irs))
		for _, x := range irs {
			byID[x.ID] = x
		}
		for _, gi := range g.IR {
			if x, ok := byID[gi.ID]; ok {
				out = append(out, Member{ID: gi.ID, Name: x.Name, IRDeviceID: x.DeviceID, IROn: gi.On, IROff: gi.Off})
			}
		}
	}
	if len(g.Lights) > 0 {
		lights, err := st.ListLights(ctx)
		if err != nil {
			return nil, err
		}
		byID := make(map[int]store.Light, len(lights))
		for _, x := range lights {
			byID[x.ID] = x
		}
		for _, gl := range g.Lights {
			if x, ok := byID[gl.ID]; ok {
				out = append(out, Member{ID: gl.ID, Name: x.Name, LightDevice: x.Device, LightSKU: x.SKU,
					LightOn: LightSettings{Brightness: gl.Brightness, Color: gl.Color, Kelvin: gl.Kelvin}})
			}
		}
	}
	return out, nil
}
