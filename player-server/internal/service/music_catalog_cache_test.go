package service

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"git.buetow.org/player/player-server/internal/clock"
	"git.buetow.org/player/player-server/internal/model"
	"git.buetow.org/player/player-server/internal/repository"
)

// uncachedSource hides the media service's catalog cache, so MusicAlbums
// builds the albums from scratch: the reference the cache must match.
type uncachedSource struct{ CatalogSource }

func catalogJSON(t *testing.T, albums []Album) string {
	t.Helper()
	data, err := json.Marshal(albums)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// TestMusicCatalogCacheMatchesFreshBuild: for an admin and for a user who
// may see only one of two sets holding the same album, the cached catalog
// returns exactly what a fresh build returns, before and after the library
// changes, with personal listening counts applied.
func TestMusicCatalogCacheMatchesFreshBuild(t *testing.T) {
	ctx := context.Background()
	store, err := repository.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	admin, err := store.CreateUser(ctx, &model.User{Username: "admin", PasswordHash: "x", IsAdmin: true, CreatedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	viewer, err := store.CreateUser(ctx, &model.User{Username: "viewer", PasswordHash: "x", CreatedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	var setIDs []int64
	for _, name := range []string{"Shared", "Private"} {
		id, err := store.CreateSet(ctx, &model.Set{Name: name, RootPath: "/m/" + name, CreatedAt: now})
		if err != nil {
			t.Fatal(err)
		}
		setIDs = append(setIDs, id)
	}
	if err := store.GrantPermission(ctx, &model.SetPermission{SetID: setIDs[0], UserID: viewer, Role: model.RoleViewer, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	add := func(setID int64, rel, title string, track, year int) int64 {
		id, err := store.CreateMedia(ctx, &model.Media{SetID: setID, RelPath: rel, FileName: rel, AbsPath: "/m/" + rel,
			Type: model.MediaTypeAudio, Duration: 100, CreatedAt: now,
			Music: &model.MusicMetadata{Title: title, Artist: "Band", Album: "Same Album", Track: track, Year: year, Composers: []string{"Writer"}}})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	// The private set's song is listed first (file name order) and carries
	// another year, so the viewer's album must be named by the shared song.
	privateSong := add(setIDs[1], "a.flac", "One", 1, 1999)
	add(setIDs[0], "b.flac", "Two", 2, 2001)
	add(setIDs[0], "c.flac", "Other", 1, 2005)
	svc := NewMediaService(store, &clock.MockClock{T: now}, "", nil, nil)

	check := func(label string) {
		t.Helper()
		for _, user := range []int64{admin, viewer} {
			cached, err := MusicAlbums(ctx, svc, user)
			if err != nil {
				t.Fatal(err)
			}
			fresh, err := MusicAlbums(ctx, uncachedSource{svc}, user)
			if err != nil {
				t.Fatal(err)
			}
			if got, want := catalogJSON(t, cached), catalogJSON(t, fresh); got != want {
				t.Fatalf("%s user %d:\ncached %s\nfresh  %s", label, user, got, want)
			}
		}
	}
	check("initial")
	// Callers may change the songs they get without touching the cache.
	albums, _ := MusicAlbums(ctx, svc, admin)
	albums[0].Songs[0].Rating = 5
	check("after caller mutation")

	if err := store.SoftDeleteMedia(ctx, privateSong); err != nil {
		t.Fatal(err)
	}
	check("after delete")
	add(setIDs[1], "d.flac", "Three", 3, 2010)
	check("after insert")
	if err := store.UpdateSet(ctx, &model.Set{ID: setIDs[0], Name: "Audiobooks", RootPath: "/m/Shared"}); err != nil {
		t.Fatal(err)
	}
	check("after set rename")
}
