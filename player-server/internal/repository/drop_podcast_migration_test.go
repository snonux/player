package repository

import (
	"testing"
)

// legacyPodcastSchema recreates, on a current database, what a v0.22
// database still holds after podcast support was removed: podcast tables that
// reference each other, sets, media and users, the sets.is_podcast column with
// its index, and the sync epoch secret.
const legacyPodcastSchema = `
ALTER TABLE sets ADD COLUMN is_podcast INTEGER NOT NULL DEFAULT 0;
CREATE INDEX idx_sets_is_podcast ON sets(is_podcast);
CREATE TABLE podcast_feeds (id INTEGER PRIMARY KEY, set_id INTEGER NOT NULL REFERENCES sets(id) ON DELETE CASCADE, feed_key TEXT NOT NULL);
CREATE TABLE podcast_episodes (id INTEGER PRIMARY KEY, feed_id INTEGER NOT NULL REFERENCES podcast_feeds(id),
 media_id INTEGER UNIQUE REFERENCES media(id) ON DELETE SET NULL);
CREATE TABLE podcast_status (user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 episode_id INTEGER NOT NULL REFERENCES podcast_episodes(id), PRIMARY KEY (user_id, episode_id));
CREATE TABLE podcast_subscriptions (user_id INTEGER NOT NULL REFERENCES users(id), feed_key TEXT NOT NULL);
INSERT INTO users (id, username, password_hash) VALUES (7, 'listener', 'x');
INSERT INTO sets (id, library_id, name, root_path, is_podcast) VALUES (3, NULL, 'podcast', 'podcast', 1);
INSERT INTO media (id, set_id, rel_path, file_name, abs_path, type) VALUES (5, 3, 'ep.mp3', 'ep.mp3', '/m/podcast/ep.mp3', 'audio');
INSERT INTO podcast_feeds (id, set_id, feed_key) VALUES (1, 3, 'feed:x');
INSERT INTO podcast_episodes (id, feed_id, media_id) VALUES (1, 1, 5);
INSERT INTO podcast_status (user_id, episode_id) VALUES (7, 1);
INSERT INTO podcast_subscriptions (user_id, feed_key) VALUES (7, 'feed:x');
INSERT INTO server_secrets (name, value) VALUES ('podcast_sync_epoch', x'01');
`

// TestDropPodcastSchema checks that the drop_podcast step removes every
// podcast table, the is_podcast column and the epoch secret, keeps the set,
// its media and the user, and that a second start is a no-op.
func TestDropPodcastSchema(t *testing.T) {
	s := newTestStore(t)
	t.Cleanup(func() { _ = s.Close() })
	if _, err := s.db.Exec(legacyPodcastSchema); err != nil {
		t.Fatalf("build legacy podcast schema: %v", err)
	}
	if _, err := s.db.Exec(`DELETE FROM schema_migrations WHERE name = 'drop_podcast'`); err != nil {
		t.Fatal(err)
	}
	for start := 1; start <= 2; start++ {
		if err := initializeSchema(s.db); err != nil {
			t.Fatalf("start %d: %v", start, err)
		}
	}
	var tables, secrets, kept int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name LIKE 'podcast%' OR name = 'idx_sets_is_podcast'`).Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("podcast tables or index left: %d, %v", tables, err)
	}
	if exists, err := hasColumn(s.db, "sets", "is_podcast"); err != nil || exists {
		t.Fatalf("sets.is_podcast left: %v, %v", exists, err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM server_secrets WHERE name = 'podcast_sync_epoch'`).Scan(&secrets); err != nil || secrets != 0 {
		t.Fatalf("epoch secret left: %d, %v", secrets, err)
	}
	if err := s.db.QueryRow(`SELECT (SELECT COUNT(*) FROM sets WHERE id = 3) + (SELECT COUNT(*) FROM media WHERE id = 5) + (SELECT COUNT(*) FROM users WHERE id = 7)`).Scan(&kept); err != nil || kept != 3 {
		t.Fatalf("set, media or user lost: %d of 3 kept, %v", kept, err)
	}
	if rows, err := s.db.Query(`PRAGMA foreign_key_check`); err != nil {
		t.Fatal(err)
	} else {
		defer func() { _ = rows.Close() }()
		if rows.Next() {
			t.Fatal("foreign key violations after the drop")
		}
	}
}
