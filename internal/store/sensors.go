package store

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"time"
)

// Sensor is a sensor from the Tuya app (e.g. a thermometer).
type Sensor struct {
	ID       int    `json:"id"`
	Name     string `json:"name"`
	AppName  string `json:"-"` // name in the Tuya app at the last sync ("" = unknown)
	DeviceID string `json:"device_id"`
	Category string `json:"category"`
	Product  string `json:"product"`
	Scales   string `json:"-"` // JSON: decimals per value code
}

func (s *Store) ListSensors(ctx context.Context) ([]Sensor, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, name, COALESCE(app_name, ''), device_id, category, product, scales
		FROM sensors ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Sensor{}
	for rows.Next() {
		var x Sensor
		if err := rows.Scan(&x.ID, &x.Name, &x.AppName, &x.DeviceID, &x.Category, &x.Product, &x.Scales); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// GetSensor finds a sensor by id ("1") or name.
func (s *Store) GetSensor(ctx context.Context, idOrName string) (Sensor, error) {
	all, err := s.ListSensors(ctx)
	if err != nil {
		return Sensor{}, err
	}
	for _, x := range all {
		if strconv.Itoa(x.ID) == idOrName || x.Name == idOrName {
			return x, nil
		}
	}
	return Sensor{}, ErrNotFound
}

// UpsertSensor works like UpsertPlug: x.AppName (or x.Name) is the name in the Tuya app, and
// an existing sensor follows it unless it was renamed via the API. An empty Scales never
// overwrites stored scales. ErrDuplicate means the name is taken (the rest is still saved).
func (s *Store) UpsertSensor(ctx context.Context, x Sensor) error {
	app := cmpOr(x.AppName, x.Name)
	const set = `category = ?, product = ?, scales = IF(? = '', scales, ?)`
	args := []any{x.Category, x.Product, x.Scales, x.Scales, x.DeviceID}
	res, err := s.DB.ExecContext(ctx, `UPDATE sensors SET
		  name     = IF(app_name IS NULL OR name = app_name, ?, name),
		  app_name = ?, `+set+` WHERE device_id = ?`, append([]any{x.Name, app}, args...)...)
	if isDuplicate(err) {
		_, err = s.DB.ExecContext(ctx, `UPDATE sensors SET `+set+` WHERE device_id = ?`, args...)
		if err == nil {
			return ErrDuplicate
		}
	}
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return nil
	}
	var exists int
	err = s.DB.QueryRowContext(ctx, "SELECT 1 FROM sensors WHERE device_id = ?", x.DeviceID).Scan(&exists)
	if err == nil {
		return nil // exists, nothing changed
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	_, err = s.DB.ExecContext(ctx, `INSERT INTO sensors (name, app_name, device_id, category, product, scales)
		VALUES (?, ?, ?, ?, ?, ?)`, x.Name, app, x.DeviceID, x.Category, x.Product, cmpOr(x.Scales, "{}"))
	if isDuplicate(err) {
		return ErrDuplicate
	}
	return err
}

// RenameSensor sets a name via the API; it is then kept even if the app name changes.
func (s *Store) RenameSensor(ctx context.Context, id int, name string) error {
	res, err := s.DB.ExecContext(ctx, "UPDATE sensors SET name = ? WHERE id = ?", name, id)
	if isDuplicate(err) {
		return ErrDuplicate
	}
	if err != nil {
		return err
	}
	return mustExist(ctx, s.DB, res, "SELECT 1 FROM sensors WHERE id = ?", id)
}

// ---------- sensor readings ----------

type SensorReading struct {
	SensorID     int       `json:"-"`
	Online       bool      `json:"online"`
	TemperatureC *float64  `json:"temperature_c,omitempty"`
	HumidityPct  *float64  `json:"humidity_pct,omitempty"`
	Battery      *string   `json:"battery,omitempty"`
	CreatedAt    time.Time `json:"time"` // when the API read it from the cloud
}

func (s *Store) InsertSensorReading(ctx context.Context, r SensorReading) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO sensor_readings
		(sensor_id, online, temperature_c, humidity_pct, battery, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		r.SensorID, r.Online, r.TemperatureC, r.HumidityPct, r.Battery, time.Now().UTC())
	return err
}

const readingCols = "sensor_id, online, temperature_c, humidity_pct, battery, created_at"

func scanReadings(rows *sql.Rows) ([]SensorReading, error) {
	defer rows.Close()
	out := []SensorReading{}
	for rows.Next() {
		var r SensorReading
		if err := rows.Scan(&r.SensorID, &r.Online, &r.TemperatureC, &r.HumidityPct, &r.Battery, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// LatestSensorReadings returns the newest reading of every sensor, by sensor id.
func (s *Store) LatestSensorReadings(ctx context.Context) (map[int]SensorReading, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+readingCols+` FROM sensor_readings
		WHERE id IN (SELECT MAX(id) FROM sensor_readings GROUP BY sensor_id)`)
	if err != nil {
		return nil, err
	}
	list, err := scanReadings(rows)
	if err != nil {
		return nil, err
	}
	out := make(map[int]SensorReading, len(list))
	for _, r := range list {
		out[r.SensorID] = r
	}
	return out, nil
}

func (s *Store) ListSensorReadings(ctx context.Context, sensorID int, since time.Time) ([]SensorReading, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+readingCols+` FROM sensor_readings
		WHERE sensor_id = ? AND created_at >= ? ORDER BY created_at`, sensorID, since.UTC())
	if err != nil {
		return nil, err
	}
	return scanReadings(rows)
}

// PruneSensorReadings deletes readings older than before, in batches.
func (s *Store) PruneSensorReadings(ctx context.Context, before time.Time) (int64, error) {
	var total int64
	for {
		res, err := s.DB.ExecContext(ctx, "DELETE FROM sensor_readings WHERE created_at < ? LIMIT 5000", before.UTC())
		if err != nil {
			return total, err
		}
		n, _ := res.RowsAffected()
		total += n
		if n < 5000 {
			return total, nil
		}
	}
}
