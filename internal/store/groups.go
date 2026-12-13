package store

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
)

type Group struct {
	ID        int          `json:"id"`
	Name      string       `json:"name"`
	Icon      *string      `json:"icon"`       // emoji or icon name chosen by the app; nil = none
	IconColor *string      `json:"icon_color"` // hex colour, e.g. "#f59e0b"; nil = none
	AlexaName *string      `json:"alexa_name"` // what Alexa recognises the group by, e.g. "office"; nil = Name
	PlugIDs   []int        `json:"plug_ids"`
	IR        []GroupIR    `json:"ir"`     // IR devices, in the order their codes are sent
	Lights    []GroupLight `json:"lights"` // Govee lights
}

// GroupLight is a light in a group. It follows the group: on when the group is switched on,
// off when it is switched off. Brightness (1–100), Color ("#rrggbb") and Kelvin are set when
// it is switched on; nil keeps the light's own setting.
type GroupLight struct {
	ID         int     `json:"id"`
	Brightness *int    `json:"brightness"`
	Color      *string `json:"color"`
	Kelvin     *int    `json:"kelvin"`
}

// GroupIR is an IR device in a group and the keys pressed on it, in order, when the group is
// switched on and off: "power" or a key such as "menu". Empty = nothing.
type GroupIR struct {
	ID  int      `json:"id"`
	On  []string `json:"on"`
	Off []string `json:"off"`
}

// NewGroup is a group to create.
type NewGroup struct {
	Name                       string
	Icon, IconColor, AlexaName *string
	PlugIDs                    []int
	IR                         []GroupIR
	Lights                     []GroupLight
}

// GroupUpdate holds optional changes; nil fields are left as they are.
type GroupUpdate struct {
	Name      *string
	Icon      *string      // "" removes the icon
	IconColor *string      // "" removes the colour
	AlexaName *string      // "" removes the Alexa name
	PlugIDs   []int        // replaces the plugs
	IR        []GroupIR    // replaces the IR devices (nil = unchanged)
	Lights    []GroupLight // replaces the lights (nil = unchanged)
}

// ListGroups returns all groups with their members.
func (s *Store) ListGroups(ctx context.Context) ([]Group, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT g.id, g.name, g.icon, g.icon_color, g.alexa_name, m.plug_id
		FROM plug_groups g LEFT JOIN plug_group_members m ON m.group_id = g.id
		ORDER BY g.name, g.id, m.plug_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Group{}
	for rows.Next() {
		var id int
		var name string
		var icon, color, alexaName sql.NullString
		var plugID sql.NullInt64
		if err := rows.Scan(&id, &name, &icon, &color, &alexaName, &plugID); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].ID != id {
			g := Group{ID: id, Name: name, PlugIDs: []int{}, IR: []GroupIR{}, Lights: []GroupLight{}}
			if icon.Valid {
				g.Icon = &icon.String
			}
			if color.Valid {
				g.IconColor = &color.String
			}
			if alexaName.Valid {
				g.AlexaName = &alexaName.String
			}
			out = append(out, g)
		}
		if plugID.Valid {
			g := &out[len(out)-1]
			g.PlugIDs = append(g.PlugIDs, int(plugID.Int64))
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := s.addIRMembers(ctx, out); err != nil {
		return nil, err
	}
	return out, s.addLightMembers(ctx, out)
}

// addLightMembers fills in Lights.
func (s *Store) addLightMembers(ctx context.Context, groups []Group) error {
	rows, err := s.DB.QueryContext(ctx, `SELECT group_id, light_id, brightness, color, kelvin
		FROM plug_group_light_members ORDER BY group_id, position, light_id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	byID := make(map[int]*Group, len(groups))
	for i := range groups {
		byID[groups[i].ID] = &groups[i]
	}
	for rows.Next() {
		var gid int
		var m GroupLight
		var bright, kelvin sql.NullInt64
		var color sql.NullString
		if err := rows.Scan(&gid, &m.ID, &bright, &color, &kelvin); err != nil {
			return err
		}
		if bright.Valid {
			v := int(bright.Int64)
			m.Brightness = &v
		}
		if color.Valid {
			m.Color = &color.String
		}
		if kelvin.Valid {
			v := int(kelvin.Int64)
			m.Kelvin = &v
		}
		if g := byID[gid]; g != nil {
			g.Lights = append(g.Lights, m)
		}
	}
	return rows.Err()
}

// addIRMembers fills in IR.
func (s *Store) addIRMembers(ctx context.Context, groups []Group) error {
	rows, err := s.DB.QueryContext(ctx, "SELECT group_id, ir_id, on_keys, off_keys FROM plug_group_ir_members ORDER BY group_id, position, ir_id")
	if err != nil {
		return err
	}
	defer rows.Close()
	byID := make(map[int]*Group, len(groups))
	for i := range groups {
		byID[groups[i].ID] = &groups[i]
	}
	for rows.Next() {
		var gid int
		var m GroupIR
		var on, off string
		if err := rows.Scan(&gid, &m.ID, &on, &off); err != nil {
			return err
		}
		m.On, m.Off = splitKeys(on), splitKeys(off)
		if g := byID[gid]; g != nil {
			g.IR = append(g.IR, m)
		}
	}
	return rows.Err()
}

// GetGroup finds a group by id ("3") or name.
func (s *Store) GetGroup(ctx context.Context, idOrName string) (Group, error) {
	groups, err := s.ListGroups(ctx)
	if err != nil {
		return Group{}, err
	}
	// Id, then the exact name, then the name or Alexa name ignoring case – an exact match wins,
	// so "TV" and a group whose Alexa name is "tv" can't be mixed up.
	want := strings.TrimSpace(idOrName)
	for _, g := range groups {
		if strconv.Itoa(g.ID) == want || g.Name == want {
			return g, nil
		}
	}
	for _, g := range groups {
		if strings.EqualFold(g.Name, want) {
			return g, nil
		}
	}
	for _, g := range groups {
		if g.AlexaName != nil && strings.EqualFold(*g.AlexaName, want) {
			return g, nil
		}
	}
	return Group{}, ErrNotFound
}

// CreateGroup adds a group. Name and Alexa name must be unique (ErrDuplicate).
func (s *Store) CreateGroup(ctx context.Context, ng NewGroup) (int, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, "INSERT INTO plug_groups (name, icon, icon_color, alexa_name) VALUES (?, ?, ?, ?)",
		ng.Name, nullIfEmpty(ng.Icon), nullIfEmpty(ng.IconColor), nullIfEmpty(ng.AlexaName))
	if isDuplicate(err) {
		return 0, ErrDuplicate
	}
	if err != nil {
		return 0, err
	}
	id64, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if err := setMembers(ctx, tx, int(id64), ng.PlugIDs); err != nil {
		return 0, err
	}
	if err := setIRMembers(ctx, tx, int(id64), ng.IR); err != nil {
		return 0, err
	}
	if err := setLightMembers(ctx, tx, int(id64), ng.Lights); err != nil {
		return 0, err
	}
	return int(id64), tx.Commit()
}

// UpdateGroup changes the name, icon, colour, Alexa name, plugs, IR devices and/or lights of a group.
func (s *Store) UpdateGroup(ctx context.Context, id int, u GroupUpdate) error {
	name, plugIDs := u.Name, u.PlugIDs
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var exists int
	if err := tx.QueryRowContext(ctx, "SELECT 1 FROM plug_groups WHERE id = ? FOR UPDATE", id).Scan(&exists); errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	} else if err != nil {
		return err
	}
	if name != nil {
		if _, err := tx.ExecContext(ctx, "UPDATE plug_groups SET name = ? WHERE id = ?", *name, id); isDuplicate(err) {
			return ErrDuplicate
		} else if err != nil {
			return err
		}
	}
	if u.Icon != nil {
		if _, err := tx.ExecContext(ctx, "UPDATE plug_groups SET icon = ? WHERE id = ?", nullIfEmpty(u.Icon), id); err != nil {
			return err
		}
	}
	if u.IconColor != nil {
		if _, err := tx.ExecContext(ctx, "UPDATE plug_groups SET icon_color = ? WHERE id = ?", nullIfEmpty(u.IconColor), id); err != nil {
			return err
		}
	}
	if u.AlexaName != nil {
		if _, err := tx.ExecContext(ctx, "UPDATE plug_groups SET alexa_name = ? WHERE id = ?", nullIfEmpty(u.AlexaName), id); isDuplicate(err) {
			return ErrDuplicate
		} else if err != nil {
			return err
		}
	}
	if plugIDs != nil {
		if _, err := tx.ExecContext(ctx, "DELETE FROM plug_group_members WHERE group_id = ?", id); err != nil {
			return err
		}
		if err := setMembers(ctx, tx, id, plugIDs); err != nil {
			return err
		}
	}
	if u.IR != nil {
		if _, err := tx.ExecContext(ctx, "DELETE FROM plug_group_ir_members WHERE group_id = ?", id); err != nil {
			return err
		}
		if err := setIRMembers(ctx, tx, id, u.IR); err != nil {
			return err
		}
	}
	if u.Lights != nil {
		if _, err := tx.ExecContext(ctx, "DELETE FROM plug_group_light_members WHERE group_id = ?", id); err != nil {
			return err
		}
		if err := setLightMembers(ctx, tx, id, u.Lights); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// nullIfEmpty stores a missing or empty string as NULL.
func nullIfEmpty(s *string) any {
	if s == nil || *s == "" {
		return nil
	}
	return *s
}

func setMembers(ctx context.Context, tx *sql.Tx, groupID int, plugIDs []int) error {
	seen := map[int]bool{}
	for _, pid := range plugIDs {
		if seen[pid] {
			continue
		}
		seen[pid] = true
		if _, err := tx.ExecContext(ctx, "INSERT INTO plug_group_members (group_id, plug_id) VALUES (?, ?)", groupID, pid); err != nil {
			return err
		}
	}
	return nil
}

// splitKeys reads "menu,ok" (as stored) into keys; "" gives none.
func splitKeys(s string) []string {
	if s == "" {
		return []string{}
	}
	return strings.Split(s, ",")
}

// setIRMembers stores the IR devices in order. A device listed twice keeps its first entry.
func setIRMembers(ctx context.Context, tx *sql.Tx, groupID int, members []GroupIR) error {
	seen := map[int]bool{}
	for _, m := range members {
		if seen[m.ID] {
			continue
		}
		seen[m.ID] = true
		if _, err := tx.ExecContext(ctx, `INSERT INTO plug_group_ir_members (group_id, ir_id, position, on_keys, off_keys)
			VALUES (?, ?, ?, ?, ?)`, groupID, m.ID, len(seen), strings.Join(m.On, ","), strings.Join(m.Off, ",")); err != nil {
			return err
		}
	}
	return nil
}

// setLightMembers stores the lights in order. A light listed twice keeps its first entry.
func setLightMembers(ctx context.Context, tx *sql.Tx, groupID int, members []GroupLight) error {
	seen := map[int]bool{}
	for _, m := range members {
		if seen[m.ID] {
			continue
		}
		seen[m.ID] = true
		if _, err := tx.ExecContext(ctx, `INSERT INTO plug_group_light_members
			(group_id, light_id, position, brightness, color, kelvin) VALUES (?, ?, ?, ?, ?, ?)`,
			groupID, m.ID, len(seen), m.Brightness, m.Color, m.Kelvin); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) DeleteGroup(ctx context.Context, id int) error {
	return deleteByID(ctx, s.DB, "plug_groups", id)
}

// ListGroupEvents returns events that were made through a group.
func (s *Store) ListGroupEvents(ctx context.Context, groupID, limit int) ([]Event, error) {
	return s.listEvents(ctx, "group_id = ?", groupID, limit)
}
