package handlers

import (
	"errors"
	"math"
	"net/http"
	"time"

	"github.com/jonas/go_api/internal/store"
)

// sensorResponse is a sensor with its latest reading.
type sensorResponse struct {
	store.Sensor
	*store.SensorReading
}

// Sensors handles GET /sensors: every sensor with its latest reading.
func (h Plugs) Sensors(w http.ResponseWriter, r *http.Request) {
	list, err := h.Store.ListSensors(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	latest, err := h.Store.LatestSensorReadings(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	out := make([]sensorResponse, len(list))
	for i, x := range list {
		out[i] = sensorResponse{Sensor: x}
		if rd, ok := latest[x.ID]; ok {
			out[i].SensorReading = &rd
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// GetSensor handles GET /sensors/{sid}.
func (h Plugs) GetSensor(w http.ResponseWriter, r *http.Request) {
	x, ok := h.sensor(w, r)
	if !ok {
		return
	}
	latest, err := h.Store.LatestSensorReadings(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	resp := sensorResponse{Sensor: x}
	if rd, ok := latest[x.ID]; ok {
		resp.SensorReading = &rd
	}
	writeJSON(w, http.StatusOK, resp)
}

// UpdateSensor handles PATCH /sensors/{sid} {"name":"..."}. A name set here is kept even if
// the sensor is renamed in the app.
func (h Plugs) UpdateSensor(w http.ResponseWriter, r *http.Request) {
	x, ok := h.sensor(w, r)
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
	if err := h.Store.RenameSensor(r.Context(), x.ID, name); err != nil {
		if errors.Is(err, store.ErrDuplicate) {
			writeError(w, http.StatusConflict, errors.New("det finns redan en sensor med det namnet"))
			return
		}
		writeStoreError(w, err, "sensorn")
		return
	}
	x.Name = name
	writeJSON(w, http.StatusOK, x)
}

// SensorHistory handles GET /sensors/{sid}/history?hours=24.
func (h Plugs) SensorHistory(w http.ResponseWriter, r *http.Request) {
	x, ok := h.sensor(w, r)
	if !ok {
		return
	}
	hours, ok := intParam(w, r, "hours", 24, 1, 24*90)
	if !ok {
		return
	}
	list, err := h.Store.ListSensorReadings(r.Context(), x.ID, time.Now().Add(-time.Duration(hours)*time.Hour))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sensor_id": x.ID, "readings": list})
}

// SensorStats handles GET /sensors/{sid}/stats?days=7: lowest, highest and average per day.
func (h Plugs) SensorStats(w http.ResponseWriter, r *http.Request) {
	x, ok := h.sensor(w, r)
	if !ok {
		return
	}
	days, ok := intParam(w, r, "days", 7, 1, 365)
	if !ok {
		return
	}
	now := time.Now().In(h.loc())
	from := time.Date(now.Year(), now.Month(), now.Day()-days+1, 0, 0, 0, 0, h.loc())
	list, err := h.Store.ListSensorReadings(r.Context(), x.ID, from)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sensor_id": x.ID, "days": SensorDailyStats(list, from, now, h.loc())})
}

func (h Plugs) sensor(w http.ResponseWriter, r *http.Request) (store.Sensor, bool) {
	x, err := h.Store.GetSensor(r.Context(), r.PathValue("sid"))
	if err != nil {
		writeStoreError(w, err, "sensorn")
		return store.Sensor{}, false
	}
	return x, true
}

// MinMaxAvg summarises one value over a day; nil when there were no readings.
type MinMaxAvg struct {
	Min float64 `json:"min"`
	Max float64 `json:"max"`
	Avg float64 `json:"avg"`
}

type SensorDay struct {
	Date        string     `json:"date"`
	Readings    int        `json:"readings"`
	Temperature *MinMaxAvg `json:"temperature_c,omitempty"`
	Humidity    *MinMaxAvg `json:"humidity_pct,omitempty"`
}

// SensorDailyStats groups readings by local date, from the day of `from` to the day of `now`.
func SensorDailyStats(list []store.SensorReading, from, now time.Time, loc *time.Location) []SensorDay {
	type acc struct {
		n          int
		temp, humi []float64
	}
	byDay := map[string]*acc{}
	for _, rd := range list {
		day := rd.CreatedAt.In(loc).Format("2006-01-02")
		a := byDay[day]
		if a == nil {
			a = &acc{}
			byDay[day] = a
		}
		a.n++
		if rd.TemperatureC != nil {
			a.temp = append(a.temp, *rd.TemperatureC)
		}
		if rd.HumidityPct != nil {
			a.humi = append(a.humi, *rd.HumidityPct)
		}
	}
	out := []SensorDay{}
	for d := from.In(loc); !d.After(now); d = d.AddDate(0, 0, 1) {
		day := SensorDay{Date: d.Format("2006-01-02")}
		if a := byDay[day.Date]; a != nil {
			day.Readings, day.Temperature, day.Humidity = a.n, summarise(a.temp), summarise(a.humi)
		}
		out = append(out, day)
	}
	return out
}

func summarise(v []float64) *MinMaxAvg {
	if len(v) == 0 {
		return nil
	}
	m := MinMaxAvg{Min: v[0], Max: v[0]}
	sum := 0.0
	for _, x := range v {
		m.Min, m.Max, sum = math.Min(m.Min, x), math.Max(m.Max, x), sum+x
	}
	m.Avg = math.Round(sum/float64(len(v))*10) / 10
	return &m
}
