package handlers

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/jonas/go_api/internal/store"
)

func TestSensorDailyStats(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Stockholm")
	f := func(v float64) *float64 { return &v }
	at := func(day, hour int) time.Time { return time.Date(2026, 12, day, hour, 0, 0, 0, loc).UTC() }
	list := []store.SensorReading{
		{CreatedAt: at(9, 8), TemperatureC: f(20.0), HumidityPct: f(30)},
		{CreatedAt: at(9, 14), TemperatureC: f(23.5), HumidityPct: f(26)},
		{CreatedAt: at(9, 23), TemperatureC: f(21.0)},
		{CreatedAt: at(11, 0), Online: false}, // offline: no values
	}
	from := time.Date(2026, 12, 9, 0, 0, 0, 0, loc)
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, loc)
	days := SensorDailyStats(list, from, now, loc)
	b, _ := json.Marshal(days)
	want := `[{"date":"2026-12-09","readings":3,"temperature_c":{"min":20,"max":23.5,"avg":21.5},"humidity_pct":{"min":26,"max":30,"avg":28}},` +
		`{"date":"2026-12-10","readings":0},{"date":"2026-12-11","readings":1}]`
	if string(b) != want {
		t.Fatalf("got  %s\nwant %s", b, want)
	}
}
