package repository

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"git.buetow.org/player/player-server/internal/model"
)

// CreateSession inserts a new session.
func (s *SQLite) CreateSession(ctx context.Context, session *model.Session) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO sessions (id, user_id, expires_at, created_at) VALUES (?, ?, ?, ?)`,
		session.ID, session.UserID, session.ExpiresAt, session.CreatedAt,
	)
	if err != nil {
		return fmt.Errorf("insert session: %w", err)
	}
	return nil
}

// GetSessionByID retrieves a session by ID.
func (s *SQLite) GetSessionByID(ctx context.Context, id string) (*model.Session, error) {
	// The join makes a session of a user that no longer exists unusable
	// even if its row survived (see connection.go for how that happened).
	row := s.db.QueryRowContext(ctx,
		`SELECT s.id, s.user_id, s.expires_at, s.created_at
FROM sessions s JOIN users u ON u.id = s.user_id WHERE s.id = ?`, id)
	var sess model.Session
	if err := row.Scan(&sess.ID, &sess.UserID, &sess.ExpiresAt, &sess.CreatedAt); err == sql.ErrNoRows {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	return &sess, nil
}

// DeleteSession removes a session by ID.
func (s *SQLite) DeleteSession(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin delete session: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM playback_accumulator WHERE session_id = ?`, id); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("delete session accumulators: %w", err)
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, id)
	if err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("delete session: %w", err)
	}
	return tx.Commit()
}

// DeleteExpiredSessions removes all sessions with expires_at older than now.
func (s *SQLite) DeleteExpiredSessions(ctx context.Context, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin delete expired sessions: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM playback_accumulator WHERE session_id IN (SELECT id FROM sessions WHERE expires_at < ?)`, now); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("delete expired session accumulators: %w", err)
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at < ?`, now)
	if err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("delete expired sessions: %w", err)
	}
	return tx.Commit()
}

func sqlNullTime(t *time.Time) sql.NullTime {
	if t == nil {
		return sql.NullTime{}
	}
	return sql.NullTime{Time: *t, Valid: true}
}
