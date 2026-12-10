package store

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
)

type Group struct {
	ID      int    `json:"id"`
	Name    string `json:"name"`
	PlugIDs []int  `json:"plug_ids"`
}

// ListGroups returns all groups with their members.
func (s *Store) ListGroups(ctx context.Context) ([]Group, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT g.id, g.name, m.plug_id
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
		var plugID sql.NullInt64
		if err := rows.Scan(&id, &name, &plugID); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].ID != id {
			out = append(out, Group{ID: id, Name: name, PlugIDs: []int{}})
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

func (s *Store) CreateGroup(ctx context.Context, name string, plugIDs []int) (int, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, "INSERT INTO plug_groups (name) VALUES (?)", name)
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

// UpdateGroup renames the group and/or replaces its members (nil = unchanged).
func (s *Store) UpdateGroup(ctx context.Context, id int, name *string, plugIDs []int) error {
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
