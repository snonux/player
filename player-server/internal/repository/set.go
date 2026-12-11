package repository

import (
	"context"
	"database/sql"
	"fmt"

	"git.buetow.org/player/player-server/internal/model"
)

// CreateSet inserts a new set and returns the generated ID.
func (s *SQLite) CreateSet(ctx context.Context, set *model.Set) (int64, error) {
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO sets (library_id, name, root_path, cover_thumbnail_path, created_at) VALUES (?, ?, ?, ?, ?)`,
		nullLibraryID(set.LibraryID), set.Name, set.RootPath, sqlNullString(set.CoverThumbnailPath), set.CreatedAt,
	)
	if err != nil {
		return 0, fmt.Errorf("insert set: %w", err)
	}
	return res.LastInsertId()
}

func nullLibraryID(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

func scanSet(row sqlScanner) (*model.Set, error) {
	var st model.Set
	var cover sql.NullString
	var libraryID sql.NullInt64
	err := row.Scan(&st.ID, &libraryID, &st.Name, &st.RootPath, &cover, &st.CreatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	st.LibraryID = libraryID.Int64
	st.CoverThumbnailPath = cover.String
	return &st, nil
}

const setSelectCols = `id, library_id, name, root_path, cover_thumbnail_path, created_at`

// GetSetByID retrieves a set by ID.
func (s *SQLite) GetSetByID(ctx context.Context, id int64) (*model.Set, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+setSelectCols+` FROM sets WHERE id = ?`, id)
	return scanSet(row)
}

// ListSets returns all sets ordered by name.
func (s *SQLite) ListSets(ctx context.Context) ([]model.Set, error) {
	return queryList(ctx, s.db, "list sets", byValue(scanSet),
		`SELECT `+setSelectCols+` FROM sets ORDER BY name`)
}

// UpdateSet modifies a set's fields.
func (s *SQLite) UpdateSet(ctx context.Context, set *model.Set) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE sets SET library_id = ?, name = ?, root_path = ?, cover_thumbnail_path = ? WHERE id = ?`,
		nullLibraryID(set.LibraryID), set.Name, set.RootPath, sqlNullString(set.CoverThumbnailPath), set.ID,
	)
	if err != nil {
		return fmt.Errorf("update set: %w", err)
	}
	return nil
}

// DeleteSet removes a set by ID.
func (s *SQLite) DeleteSet(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sets WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete set: %w", err)
	}
	return nil
}
