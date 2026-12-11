package jobs

import (
	"bytes"
	"context"
	"errors"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/jonas/go_api/internal/store"
	"github.com/jonas/go_api/internal/tuyacloud"
)

type memSensors struct {
	sensors  []store.Sensor
	readings []store.SensorReading
}

func (m *memSensors) ListSensors(context.Context) ([]store.Sensor, error) { return m.sensors, nil }
func (m *memSensors) InsertSensorReading(_ context.Context, r store.SensorReading) error {
	m.readings = append(m.readings, r)
	return nil
}
func (m *memSensors) PruneSensorReadings(context.Context, time.Time) (int64, error) { return 0, nil }

type sensorCloud struct {
	devs []tuyacloud.Device
	err  error
}

func (c *sensorCloud) Devices(context.Context, string) ([]tuyacloud.Device, error) {
	return c.devs, c.err
}

func TestSensorPoller(t *testing.T) {
	st := &memSensors{sensors: []store.Sensor{
		{ID: 1, DeviceID: "t1", Scales: `{"va_temperature":1}`},
		{ID: 2, DeviceID: "borttagen"},
	}}
	cloud := &sensorCloud{devs: []tuyacloud.Device{
		{ID: "t1", Online: true, Status: []tuyacloud.DP{
			{Code: "va_temperature", Value: 234.0}, {Code: "va_humidity", Value: 27.0}, {Code: "battery_state", Value: "high"}}},
		{ID: "plugg", Category: "cz"},
	}}
	var logs bytes.Buffer
	p := &SensorPoller{Store: st, Cloud: cloud, Log: log.New(&logs, "", 0)}

	p.Poll(context.Background())
	if len(st.readings) != 1 {
		t.Fatalf("readings = %+v", st.readings)
	}
	r := st.readings[0]
	if r.SensorID != 1 || !r.Online || *r.TemperatureC != 23.4 || *r.HumidityPct != 27 || *r.Battery != "high" {
		t.Fatalf("reading = %+v", r)
	}

	// Cloud down: logged once, and once when it works again.
	cloud.err = errors.New("timeout")
	p.Poll(context.Background())
	p.Poll(context.Background())
	cloud.err = nil
	p.Poll(context.Background())
	if n := strings.Count(logs.String(), "Tuya-molnet"); n != 1 || !strings.Contains(logs.String(), "Sensorerna läses igen") {
		t.Fatalf("logs = %q", logs.String())
	}
	if len(st.readings) != 2 {
		t.Fatalf("readings = %d, want 2", len(st.readings))
	}
}
