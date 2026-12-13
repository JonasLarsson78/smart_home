package govee

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestClient(t *testing.T) {
	var stateCalls atomic.Int32
	var lastControl map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Govee-API-Key") != "k" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"code":401,"message":"Invalid API Key"}`)
			return
		}
		switch r.URL.Path {
		case "/user/devices":
			_, _ = io.WriteString(w, `{"code":200,"message":"success","data":[{"sku":"H6099","device":"AA:BB",
				"deviceName":"TV Backlight","type":"devices.types.light",
				"capabilities":[{"type":"devices.capabilities.on_off","instance":"powerSwitch"}]}]}`)
		case "/device/state":
			stateCalls.Add(1)
			_, _ = io.WriteString(w, `{"code":200,"msg":"success","payload":{"capabilities":[
				{"type":"devices.capabilities.online","instance":"online","state":{"value":true}},
				{"type":"devices.capabilities.on_off","instance":"powerSwitch","state":{"value":1}},
				{"type":"devices.capabilities.range","instance":"brightness","state":{"value":60}},
				{"type":"devices.capabilities.color_setting","instance":"colorRgb","state":{"value":0}},
				{"type":"devices.capabilities.color_setting","instance":"colorTemperatureK","state":{"value":3700}},
				{"type":"devices.capabilities.dynamic_scene","instance":"lightScene","state":{"value":""}}]}}`)
		case "/device/control":
			_ = json.NewDecoder(r.Body).Decode(&lastControl)
			_, _ = io.WriteString(w, `{"code":200,"msg":"success"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := &Client{Key: "k", BaseURL: srv.URL}
	ctx := context.Background()

	devs, err := c.Devices(ctx)
	if err != nil || len(devs) != 1 || devs[0].Name != "TV Backlight" || !devs[0].Has(TypeOnOff, InstPower) {
		t.Fatalf("Devices = %+v, %v", devs, err)
	}

	s, err := c.State(ctx, "H6099", "AA:BB")
	if err != nil || !*s.Online || !*s.On || *s.Brightness != 60 || s.Kelvin == nil || *s.Kelvin != 3700 || s.Color != nil {
		t.Fatalf("State = %+v, %v", s, err)
	}
	if _, err := c.State(ctx, "H6099", "AA:BB"); err != nil || stateCalls.Load() != 1 {
		t.Fatalf("second State should be cached: %d calls, %v", stateCalls.Load(), err)
	}

	if err := c.Control(ctx, "H6099", "AA:BB", Capability{TypeOnOff, InstPower}, 0); err != nil {
		t.Fatal(err)
	}
	capab := lastControl["payload"].(map[string]any)["capability"].(map[string]any)
	if capab["instance"] != "powerSwitch" || capab["value"] != float64(0) {
		t.Fatalf("control body = %v", lastControl)
	}
	if _, _ = c.State(ctx, "H6099", "AA:BB"); stateCalls.Load() != 2 {
		t.Fatal("Control should clear the cached state")
	}

	bad := &Client{Key: "wrong", BaseURL: srv.URL}
	_, err = bad.Devices(ctx)
	var ge *Error
	if !errors.As(err, &ge) || !strings.Contains(err.Error(), "API-nyckel") {
		t.Fatalf("bad key: %v", err)
	}
}

func TestRGB(t *testing.T) {
	for in, want := range map[string]int{"#ff8800": 0xff8800, "f80": 0xff8800, "#000000": 0} {
		if got, err := ParseRGB(in); err != nil || got != want {
			t.Errorf("ParseRGB(%q) = %x, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "#ff88", "#gg0000", "red"} {
		if _, err := ParseRGB(in); err == nil {
			t.Errorf("ParseRGB(%q) should fail", in)
		}
	}
	if FormatRGB(0xff8800) != "#ff8800" || FormatRGB(5) != "#000005" {
		t.Error("FormatRGB")
	}
}
