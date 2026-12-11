package sensors

import (
	"testing"

	"github.com/jonas/go_api/internal/tuyacloud"
)

func TestParse(t *testing.T) {
	d := tuyacloud.Device{Online: true, Status: []tuyacloud.DP{
		{Code: "va_temperature", Value: 234.0},
		{Code: "va_humidity", Value: 27.0},
		{Code: "battery_state", Value: "high"},
		{Code: "temp_unit_convert", Value: "c"},
	}}
	r := Parse(d, map[string]int{"va_temperature": 1, "va_humidity": 0})
	if !r.Online || *r.TemperatureC != 23.4 || *r.HumidityPct != 27 || *r.Battery != "high" {
		t.Fatalf("%+v", r)
	}

	// Other model: different codes, scale missing → default, battery in percent.
	d = tuyacloud.Device{Status: []tuyacloud.DP{
		{Code: "temp_current", Value: -55.0},
		{Code: "humidity_value", Value: 615.0},
		{Code: "battery_percentage", Value: 80.0},
	}}
	r = Parse(d, map[string]int{"humidity_value": 1})
	if r.Online || *r.TemperatureC != -5.5 || *r.HumidityPct != 61.5 || *r.Battery != "80%" {
		t.Fatalf("%+v", r)
	}

	// The app's unit setting doesn't change the reported value (always °C).
	d = tuyacloud.Device{Status: []tuyacloud.DP{{Code: "va_temperature", Value: 211.0}, {Code: "temp_unit_convert", Value: "f"}}}
	if r = Parse(d, nil); *r.TemperatureC != 21.1 || r.HumidityPct != nil {
		t.Fatalf("%+v", r)
	}
}

func TestScalesRoundTrip(t *testing.T) {
	m := DecodeScales(EncodeScales(map[string]int{"va_temperature": 1}))
	if m["va_temperature"] != 1 || len(DecodeScales("trasig")) != 0 || EncodeScales(nil) != "{}" {
		t.Fatal(m)
	}
}
