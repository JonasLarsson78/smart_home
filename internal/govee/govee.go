// Package govee talks to the Govee cloud (developer API v1, openapi.api.govee.com): it lists
// the lights in the Govee Home account, reads their state and controls them. The API key is
// free and is applied for in the Govee Home app (Profile → Settings → Apply for API Key).
package govee

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"
)

// DefaultBaseURL is the Govee developer API.
const DefaultBaseURL = "https://openapi.api.govee.com/router/api/v1"

// Capability types and instances used here.
const (
	TypeOnOff    = "devices.capabilities.on_off"
	TypeRange    = "devices.capabilities.range"
	TypeColor    = "devices.capabilities.color_setting"
	TypeOnline   = "devices.capabilities.online"
	InstPower    = "powerSwitch"
	InstBright   = "brightness"
	InstColorRGB = "colorRgb"
	InstKelvin   = "colorTemperatureK"
	InstOnline   = "online"
)

// Capability names one thing a device can do, e.g. {TypeOnOff, InstPower}.
type Capability struct {
	Type     string `json:"type"`
	Instance string `json:"instance"`
}

// Device is a device in the Govee account. Device is its id (a MAC-like string) and SKU its
// model, e.g. "H6099"; both are needed to control it.
type Device struct {
	SKU          string       `json:"sku"`
	Device       string       `json:"device"`
	Name         string       `json:"deviceName"`
	Type         string       `json:"type"` // devices.types.light, ...
	Capabilities []Capability `json:"capabilities"`
}

// Has reports whether the device has a capability.
func (d Device) Has(typ, instance string) bool {
	for _, c := range d.Capabilities {
		if c.Type == typ && c.Instance == instance {
			return true
		}
	}
	return false
}

// State is what a light reports. Fields it didn't report are nil.
type State struct {
	Online     *bool   `json:"online,omitempty"`
	On         *bool   `json:"on,omitempty"`
	Brightness *int    `json:"brightness,omitempty"` // 1–100 %
	Color      *string `json:"color,omitempty"`      // "#rrggbb"; nil when it shows a colour temperature
	Kelvin     *int    `json:"kelvin,omitempty"`     // colour temperature; nil when it shows a colour
}

// Error is an error answer from Govee.
type Error struct {
	Status  int // HTTP status
	Code    int // Govee's code
	Message string
}

func (e *Error) Error() string {
	switch {
	case e.Status == http.StatusUnauthorized || e.Code == 401:
		return "Govee: ogiltig API-nyckel (GOVEE_API_KEY)"
	case e.Status == http.StatusTooManyRequests || e.Code == 429:
		return "Govee: för många anrop – vänta en stund"
	}
	return fmt.Sprintf("Govee: %s (%d)", e.Message, e.Code)
}

// StateTTL is how long a read state is reused. Govee allows about 10 000 calls a day per
// account, so a frontend that polls every few seconds must not reach Govee every time.
const StateTTL = 10 * time.Second

// httpTimeout caps one call to the Govee cloud, which often takes 6–8 s to answer.
const httpTimeout = 20 * time.Second

// Client calls the Govee cloud. It is safe for concurrent use.
type Client struct {
	Key     string
	BaseURL string       // "" = DefaultBaseURL
	HTTP    *http.Client // nil = a client with a 20 s timeout (the cloud often takes 6–8 s)

	mu    sync.Mutex
	cache map[string]cachedState // by device
}

type cachedState struct {
	at time.Time
	s  State
}

// New returns a client for an API key.
func New(key string) *Client {
	return &Client{Key: key, HTTP: &http.Client{Timeout: httpTimeout}}
}

// Devices lists the devices in the account.
func (c *Client) Devices(ctx context.Context) ([]Device, error) {
	var out struct {
		Code    int      `json:"code"`
		Message string   `json:"message"`
		Data    []Device `json:"data"`
	}
	if err := c.do(ctx, http.MethodGet, "/user/devices", nil, &out); err != nil {
		return nil, err
	}
	if out.Code != 200 {
		return nil, &Error{Status: http.StatusOK, Code: out.Code, Message: out.Message}
	}
	return out.Data, nil
}

// Control sets one capability, e.g. Control(ctx, sku, dev, Capability{TypeOnOff, InstPower}, 1).
func (c *Client) Control(ctx context.Context, sku, device string, cap Capability, value any) error {
	body := map[string]any{
		"requestId": requestID(),
		"payload": map[string]any{
			"sku": sku, "device": device,
			"capability": map[string]any{"type": cap.Type, "instance": cap.Instance, "value": value},
		},
	}
	var out struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}
	if err := c.do(ctx, http.MethodPost, "/device/control", body, &out); err != nil {
		return err
	}
	if out.Code != 200 {
		return &Error{Status: http.StatusOK, Code: out.Code, Message: out.Msg}
	}
	c.mu.Lock()
	delete(c.cache, device) // the next read shows the change
	c.mu.Unlock()
	return nil
}

// State reads a light's current state; a state read in the last StateTTL is reused.
func (c *Client) State(ctx context.Context, sku, device string) (State, error) {
	c.mu.Lock()
	hit, ok := c.cache[device]
	c.mu.Unlock()
	if ok && time.Since(hit.at) < StateTTL {
		return hit.s, nil
	}
	s, err := c.readState(ctx, sku, device)
	if err != nil {
		return s, err
	}
	c.mu.Lock()
	if c.cache == nil {
		c.cache = map[string]cachedState{}
	}
	c.cache[device] = cachedState{time.Now(), s}
	c.mu.Unlock()
	return s, nil
}

func (c *Client) readState(ctx context.Context, sku, device string) (State, error) {
	body := map[string]any{"requestId": requestID(), "payload": map[string]any{"sku": sku, "device": device}}
	var out struct {
		Code    int    `json:"code"`
		Msg     string `json:"msg"`
		Payload struct {
			Capabilities []struct {
				Capability
				State struct {
					Value json.RawMessage `json:"value"`
				} `json:"state"`
			} `json:"capabilities"`
		} `json:"payload"`
	}
	if err := c.do(ctx, http.MethodPost, "/device/state", body, &out); err != nil {
		return State{}, err
	}
	if out.Code != 200 {
		return State{}, &Error{Status: http.StatusOK, Code: out.Code, Message: out.Msg}
	}
	var s State
	var rgb, kelvin *int
	for _, cp := range out.Payload.Capabilities {
		v := cp.State.Value
		switch cp.Instance {
		case InstOnline:
			var b bool
			if json.Unmarshal(v, &b) == nil {
				s.Online = &b
			}
		case InstPower:
			if n, ok := intValue(v); ok {
				on := n == 1
				s.On = &on
			}
		case InstBright:
			if n, ok := intValue(v); ok {
				s.Brightness = &n
			}
		case InstColorRGB:
			if n, ok := intValue(v); ok {
				rgb = &n
			}
		case InstKelvin:
			if n, ok := intValue(v); ok {
				kelvin = &n
			}
		}
	}
	// Govee reports the last colour and colour temperature both; only one of them is shown.
	// A colour temperature of 0 or a colour of 0 means "not in use".
	switch {
	case kelvin != nil && *kelvin > 0:
		s.Kelvin = kelvin
	case rgb != nil:
		hex := FormatRGB(*rgb)
		s.Color = &hex
	}
	return s, nil
}

// intValue reads a number; "" (not reported) gives false.
func intValue(v json.RawMessage) (int, bool) {
	var f float64
	if err := json.Unmarshal(v, &f); err != nil {
		return 0, false
	}
	return int(f), true
}

// FormatRGB turns 0xff8800 into "#ff8800".
func FormatRGB(n int) string { return fmt.Sprintf("#%06x", n&0xffffff) }

// ParseRGB turns "#ff8800" or "#f80" into 0xff8800.
func ParseRGB(s string) (int, error) {
	if len(s) > 0 && s[0] == '#' {
		s = s[1:]
	}
	if len(s) == 3 {
		s = string([]byte{s[0], s[0], s[1], s[1], s[2], s[2]})
	}
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != 3 {
		return 0, errors.New(`färgen ska vara en hexfärg, t.ex. "#ff8800"`)
	}
	return int(b[0])<<16 | int(b[1])<<8 | int(b[2]), nil
}

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	base := c.BaseURL
	if base == "" {
		base = DefaultBaseURL
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Govee-API-Key", c.Key)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: httpTimeout}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("Govee: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("Govee: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
			Msg     string `json:"msg"`
		}
		_ = json.Unmarshal(data, &e)
		msg := e.Message
		if msg == "" {
			msg = e.Msg
		}
		if msg == "" {
			msg = resp.Status
		}
		return &Error{Status: resp.StatusCode, Code: e.Code, Message: msg}
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("Govee: oväntat svar: %w", err)
	}
	return nil
}

func requestID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
