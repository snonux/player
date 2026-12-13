package repository

import (
	"context"
	"fmt"
)

// ListHiddenSetIDs returns the set ids this user has chosen to hide.
func (s *SQLite) ListHiddenSetIDs(ctx context.Context, userID int64) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT set_id FROM hidden_sets WHERE user_id = ? ORDER BY set_id`, userID)
	if err != nil {
		return nil, fmt.Errorf("list hidden sets: %w", err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan hidden set: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list hidden sets: %w", err)
	}
	return ids, nil
}

// SetSetHidden inserts or deletes one hidden_sets row. A repeated hide or
// show is a no-op so the client can retry the same choice.
func (s *SQLite) SetSetHidden(ctx context.Context, userID, setID int64, hidden bool) error {
	if hidden {
		_, err := s.db.ExecContext(ctx,
			`INSERT INTO hidden_sets (user_id, set_id) VALUES (?, ?)
			 ON CONFLICT(user_id, set_id) DO NOTHING`, userID, setID)
		if err != nil {
			return fmt.Errorf("hide set: %w", err)
		}
		return nil
	}
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM hidden_sets WHERE user_id = ? AND set_id = ?`, userID, setID)
	if err != nil {
		return fmt.Errorf("show set: %w", err)
	}
	return nil
}
