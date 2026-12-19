package store

import (
	"context"
	"errors"
)

// Place is one of a user's favourite places, like Home or Work.
type Place struct {
	ID     int64
	UserID int64
	Name   string
	Coords string // lat,lon
	Label  string // the address it was picked as
}

var ErrNoPlace = errors.New("no such place")

// PlacesOf lists a user's favourite places by name.
func (s *Store) PlacesOf(ctx context.Context, uid int64) ([]Place, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, user_id, name, coords, label FROM places WHERE user_id=? ORDER BY name COLLATE NOCASE, id`, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Place
	for rows.Next() {
		var p Place
		if err := rows.Scan(&p.ID, &p.UserID, &p.Name, &p.Coords, &p.Label); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// CreatePlace stores a favourite place and returns its id.
func (s *Store) CreatePlace(ctx context.Context, p Place) (int64, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO places(user_id, name, coords, label) VALUES (?,?,?,?)`, p.UserID, p.Name, p.Coords, p.Label)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// DeletePlace removes one of a user's favourite places.
func (s *Store) DeletePlace(ctx context.Context, uid, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM places WHERE id=? AND user_id=?`, id, uid)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNoPlace
	}
	return nil
}
