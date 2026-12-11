package jobs

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/jonas/go_api/internal/sensors"
	"github.com/jonas/go_api/internal/store"
	"github.com/jonas/go_api/internal/tuyacloud"
)

// SensorStore is what SensorPoller needs from the database.
type SensorStore interface {
	ListSensors(ctx context.Context) ([]store.Sensor, error)
	InsertSensorReading(ctx context.Context, r store.SensorReading) error
	PruneSensorReadings(ctx context.Context, before time.Time) (int64, error)
}

// SensorCloud lists the devices in the Tuya account, with the values they last reported.
type SensorCloud interface {
	Devices(ctx context.Context, anyDeviceID string) ([]tuyacloud.Device, error)
}

// SensorPoller saves a reading of every sensor. Battery sensors sleep and don't answer on the
// LAN, so the values come from the Tuya cloud – one request for all sensors.
type SensorPoller struct {
	Store     SensorStore
	Cloud     SensorCloud
	Hint      string // TUYA_DEVICE_ID
	Log       *log.Logger
	Retention time.Duration // 0 = keep forever

	mu      sync.Mutex // one poll at a time
	lastErr string     // logged only when it changes
}

func (p *SensorPoller) Poll(ctx context.Context) {
	p.mu.Lock()
	defer p.mu.Unlock()
	list, err := p.Store.ListSensors(ctx)
	if err != nil || len(list) == 0 {
		p.warn(err, "kunde inte läsa sensorer från databasen")
		return
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	devs, err := p.Cloud.Devices(cctx, p.Hint)
	cancel()
	if err != nil {
		p.warn(err, "kunde inte läsa sensorer från Tuya-molnet")
		return
	}
	byID := make(map[string]tuyacloud.Device, len(devs))
	for _, d := range devs {
		byID[d.ID] = d
	}
	for _, x := range list {
		d, ok := byID[x.DeviceID]
		if !ok {
			continue // removed from the app
		}
		r := sensors.Parse(d, sensors.DecodeScales(x.Scales))
		err := p.Store.InsertSensorReading(ctx, store.SensorReading{
			SensorID: x.ID, Online: r.Online, TemperatureC: r.TemperatureC,
			HumidityPct: r.HumidityPct, Battery: r.Battery,
		})
		if err != nil {
			p.warn(err, "kunde inte spara sensorvärde")
			return
		}
	}
	p.warn(nil, "")
}

func (p *SensorPoller) Prune(ctx context.Context) {
	if p.Retention <= 0 {
		return
	}
	if _, err := p.Store.PruneSensorReadings(ctx, time.Now().Add(-p.Retention)); err != nil {
		p.Log.Printf(" rensning av sensorhistorik: %v", err)
	}
}

func (p *SensorPoller) warn(err error, what string) {
	msg := ""
	if err != nil {
		msg = what + ": " + err.Error()
	}
	if msg == p.lastErr {
		return
	}
	if msg != "" {
		p.Log.Printf(" %s", msg)
	} else if p.lastErr != "" {
		p.Log.Printf(" Sensorerna läses igen")
	}
	p.lastErr = msg
}
