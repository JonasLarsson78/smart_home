// Package store holds all SQL queries.
package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/jonas/go_api/internal/auth"
)

var (
	ErrNotFound  = errors.New("hittades inte")
	ErrDuplicate = errors.New("finns redan")
)

type Store struct {
	DB *sql.DB
}

func New(db *sql.DB) *Store { return &Store{DB: db} }

func isDuplicate(err error) bool {
	var me *mysql.MySQLError
	return errors.As(err, &me) && me.Number == 1062
}

// ---------- plugs ----------

type Plug struct {
	ID       int    `json:"id"`
	Name     string `json:"name"`
	AppName  string `json:"-"` // name in the Tuya app at the last sync ("" = unknown)
	DeviceID string `json:"device_id"`
	LocalKey string `json:"-"`
	IP       string `json:"ip"`
	Version  string `json:"version"`
}

func (s *Store) ListPlugs(ctx context.Context) ([]Plug, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT id, name, COALESCE(app_name, ''), device_id, local_key, ip, version FROM plugs ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Plug
	for rows.Next() {
		var p Plug
		if err := rows.Scan(&p.ID, &p.Name, &p.AppName, &p.DeviceID, &p.LocalKey, &p.IP, &p.Version); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// UpsertPlug inserts a plug, or updates the plug with the same device_id. p.AppName (or
// p.Name if empty) is the name in the Tuya app, and p.Name the name to use: an existing plug takes it over as long as its name still equals the
// previous app name (a name set via the API is kept). If the new name is taken by another
// plug, everything else is still saved and ErrDuplicate is returned. Empty IP/version never
// overwrite existing values. If p.ID > 0 it is used for new rows.
func (s *Store) UpsertPlug(ctx context.Context, p Plug) error {
	const set = `local_key = ?, ip = IF(? = '', ip, ?), version = IF(? = '', version, ?)`
	args := []any{p.LocalKey, p.IP, p.IP, p.Version, p.Version, p.DeviceID}
	res, err := s.DB.ExecContext(ctx, `UPDATE plugs SET
		  name     = IF(app_name IS NULL OR name = app_name, ?, name),
		  app_name = ?, `+set+` WHERE device_id = ?`, append([]any{p.Name, cmpOr(p.AppName, p.Name)}, args...)...)
	if isDuplicate(err) {
		_, err = s.DB.ExecContext(ctx, `UPDATE plugs SET `+set+` WHERE device_id = ?`, args...)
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
	err = s.DB.QueryRowContext(ctx, "SELECT 1 FROM plugs WHERE device_id = ?", p.DeviceID).Scan(&exists)
	if err == nil {
		return nil // exists, nothing changed
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}

	var id any
	if p.ID > 0 {
		id = p.ID
	}
	_, err = s.DB.ExecContext(ctx, "INSERT INTO plugs (id, name, app_name, device_id, local_key, ip, version) VALUES (?, ?, ?, ?, ?, ?, ?)",
		id, p.Name, cmpOr(p.AppName, p.Name), p.DeviceID, p.LocalKey, p.IP, cmpOr(p.Version, "3.3"))
	if isDuplicate(err) {
		return ErrDuplicate
	}
	return err
}

// PlugUpdate holds optional changes; nil fields are left as they are.
type PlugUpdate struct {
	Name    *string `json:"name"`
	IP      *string `json:"ip"`
	Version *string `json:"version"`
}

func (s *Store) UpdatePlug(ctx context.Context, id int, u PlugUpdate) error {
	var sets []string
	var args []any
	if u.Name != nil {
		sets, args = append(sets, "name = ?"), append(args, *u.Name)
	}
	if u.IP != nil {
		sets, args = append(sets, "ip = ?"), append(args, *u.IP)
	}
	if u.Version != nil {
		sets, args = append(sets, "version = ?"), append(args, *u.Version)
	}
	if len(sets) == 0 {
		return nil
	}
	res, err := s.DB.ExecContext(ctx, "UPDATE plugs SET "+strings.Join(sets, ", ")+" WHERE id = ?", append(args, id)...)
	if isDuplicate(err) {
		return ErrDuplicate
	}
	if err != nil {
		return err
	}
	return mustExist(ctx, s.DB, res, "SELECT 1 FROM plugs WHERE id = ?", id)
}

// mustExist distinguishes "no row" from "no change" after an UPDATE.
func mustExist(ctx context.Context, db *sql.DB, res sql.Result, q string, id any) error {
	if n, _ := res.RowsAffected(); n > 0 {
		return nil
	}
	var one int
	if err := db.QueryRowContext(ctx, q, id).Scan(&one); errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	} else if err != nil {
		return err
	}
	return nil
}

// ---------- API clients (implements auth.KeyStore) ----------

func (s *Store) LookupByHash(ctx context.Context, hash string) (auth.Client, bool) {
	var c auth.Client
	err := s.DB.QueryRowContext(ctx,
		"SELECT id, name, key_hash, revoked, created_at FROM api_clients WHERE key_hash = ?", hash).
		Scan(&c.ID, &c.Name, &c.Hash, &c.Revoked, &c.CreatedAt)
	if err != nil {
		return auth.Client{}, false
	}
	// Best effort; don't slow down or fail the request for it.
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		s.DB.ExecContext(ctx, "UPDATE api_clients SET last_used_at = ? WHERE id = ?", time.Now().UTC(), c.ID)
	}()
	return c, true
}

type APIClient struct {
	auth.Client
	LastUsedAt *time.Time
}

func (s *Store) CreateClient(ctx context.Context, c auth.Client) error {
	_, err := s.DB.ExecContext(ctx,
		"INSERT INTO api_clients (id, name, key_hash, revoked, created_at) VALUES (?, ?, ?, ?, ?)",
		c.ID, c.Name, c.Hash, c.Revoked, c.CreatedAt.UTC())
	if isDuplicate(err) {
		return ErrDuplicate
	}
	return err
}

func (s *Store) ListClients(ctx context.Context) ([]APIClient, error) {
	rows, err := s.DB.QueryContext(ctx,
		"SELECT id, name, key_hash, revoked, created_at, last_used_at FROM api_clients ORDER BY created_at")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []APIClient
	for rows.Next() {
		var c APIClient
		var last sql.NullTime
		if err := rows.Scan(&c.ID, &c.Name, &c.Hash, &c.Revoked, &c.CreatedAt, &last); err != nil {
			return nil, err
		}
		if last.Valid {
			c.LastUsedAt = &last.Time
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) RevokeClient(ctx context.Context, id string) (string, error) {
	var name string
	if err := s.DB.QueryRowContext(ctx, "SELECT name FROM api_clients WHERE id = ?", id).Scan(&name); errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	} else if err != nil {
		return "", err
	}
	_, err := s.DB.ExecContext(ctx, "UPDATE api_clients SET revoked = TRUE WHERE id = ?", id)
	return name, err
}

func (s *Store) CountClients(ctx context.Context) (active, total int, err error) {
	err = s.DB.QueryRowContext(ctx, "SELECT COALESCE(SUM(NOT revoked), 0), COUNT(*) FROM api_clients").Scan(&active, &total)
	return
}

// ---------- events ----------

type Event struct {
	ID         int64     `json:"id"`
	PlugID     int       `json:"plug_id"`
	Action     string    `json:"action"`
	Source     string    `json:"source"`
	ClientID   *string   `json:"client_id,omitempty"`
	ClientName *string   `json:"client_name,omitempty"`
	GroupID    *int      `json:"group_id,omitempty"`
	Success    bool      `json:"success"`
	IsOn       *bool     `json:"is_on,omitempty"`
	Error      *string   `json:"error,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
}

func (s *Store) InsertEvent(ctx context.Context, e Event) error {
	if e.Error != nil && len(*e.Error) > 500 {
		short := (*e.Error)[:500]
		e.Error = &short
	}
	_, err := s.DB.ExecContext(ctx, `INSERT INTO plug_events
		(plug_id, action, source, client_id, client_name, group_id, success, is_on, error, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.PlugID, e.Action, e.Source, e.ClientID, e.ClientName, e.GroupID, e.Success, e.IsOn, e.Error, time.Now().UTC())
	return err
}

func (s *Store) ListEvents(ctx context.Context, plugID, limit int) ([]Event, error) {
	return s.listEvents(ctx, "plug_id = ?", plugID, limit)
}

func (s *Store) listEvents(ctx context.Context, where string, arg any, limit int) ([]Event, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, plug_id, action, source, client_id, client_name, group_id,
		success, is_on, error, created_at FROM plug_events WHERE `+where+` ORDER BY id DESC LIMIT ?`, arg, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.ID, &e.PlugID, &e.Action, &e.Source, &e.ClientID, &e.ClientName, &e.GroupID,
			&e.Success, &e.IsOn, &e.Error, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ---------- status history ----------

type StatusSample struct {
	PlugID    int       `json:"-"`
	Online    bool      `json:"online"`
	IsOn      *bool     `json:"is_on,omitempty"`
	PowerW    *float64  `json:"power_w,omitempty"`
	VoltageV  *float64  `json:"voltage_v,omitempty"`
	CurrentMA *float64  `json:"current_ma,omitempty"`
	CreatedAt time.Time `json:"time"`
}

func (s *Store) InsertStatus(ctx context.Context, st StatusSample) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO plug_status
		(plug_id, online, is_on, power_w, voltage_v, current_ma, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		st.PlugID, st.Online, st.IsOn, st.PowerW, st.VoltageV, st.CurrentMA, time.Now().UTC())
	return err
}

func (s *Store) ListStatus(ctx context.Context, plugID int, since time.Time) ([]StatusSample, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT online, is_on, power_w, voltage_v, current_ma, created_at
		FROM plug_status WHERE plug_id = ? AND created_at >= ? ORDER BY created_at`, plugID, since.UTC())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []StatusSample{}
	for rows.Next() {
		st := StatusSample{PlugID: plugID}
		if err := rows.Scan(&st.Online, &st.IsOn, &st.PowerW, &st.VoltageV, &st.CurrentMA, &st.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// PruneStatus deletes samples older than before, in batches.
func (s *Store) PruneStatus(ctx context.Context, before time.Time) (int64, error) {
	var total int64
	for {
		res, err := s.DB.ExecContext(ctx, "DELETE FROM plug_status WHERE created_at < ? LIMIT 5000", before.UTC())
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

// ---------- schedules ----------

// Target selects what a schedule or timer applies to: a plug or a group (exactly one).
// In list queries a zero Target means "all".
type Target struct {
	PlugID  int
	GroupID int
}

func (t Target) where() (string, []any) {
	switch {
	case t.PlugID > 0:
		return " AND plug_id = ?", []any{t.PlugID}
	case t.GroupID > 0:
		return " AND group_id = ?", []any{t.GroupID}
	}
	return "", nil
}

func (t Target) columns() (plugID, groupID any) {
	if t.PlugID > 0 {
		plugID = t.PlugID
	}
	if t.GroupID > 0 {
		groupID = t.GroupID
	}
	return
}

type Schedule struct {
	ID          int        `json:"id"`
	PlugID      *int       `json:"plug_id,omitempty"`
	GroupID     *int       `json:"group_id,omitempty"`
	Action      string     `json:"action"`
	TimeOfDay   *string    `json:"time,omitempty"`           // "HH:MM", or nil for sun schedules
	SunEvent    *string    `json:"sun,omitempty"`            // "sunrise" | "sunset"
	Offset      int        `json:"offset_minutes,omitempty"` // minutes relative to the sun event
	Weekdays    uint8      `json:"-"`                        // bit 0 = Monday
	Days        []string   `json:"days"`                     // filled by the API layer
	Enabled     bool       `json:"enabled"`
	LastRunDate *string    `json:"last_run_date,omitempty"`
	NextRun     *time.Time `json:"next_run,omitempty"` // filled by the API layer
}

const scheduleCols = "id, plug_id, group_id, action, time_of_day, sun_event, offset_minutes, weekdays, enabled, last_run_date"

func scanSchedule(sc interface{ Scan(...any) error }) (Schedule, error) {
	var s Schedule
	err := sc.Scan(&s.ID, &s.PlugID, &s.GroupID, &s.Action, &s.TimeOfDay, &s.SunEvent, &s.Offset,
		&s.Weekdays, &s.Enabled, &s.LastRunDate)
	return s, err
}

func (s *Store) ListSchedules(ctx context.Context, t Target) ([]Schedule, error) {
	where, args := t.where()
	rows, err := s.DB.QueryContext(ctx, "SELECT "+scheduleCols+" FROM schedules WHERE 1=1"+where+" ORDER BY time_of_day IS NULL, time_of_day, sun_event, offset_minutes, id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Schedule{}
	for rows.Next() {
		sch, err := scanSchedule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sch)
	}
	return out, rows.Err()
}

func (s *Store) GetSchedule(ctx context.Context, id int) (Schedule, error) {
	sch, err := scanSchedule(s.DB.QueryRowContext(ctx, "SELECT "+scheduleCols+" FROM schedules WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return sch, ErrNotFound
	}
	return sch, err
}

func (s *Store) CreateSchedule(ctx context.Context, t Target, sch Schedule) (int, error) {
	plugID, groupID := t.columns()
	res, err := s.DB.ExecContext(ctx, `INSERT INTO schedules
		(plug_id, group_id, action, time_of_day, sun_event, offset_minutes, weekdays, enabled, last_run_date)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		plugID, groupID, sch.Action, sch.TimeOfDay, sch.SunEvent, sch.Offset, sch.Weekdays, sch.Enabled, sch.LastRunDate)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	return int(id), err
}

func (s *Store) SetScheduleEnabled(ctx context.Context, id int, enabled bool) error {
	res, err := s.DB.ExecContext(ctx, "UPDATE schedules SET enabled = ? WHERE id = ?", enabled, id)
	if err != nil {
		return err
	}
	return mustExist(ctx, s.DB, res, "SELECT 1 FROM schedules WHERE id = ?", id)
}

func (s *Store) DeleteSchedule(ctx context.Context, id int) error {
	return deleteByID(ctx, s.DB, "schedules", id)
}

// ClaimSchedule marks the schedule as run for date. It returns false if it already ran
// (e.g. another API instance got there first).
func (s *Store) ClaimSchedule(ctx context.Context, id int, date string) (bool, error) {
	res, err := s.DB.ExecContext(ctx, `UPDATE schedules SET last_run_date = ?
		WHERE id = ? AND enabled AND (last_run_date IS NULL OR last_run_date <> ?)`, date, id, date)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// ---------- timers ----------

type Timer struct {
	ID      int       `json:"id"`
	PlugID  *int      `json:"plug_id,omitempty"`
	GroupID *int      `json:"group_id,omitempty"`
	Action  string    `json:"action"`
	RunAt   time.Time `json:"run_at"`
	Done    bool      `json:"done"`
}

const timerCols = "id, plug_id, group_id, action, run_at, done"

func (s *Store) queryTimers(ctx context.Context, q string, args ...any) ([]Timer, error) {
	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Timer{}
	for rows.Next() {
		var t Timer
		if err := rows.Scan(&t.ID, &t.PlugID, &t.GroupID, &t.Action, &t.RunAt, &t.Done); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) ListTimers(ctx context.Context, t Target, pendingOnly bool) ([]Timer, error) {
	where, args := t.where()
	if pendingOnly {
		where += " AND NOT done"
	}
	return s.queryTimers(ctx, "SELECT "+timerCols+" FROM timers WHERE 1=1"+where+" ORDER BY run_at", args...)
}

func (s *Store) DueTimers(ctx context.Context, now time.Time) ([]Timer, error) {
	return s.queryTimers(ctx, "SELECT "+timerCols+" FROM timers WHERE NOT done AND run_at <= ? ORDER BY run_at", now.UTC())
}

func (s *Store) CreateTimer(ctx context.Context, t Target, runAt time.Time, action string) (int, error) {
	plugID, groupID := t.columns()
	res, err := s.DB.ExecContext(ctx, "INSERT INTO timers (plug_id, group_id, action, run_at) VALUES (?, ?, ?, ?)",
		plugID, groupID, action, runAt.UTC())
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	return int(id), err
}

func (s *Store) DeleteTimer(ctx context.Context, id int) error {
	return deleteByID(ctx, s.DB, "timers", id)
}

// ClaimTimer marks a timer done; false if someone else already did.
func (s *Store) ClaimTimer(ctx context.Context, id int) (bool, error) {
	res, err := s.DB.ExecContext(ctx, "UPDATE timers SET done = TRUE WHERE id = ? AND NOT done", id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

func deleteByID(ctx context.Context, db *sql.DB, table string, id int) error {
	res, err := db.ExecContext(ctx, "DELETE FROM "+table+" WHERE id = ?", id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
