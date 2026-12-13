package handlers

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/jonas/go_api/internal/control"
	"github.com/jonas/go_api/internal/store"
	"github.com/jonas/go_api/internal/tuyacloud"
)

// irTimeout limits one command through the Tuya cloud.
const irTimeout = 10 * time.Second

// IRDevices handles GET /ir: the IR devices (TV, soundbar ...) added under an IR blaster in
// the app. They are fetched by the sync, like plugs and sensors.
func (h Plugs) IRDevices(w http.ResponseWriter, r *http.Request) {
	list, err := h.Store.ListIRDevices(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// GetIRDevice handles GET /ir/{iid}.
func (h Plugs) GetIRDevice(w http.ResponseWriter, r *http.Request) {
	if x, ok := h.irDevice(w, r); ok {
		writeJSON(w, http.StatusOK, x)
	}
}

// UpdateIRDevice handles PATCH /ir/{iid} {"name":"..."}. A name set here is kept even if the
// device is renamed in the app.
func (h Plugs) UpdateIRDevice(w http.ResponseWriter, r *http.Request) {
	x, ok := h.irDevice(w, r)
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
	if err := h.Store.RenameIRDevice(r.Context(), x.ID, name); err != nil {
		if errors.Is(err, store.ErrDuplicate) {
			writeError(w, http.StatusConflict, errors.New("det finns redan en IR-apparat med det namnet"))
			return
		}
		writeStoreError(w, err, "IR-apparaten")
		return
	}
	x.Name = name
	writeJSON(w, http.StatusOK, x)
}

// IROn and IROff handle POST /ir/{iid}/on|off. IR only sends the power code: the API can't
// know whether the device was already on.
func (h Plugs) IROn(w http.ResponseWriter, r *http.Request)  { h.irSwitch(w, r, true) }
func (h Plugs) IROff(w http.ResponseWriter, r *http.Request) { h.irSwitch(w, r, false) }

func (h Plugs) irSwitch(w http.ResponseWriter, r *http.Request, on bool) {
	x, ok := h.irDevice(w, r)
	if !ok {
		return
	}
	action := "off"
	if on {
		action = "on"
	}
	h.irSend(w, r, x, action, func(ctx context.Context) error { return h.Control.SwitchIR(ctx, x.DeviceID, on) })
}

// IRKey handles POST /ir/{iid}/keys/{key}: presses one key, e.g. "menu", "ok", "mute" or
// "hdmi1" (the device's option keys), or "power".
func (h Plugs) IRKey(w http.ResponseWriter, r *http.Request) {
	x, ok := h.irDevice(w, r)
	if !ok {
		return
	}
	keys, err := irKeys(r.PathValue("key"))
	if err != nil || len(keys) != 1 {
		writeError(w, http.StatusBadRequest, errors.New(`ogiltig knapp – t.ex. "power", "menu", "ok" eller "mute"`))
		return
	}
	cmd := control.IRKeyCommand(keys[0], true)
	h.irSend(w, r, x, keys[0], func(ctx context.Context) error { return h.Control.SendIR(ctx, x.DeviceID, cmd) })
}

// IRCommand handles POST /ir/{iid}/command {"code":"volume_control","value":1}: any of the
// device's standard instructions (Tuya: switch, volume_control, channel_control, direction ...).
func (h Plugs) IRCommand(w http.ResponseWriter, r *http.Request) {
	x, ok := h.irDevice(w, r)
	if !ok {
		return
	}
	var cmd tuyacloud.Command
	if !decode(w, r, &cmd) {
		return
	}
	if cmd.Code == "" || cmd.Value == nil {
		writeError(w, http.StatusBadRequest, errors.New(`code och value krävs, t.ex. {"code":"volume_control","value":1}`))
		return
	}
	h.irSend(w, r, x, cmd.Code, func(ctx context.Context) error { return h.Control.SendIR(ctx, x.DeviceID, cmd) })
}

func (h Plugs) irSend(w http.ResponseWriter, r *http.Request, x store.IRDevice, what string, send func(context.Context) error) {
	ctx, cancel := context.WithTimeout(r.Context(), irTimeout)
	defer cancel()
	if err := send(ctx); err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, control.ErrNoIR) {
			status = http.StatusServiceUnavailable
		}
		writeError(w, status, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": x.ID, "name": x.Name, "sent": what})
}

func (h Plugs) irDevice(w http.ResponseWriter, r *http.Request) (store.IRDevice, bool) {
	x, err := h.Store.GetIRDevice(r.Context(), r.PathValue("iid"))
	if err != nil {
		writeStoreError(w, err, "IR-apparaten")
		return store.IRDevice{}, false
	}
	return x, true
}
