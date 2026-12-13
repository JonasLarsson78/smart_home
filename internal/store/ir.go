package store

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
)

// IRDevice is a device controlled through an IR blaster (a TV, soundbar, Apple TV ...), as
// added under the blaster in the Tuya / Smart Life app.
type IRDevice struct {
	ID       int    `json:"id"`
	Name     string `json:"name"`
	AppName  string `json:"-"` // name in the Tuya app at the last sync ("" = unknown)
	DeviceID string `json:"device_id"`
	Category string `json:"category"` // infrared_tv, infrared_box, ...
	Product  string `json:"product"`
}

func (s *Store) ListIRDevices(ctx context.Context) ([]IRDevice, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, name, COALESCE(app_name, ''), device_id, category, product
		FROM ir_devices ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []IRDevice{}
	for rows.Next() {
		var x IRDevice
		if err := rows.Scan(&x.ID, &x.Name, &x.AppName, &x.DeviceID, &x.Category, &x.Product); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// GetIRDevice finds an IR device by id ("1") or name.
func (s *Store) GetIRDevice(ctx context.Context, idOrName string) (IRDevice, error) {
	all, err := s.ListIRDevices(ctx)
	if err != nil {
		return IRDevice{}, err
	}
	for _, x := range all {
		if strconv.Itoa(x.ID) == idOrName || x.Name == idOrName {
			return x, nil
		}
	}
	return IRDevice{}, ErrNotFound
}

// UpsertIRDevice works like UpsertSensor: x.AppName (or x.Name) is the name in the Tuya app,
// and an existing device follows it unless it was renamed via the API. ErrDuplicate means
// the name is taken (the rest is still saved).
func (s *Store) UpsertIRDevice(ctx context.Context, x IRDevice) error {
	app := cmpOr(x.AppName, x.Name)
	const set = `category = ?, product = ?`
	args := []any{x.Category, x.Product, x.DeviceID}
	res, err := s.DB.ExecContext(ctx, `UPDATE ir_devices SET
		  name     = IF(app_name IS NULL OR name = app_name, ?, name),
		  app_name = ?, `+set+` WHERE device_id = ?`, append([]any{x.Name, app}, args...)...)
	if isDuplicate(err) {
		_, err = s.DB.ExecContext(ctx, `UPDATE ir_devices SET `+set+` WHERE device_id = ?`, args...)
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
	err = s.DB.QueryRowContext(ctx, "SELECT 1 FROM ir_devices WHERE device_id = ?", x.DeviceID).Scan(&exists)
	if err == nil {
		return nil // exists, nothing changed
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	_, err = s.DB.ExecContext(ctx, `INSERT INTO ir_devices (name, app_name, device_id, category, product)
		VALUES (?, ?, ?, ?, ?)`, x.Name, app, x.DeviceID, x.Category, x.Product)
	if isDuplicate(err) {
		return ErrDuplicate
	}
	return err
}

// RenameIRDevice sets a name via the API; it is then kept even if the app name changes.
func (s *Store) RenameIRDevice(ctx context.Context, id int, name string) error {
	res, err := s.DB.ExecContext(ctx, "UPDATE ir_devices SET name = ? WHERE id = ?", name, id)
	if isDuplicate(err) {
		return ErrDuplicate
	}
	if err != nil {
		return err
	}
	return mustExist(ctx, s.DB, res, "SELECT 1 FROM ir_devices WHERE id = ?", id)
}
