package repository

import (
	"context"
	"database/sql"
	"fmt"
)

// The music catalog (albums, artists, search, facets) is derived from every
// audio row and the sets that hold them, and rebuilding it on each request
// costs hundreds of milliseconds on a large library. The service layer keeps
// one built copy and needs a cheap, reliable way to know when it is stale.
//
// Triggers bump catalog_version.version on any insert, update or delete of
// media or sets. They fire for every writer (scanner, admin edits, cascades,
// migrations), so no Go code path can change the catalog without changing
// the version. The step runs on every start because table rebuilds in older
// migrations drop the triggers of the rebuilt table.

// CatalogVersionRepo reports the catalog generation.
type CatalogVersionRepo interface {
	// CatalogVersion changes whenever any media or set row changes.
	CatalogVersion(ctx context.Context) (int64, error)
}

const catalogVersionSchema = `
CREATE TABLE IF NOT EXISTS catalog_version (
    singleton INTEGER PRIMARY KEY CHECK(singleton = 1),
    version INTEGER NOT NULL
);
INSERT OR IGNORE INTO catalog_version (singleton, version) VALUES (1, 0);
CREATE TRIGGER IF NOT EXISTS catalog_version_media_insert AFTER INSERT ON media
BEGIN UPDATE catalog_version SET version = version + 1 WHERE singleton = 1; END;
CREATE TRIGGER IF NOT EXISTS catalog_version_media_update AFTER UPDATE ON media
BEGIN UPDATE catalog_version SET version = version + 1 WHERE singleton = 1; END;
CREATE TRIGGER IF NOT EXISTS catalog_version_media_delete AFTER DELETE ON media
BEGIN UPDATE catalog_version SET version = version + 1 WHERE singleton = 1; END;
CREATE TRIGGER IF NOT EXISTS catalog_version_sets_insert AFTER INSERT ON sets
BEGIN UPDATE catalog_version SET version = version + 1 WHERE singleton = 1; END;
CREATE TRIGGER IF NOT EXISTS catalog_version_sets_update AFTER UPDATE ON sets
BEGIN UPDATE catalog_version SET version = version + 1 WHERE singleton = 1; END;
CREATE TRIGGER IF NOT EXISTS catalog_version_sets_delete AFTER DELETE ON sets
BEGIN UPDATE catalog_version SET version = version + 1 WHERE singleton = 1; END;
`

// initializeCatalogVersion creates the version row and its triggers.
func initializeCatalogVersion(db *sql.DB) error {
	return execSchema(db, "catalog version", catalogVersionSchema)
}

// CatalogVersion returns the current catalog generation.
func (s *SQLite) CatalogVersion(ctx context.Context) (int64, error) {
	var version int64
	if err := s.db.QueryRowContext(ctx, `SELECT version FROM catalog_version WHERE singleton = 1`).Scan(&version); err != nil {
		return 0, fmt.Errorf("catalog version: %w", err)
	}
	return version, nil
}

var _ CatalogVersionRepo = (*SQLite)(nil)
