package store

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
)

// Light is a lamp from the Govee Home app (e.g. a light strip behind the TV), controlled
// through the Govee cloud.
type Light struct {
	ID      int    `json:"id"`
	Name    string `json:"name"`
	AppName string `json:"-"`      // name in the Govee app at the last sync ("" = unknown)
	Device  string `json:"device"` // Govee's device id
	SKU     string `json:"sku"`    // model, e.g. "H6099"
}

func (s *Store) ListLights(ctx context.Context) ([]Light, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, name, COALESCE(app_name, ''), device, sku FROM lights ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Light{}
	for rows.Next() {
		var x Light
		if err := rows.Scan(&x.ID, &x.Name, &x.AppName, &x.Device, &x.SKU); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// GetLight finds a light by id ("1") or name.
func (s *Store) GetLight(ctx context.Context, idOrName string) (Light, error) {
	all, err := s.ListLights(ctx)
	if err != nil {
		return Light{}, err
	}
	for _, x := range all {
		if strconv.Itoa(x.ID) == idOrName || x.Name == idOrName {
			return x, nil
		}
	}
	return Light{}, ErrNotFound
}

// UpsertLight works like UpsertIRDevice: x.AppName (or x.Name) is the name in the Govee app,
// and an existing light follows it unless it was renamed via the API. ErrDuplicate means the
// name is taken (the rest is still saved).
func (s *Store) UpsertLight(ctx context.Context, x Light) error {
	app := cmpOr(x.AppName, x.Name)
	args := []any{x.SKU, x.Device}
	res, err := s.DB.ExecContext(ctx, `UPDATE lights SET
		  name     = IF(app_name IS NULL OR name = app_name, ?, name),
		  app_name = ?, sku = ? WHERE device = ?`, append([]any{x.Name, app}, args...)...)
	if isDuplicate(err) {
		_, err = s.DB.ExecContext(ctx, `UPDATE lights SET sku = ? WHERE device = ?`, args...)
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
	err = s.DB.QueryRowContext(ctx, "SELECT 1 FROM lights WHERE device = ?", x.Device).Scan(&exists)
	if err == nil {
		return nil // exists, nothing changed
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	_, err = s.DB.ExecContext(ctx, `INSERT INTO lights (name, app_name, device, sku) VALUES (?, ?, ?, ?)`,
		x.Name, app, x.Device, x.SKU)
	if isDuplicate(err) {
		return ErrDuplicate
	}
	return err
}

// RenameLight sets a name via the API; it is then kept even if the app name changes.
func (s *Store) RenameLight(ctx context.Context, id int, name string) error {
	res, err := s.DB.ExecContext(ctx, "UPDATE lights SET name = ? WHERE id = ?", name, id)
	if isDuplicate(err) {
		return ErrDuplicate
	}
	if err != nil {
		return err
	}
	return mustExist(ctx, s.DB, res, "SELECT 1 FROM lights WHERE id = ?", id)
}
