package repository

import (
	"context"
	"database/sql"
	"fmt"
)

// Podcast support was removed in v0.23.0. Databases from before then still
// hold the podcast tables, the sets.is_podcast column and its index; the
// drop_podcast schema step removes them once. Fresh databases never create
// them. The media rows of downloaded episodes are ordinary media: the
// scanner retires them like any other file once their directory is gone.

// dropPodcastSchema drops every podcast_* table, the is_podcast column of
// sets and the podcast sync epoch secret. Each part is guarded, so the step
// also succeeds on a fresh database that has none of them.
func dropPodcastSchema(db *sql.DB) error {
	ctx := context.Background()
	tables, err := podcastTables(ctx, db)
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	// The tables reference each other; with checks deferred to the commit,
	// when all of them are gone, the drop order does not matter.
	if _, err := tx.ExecContext(ctx, `PRAGMA defer_foreign_keys = ON`); err != nil {
		return err
	}
	for _, table := range tables {
		if _, err := tx.ExecContext(ctx, `DROP TABLE IF EXISTS "`+table+`"`); err != nil {
			return fmt.Errorf("drop %s: %w", table, err)
		}
	}
	if err := dropSetsIsPodcast(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM server_secrets WHERE name = 'podcast_sync_epoch'`); err != nil {
		return fmt.Errorf("delete podcast sync epoch: %w", err)
	}
	return tx.Commit()
}

// podcastTables lists the tables whose name starts with "podcast_".
func podcastTables(ctx context.Context, db *sql.DB) ([]string, error) {
	rows, err := db.QueryContext(ctx,
		`SELECT name FROM sqlite_master WHERE type = 'table' AND name LIKE 'podcast\_%' ESCAPE '\'`)
	if err != nil {
		return nil, fmt.Errorf("list podcast tables: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		tables = append(tables, name)
	}
	return tables, rows.Err()
}

// dropSetsIsPodcast removes sets.is_podcast. SQLite refuses to drop an
// indexed column, so its index goes first.
func dropSetsIsPodcast(ctx context.Context, tx *sql.Tx) error {
	exists, err := hasColumn(tx, "sets", "is_podcast")
	if err != nil || !exists {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DROP INDEX IF EXISTS idx_sets_is_podcast`); err != nil {
		return fmt.Errorf("drop idx_sets_is_podcast: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `ALTER TABLE sets DROP COLUMN is_podcast`); err != nil {
		return fmt.Errorf("drop sets.is_podcast: %w", err)
	}
	return nil
}
