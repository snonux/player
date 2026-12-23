package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"git.buetow.org/player/player-server/internal/clock"
	"git.buetow.org/player/player-server/internal/model"
	"git.buetow.org/player/player-server/internal/repository"
	"git.buetow.org/player/player-server/internal/service"
)

// benchCatalog builds a library of sets×albums×tracks audio files with tags
// and listening history, so the music endpoints can be measured at a size
// a real home library reaches.
func benchCatalog(b *testing.B, sets, albumsPerSet, tracks int) (*Server, int64) {
	b.Helper()
	store, err := repository.Open(":memory:")
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = store.Close() })
	ctx := context.Background()
	now := time.Now().UTC()
	user, err := store.CreateUser(ctx, &model.User{Username: "bench", PasswordHash: "x", IsAdmin: true, CreatedAt: now})
	if err != nil {
		b.Fatal(err)
	}
	for s := 0; s < sets; s++ {
		setID, err := store.CreateSet(ctx, &model.Set{Name: fmt.Sprintf("Set %d", s), RootPath: fmt.Sprintf("/media/set%d", s), CreatedAt: now})
		if err != nil {
			b.Fatal(err)
		}
		for a := 0; a < albumsPerSet; a++ {
			artist := fmt.Sprintf("Artist %d", (s*albumsPerSet+a)%400)
			for t := 1; t <= tracks; t++ {
				rel := fmt.Sprintf("%s/Album %d/%02d Track.flac", artist, a, t)
				_, err := store.CreateMedia(ctx, &model.Media{
					SetID: setID, RelPath: rel, FileName: fmt.Sprintf("%02d Track.flac", t),
					AbsPath: "/media/" + rel, Type: model.MediaTypeAudio, Duration: 200, FileSizeBytes: 30 << 20,
					ThumbnailPath: "thumb.jpg", CreatedAt: now,
					Music: &model.MusicMetadata{Title: fmt.Sprintf("Song %d", t), Artist: artist, AlbumArtist: artist,
						Album: fmt.Sprintf("Album %d-%d", s, a), Track: t, Disc: 1, Year: 1990 + a%30,
						Genres: []string{"Rock", "Pop"}, Composers: []string{"Composer " + artist}},
				})
				if err != nil {
					b.Fatal(err)
				}
			}
		}
	}
	browse := service.NewMediaService(store, &clock.MockClock{T: now}, "", nil, nil)
	return &Server{store: store, media: MediaServices{Browse: browse}}, user
}

func BenchmarkMusicEndpoints(b *testing.B) {
	server, user := benchCatalog(b, 20, 50, 12) // 1,000 albums, 12,000 songs
	run := func(name, path string, h func(w *httptest.ResponseRecorder, r *http.Request)) {
		b.Run(name, func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				req := httptest.NewRequest("GET", path, nil)
				req = req.WithContext(context.WithValue(req.Context(), sessionCtxKey, &model.Session{UserID: user}))
				w := httptest.NewRecorder()
				h(w, req)
				if w.Code != 200 {
					b.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
				}
			}
		})
	}
	run("albums", "/api/music/albums", func(w *httptest.ResponseRecorder, r *http.Request) { server.handleMusicAlbums(w, r) })
	run("artists", "/api/music/artists", func(w *httptest.ResponseRecorder, r *http.Request) { server.handleMusicArtists(w, r) })
	run("search", "/api/music/search?q=song+3", func(w *httptest.ResponseRecorder, r *http.Request) { server.handleMusicSearch(w, r) })
	run("facets", "/api/music/facets", func(w *httptest.ResponseRecorder, r *http.Request) { server.handleMusicFacets(w, r) })
}
