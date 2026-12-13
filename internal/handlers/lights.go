package handlers

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jonas/go_api/internal/control"
	"github.com/jonas/go_api/internal/govee"
	"github.com/jonas/go_api/internal/store"
)

// lightTimeout limits one call through the Govee cloud.
const lightTimeout = 10 * time.Second

// lightItem is a light with its current state; the state fields are null if it couldn't be read.
type lightItem struct {
	store.Light
	Online     *bool   `json:"online"`
	On         *bool   `json:"on"`
	Brightness *int    `json:"brightness"`
	Color      *string `json:"color"`
	Kelvin     *int    `json:"kelvin"`
	Error      string  `json:"error,omitempty"`
}

func (h Plugs) lightItem(ctx context.Context, x store.Light) lightItem {
	it := lightItem{Light: x}
	s, err := h.Control.LightState(ctx, x.SKU, x.Device)
	if err != nil {
		it.Error = err.Error()
		return it
	}
	it.Online, it.On, it.Brightness, it.Color, it.Kelvin = s.Online, s.On, s.Brightness, s.Color, s.Kelvin
	return it
}

// Lights handles GET /lights: the lights from the Govee app, with their state (read in parallel).
func (h Plugs) Lights(w http.ResponseWriter, r *http.Request) {
	list, err := h.Store.ListLights(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), lightTimeout)
	defer cancel()
	out := make([]lightItem, len(list))
	var wg sync.WaitGroup
	for i, x := range list {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out[i] = h.lightItem(ctx, x)
		}()
	}
	wg.Wait()
	writeJSON(w, http.StatusOK, out)
}

// GetLight handles GET /lights/{lid}.
func (h Plugs) GetLight(w http.ResponseWriter, r *http.Request) {
	x, ok := h.light(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), lightTimeout)
	defer cancel()
	writeJSON(w, http.StatusOK, h.lightItem(ctx, x))
}

// UpdateLight handles PATCH /lights/{lid} {"name":"..."}. A name set here is kept even if the
// light is renamed in the Govee app.
func (h Plugs) UpdateLight(w http.ResponseWriter, r *http.Request) {
	x, ok := h.light(w, r)
	if !ok {
		return
	}
	var req struct {
		Name *string `json:"name"`
	}
	if !decode(w, r, &req) {
		return
	}
	if req.Name == nil {
		writeError(w, http.StatusBadRequest, errors.New("name saknas"))
		return
	}
	name, ok := validName(w, *req.Name)
	if !ok {
		return
	}
	if err := h.Store.RenameLight(r.Context(), x.ID, name); err != nil {
		if errors.Is(err, store.ErrDuplicate) {
			writeError(w, http.StatusConflict, errors.New("det finns redan en lampa med det namnet"))
			return
		}
		writeStoreError(w, err, "lampan")
		return
	}
	x.Name = name
	writeJSON(w, http.StatusOK, x)
}

// LightOn, LightOff and LightToggle handle POST /lights/{lid}/on|off|toggle.
func (h Plugs) LightOn(w http.ResponseWriter, r *http.Request)  { h.lightPower(w, r, "on") }
func (h Plugs) LightOff(w http.ResponseWriter, r *http.Request) { h.lightPower(w, r, "off") }
func (h Plugs) LightToggle(w http.ResponseWriter, r *http.Request) {
	h.lightPower(w, r, "toggle")
}

func (h Plugs) lightPower(w http.ResponseWriter, r *http.Request, action string) {
	x, ok := h.light(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), lightTimeout)
	defer cancel()
	on := action == "on"
	if action == "toggle" {
		s, err := h.Control.LightState(ctx, x.SKU, x.Device)
		if err != nil {
			writeLightError(w, err)
			return
		}
		on = s.On == nil || !*s.On
	}
	h.setLight(ctx, w, x, control.LightSettings{On: &on})
}

// SetLight handles POST /lights/{lid}/set
// {"on":true,"brightness":40,"color":"#ff8800"} or {"kelvin":2700}: any of the fields.
func (h Plugs) SetLight(w http.ResponseWriter, r *http.Request) {
	x, ok := h.light(w, r)
	if !ok {
		return
	}
	var set control.LightSettings
	if !decode(w, r, &set) {
		return
	}
	if err := validLightSettings(&set); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if set.On == nil && set.Brightness == nil && set.Color == nil && set.Kelvin == nil {
		writeError(w, http.StatusBadRequest, errors.New(`ange minst ett av on, brightness, color och kelvin, t.ex. {"brightness":40}`))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), lightTimeout)
	defer cancel()
	h.setLight(ctx, w, x, set)
}

func (h Plugs) setLight(ctx context.Context, w http.ResponseWriter, x store.Light, set control.LightSettings) {
	if err := h.Control.SetLight(ctx, x.SKU, x.Device, set); err != nil {
		writeLightError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": x.ID, "name": x.Name, "set": set})
}

func writeLightError(w http.ResponseWriter, err error) {
	status := http.StatusBadGateway
	if errors.Is(err, control.ErrNoLights) {
		status = http.StatusServiceUnavailable
	}
	writeError(w, status, err)
}

// SyncLightsNow handles POST /lights/sync: fetches the lights from the Govee account now
// (otherwise done in the background every 10 minutes).
func (h Plugs) SyncLightsNow(w http.ResponseWriter, r *http.Request) {
	if h.SyncLights == nil {
		writeError(w, http.StatusServiceUnavailable, control.ErrNoLights)
		return
	}
	rep, err := h.SyncLights(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

// Limits for light settings. Kelvin is what most Govee lights accept; a light may allow less.
const (
	minKelvin = 2000
	maxKelvin = 9000
)

// validLightSettings checks the ranges and normalises the colour to "#rrggbb".
func validLightSettings(s *control.LightSettings) error {
	if s.Brightness != nil && (*s.Brightness < 1 || *s.Brightness > 100) {
		return errors.New("brightness ska vara 1–100")
	}
	if s.Kelvin != nil && (*s.Kelvin < minKelvin || *s.Kelvin > maxKelvin) {
		return fmt.Errorf("kelvin ska vara %d–%d", minKelvin, maxKelvin)
	}
	if s.Color != nil && s.Kelvin != nil {
		return errors.New("ange color eller kelvin, inte båda")
	}
	if s.Color != nil {
		rgb, err := govee.ParseRGB(strings.TrimSpace(*s.Color))
		if err != nil {
			return errors.New(`color ska vara en hexfärg, t.ex. "#ff8800"`)
		}
		c := govee.FormatRGB(rgb)
		s.Color = &c
	}
	return nil
}

func (h Plugs) light(w http.ResponseWriter, r *http.Request) (store.Light, bool) {
	x, err := h.Store.GetLight(r.Context(), r.PathValue("lid"))
	if err != nil {
		writeStoreError(w, err, "lampan")
		return store.Light{}, false
	}
	return x, true
}
