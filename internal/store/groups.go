package store

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
)

type Group struct {
	ID        int     `json:"id"`
	Name      string  `json:"name"`
	Icon      *string `json:"icon"`       // emoji or icon name chosen by the app; nil = none
	IconColor *string `json:"icon_color"` // hex colour, e.g. "#f59e0b"; nil = none
	AlexaName *string `json:"alexa_name"` // what Alexa recognises the group by, e.g. "office"; nil = Name
	PlugIDs   []int   `json:"plug_ids"`
}

// GroupUpdate holds optional changes; nil fields are left as they are.
type GroupUpdate struct {
	Name      *string
	Icon      *string // "" removes the icon
	IconColor *string // "" removes the colour
	AlexaName *string // "" removes the Alexa name
	PlugIDs   []int   // replaces the members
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
			g := Group{ID: id, Name: name, PlugIDs: []int{}}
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
	return out, rows.Err()
}

// GetGroup finds a group by id ("3") or name.
func (s *Store) GetGroup(ctx context.Context, idOrName string) (Group, error) {
	groups, err := s.ListGroups(ctx)
	if err != nil {
		return Group{}, err
	}
	for _, g := range groups {
		if strconv.Itoa(g.ID) == idOrName || g.Name == idOrName {
			return g, nil
		}
	}
	return Group{}, ErrNotFound
}

// CreateGroup adds a group. Name and Alexa name must be unique (ErrDuplicate).
func (s *Store) CreateGroup(ctx context.Context, name string, icon, iconColor, alexaName *string, plugIDs []int) (int, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, "INSERT INTO plug_groups (name, icon, icon_color, alexa_name) VALUES (?, ?, ?, ?)",
		name, nullIfEmpty(icon), nullIfEmpty(iconColor), nullIfEmpty(alexaName))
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
	if err := setMembers(ctx, tx, int(id64), plugIDs); err != nil {
		return 0, err
	}
	return int(id64), tx.Commit()
}

// UpdateGroup changes the name, icon, colour, Alexa name and/or members of a group.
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

func (s *Store) DeleteGroup(ctx context.Context, id int) error {
	return deleteByID(ctx, s.DB, "plug_groups", id)
}

// ListGroupEvents returns events that were made through a group.
func (s *Store) ListGroupEvents(ctx context.Context, groupID, limit int) ([]Event, error) {
	return s.listEvents(ctx, "group_id = ?", groupID, limit)
}
