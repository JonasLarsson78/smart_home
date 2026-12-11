// Package sensors turns the values Tuya sensors (thermometers etc.) report to the cloud into
// temperature, humidity and battery level.
package sensors

import (
	"encoding/json"
	"fmt"
	"math"

	"github.com/jonas/go_api/internal/tuyacloud"
)

// Categories are the Tuya categories handled as sensors.
var Categories = map[string]bool{
	"wsdcg": true, // temperature and humidity sensor
}

// Codes used by different sensor models for the same value.
var (
	temperatureCodes = []string{"va_temperature", "temp_current"}
	humidityCodes    = []string{"va_humidity", "humidity_value"}
	batteryCodes     = []string{"battery_state", "battery_percentage", "va_battery"}
)

// DefaultScales are used for codes the device's specification didn't give a scale for.
var DefaultScales = map[string]int{"va_temperature": 1, "temp_current": 1}

// Reading is what a sensor reported most recently.
type Reading struct {
	Online       bool     `json:"online"`
	TemperatureC *float64 `json:"temperature_c,omitempty"`
	HumidityPct  *float64 `json:"humidity_pct,omitempty"`
	Battery      *string  `json:"battery,omitempty"` // "low"/"middle"/"high" or e.g. "80%"
}

// Parse reads the values from a cloud device. scales (code → number of decimals) comes from
// the device's specification; missing codes fall back to DefaultScales.
func Parse(d tuyacloud.Device, scales map[string]int) Reading {
	r := Reading{Online: d.Online}
	values := map[string]any{}
	for _, dp := range d.Status {
		values[dp.Code] = dp.Value
	}
	scale := func(code string) int {
		if s, ok := scales[code]; ok {
			return s
		}
		return DefaultScales[code]
	}
	number := func(codes []string) *float64 {
		for _, c := range codes {
			if v, ok := values[c].(float64); ok {
				v = math.Round(v/math.Pow10(scale(c))*10) / 10
				return &v
			}
		}
		return nil
	}
	// Always °C: temp_unit_convert only changes what the app shows.
	r.TemperatureC = number(temperatureCodes)
	r.HumidityPct = number(humidityCodes)
	for _, c := range batteryCodes {
		switch v := values[c].(type) {
		case string:
			r.Battery = &v
		case float64:
			b := fmt.Sprintf("%.0f%%", v/math.Pow10(scale(c)))
			r.Battery = &b
		}
		if r.Battery != nil {
			break
		}
	}
	return r
}

// EncodeScales and DecodeScales store scales as JSON in the database.
func EncodeScales(m map[string]int) string {
	if len(m) == 0 {
		return "{}"
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func DecodeScales(s string) map[string]int {
	m := map[string]int{}
	_ = json.Unmarshal([]byte(s), &m)
	return m
}
