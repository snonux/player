package service

import (
	"context"
	"fmt"
	"sync"

	"git.buetow.org/player/player-server/internal/model"
	"git.buetow.org/player/player-server/internal/repository"
)

// musicCatalogProvider is a CatalogSource that keeps a built catalog. ok is
// false when it cannot serve one (no versioned store), and the caller then
// builds the albums itself.
type musicCatalogProvider interface {
	musicCatalog(ctx context.Context, userID int64) (albums []Album, ok bool, err error)
}

// musicCatalogCache holds the albums of every set, built from all live audio
// rows, for one catalog version of the store. Almost every music endpoint
// starts from the caller's albums; building them reads and decodes every
// audio row and groups, sorts and summarizes them, which takes hundreds of
// milliseconds on a large library. The built albums depend only on media and
// set rows, whose every change moves the store's catalog version, so they are
// rebuilt only after such a change. Access rules and personal listening
// counts are applied to a copy on each call.
type musicCatalogCache struct {
	mu      sync.Mutex
	valid   bool
	version int64
	albums  []builtAlbum
}

// musicCatalog returns the caller's albums from the cached catalog.
func (s *browseService) musicCatalog(ctx context.Context, userID int64) ([]Album, bool, error) {
	versioned, ok := s.store.(repository.CatalogVersionRepo)
	if !ok || s.catalog == nil {
		return nil, false, nil
	}
	all, err := s.catalog.get(ctx, s.store, versioned)
	if err != nil {
		return nil, true, err
	}
	sets, err := s.ListSets(ctx, userID)
	if err != nil {
		return nil, true, fmt.Errorf("music sets: %w", err)
	}
	allowed, isAdmin, err := s.helper.AllowedSetIDs(ctx, userID)
	if err != nil {
		return nil, true, err
	}
	permitted := make(map[int64]model.Set, len(sets))
	for _, set := range sets {
		permitted[set.ID] = set
	}
	if !isAdmin {
		// ListMedia only returns rows of sets the user holds a permission for.
		granted := make(map[int64]struct{}, len(allowed))
		for _, id := range allowed {
			granted[id] = struct{}{}
		}
		for id := range permitted {
			if _, ok := granted[id]; !ok {
				delete(permitted, id)
			}
		}
	}
	var stats map[int64]model.ListeningStats
	if personal, ok := s.store.(repository.MusicListeningRepo); ok {
		if stats, err = personal.ListMusicListening(ctx, userID); err != nil {
			return nil, true, err
		}
	}
	return all.view(permitted, stats), true, nil
}

// catalogSnapshot is one built catalog; callers must not modify it.
type catalogSnapshot struct {
	albums []builtAlbum
}

// get returns the catalog for the store's current version, building it when
// the version moved. Concurrent callers wait for one build.
func (c *musicCatalogCache) get(ctx context.Context, store repository.BrowseServiceStore, versioned repository.CatalogVersionRepo) (catalogSnapshot, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	version, err := versioned.CatalogVersion(ctx)
	if err != nil {
		return catalogSnapshot{}, err
	}
	if c.valid && c.version == version {
		return catalogSnapshot{albums: c.albums}, nil
	}
	sets, err := store.ListSets(ctx)
	if err != nil {
		return catalogSnapshot{}, fmt.Errorf("music sets: %w", err)
	}
	all := make(map[int64]model.Set, len(sets))
	for _, set := range sets {
		all[set.ID] = set
	}
	audio := model.MediaTypeAudio
	media, err := store.ListMedia(ctx, repository.MediaFilter{Type: &audio})
	if err != nil {
		return catalogSnapshot{}, fmt.Errorf("music songs: %w", err)
	}
	// The version was read before the rows: a change made meanwhile moves
	// it again, and the next call rebuilds.
	c.albums, c.version, c.valid = buildAlbums(media, all), version, true
	return catalogSnapshot{albums: c.albums}, nil
}

// view returns the albums as a caller allowed to see the permitted sets
// would get them from MusicAlbums: songs of other sets are left out, albums
// left empty are dropped, and an album that lost songs is summarized again
// from the songs it keeps. Every album gets its own Songs slice carrying the
// caller's listening counts, so callers may change songs freely.
func (snapshot catalogSnapshot) view(permitted map[int64]model.Set, stats map[int64]model.ListeningStats) []Album {
	result := make([]builtAlbum, 0, len(snapshot.albums))
	reheaded := false
	for _, cached := range snapshot.albums {
		songs := make([]model.Media, 0, len(cached.Songs))
		first := -1
		for i, song := range cached.Songs {
			if _, ok := permitted[song.SetID]; !ok {
				continue
			}
			if first < 0 || cached.seen[i] < cached.seen[first] {
				first = i
			}
			song.ListeningStats = stats[song.ID]
			songs = append(songs, song)
		}
		if len(songs) == 0 {
			continue
		}
		album := cached.Album
		album.Songs = songs
		if len(songs) == len(cached.Songs) {
			album.ListeningStats = model.ListeningStats{}
			for _, song := range songs {
				album.ListeningStats.Add(song.ListeningStats)
			}
		} else {
			// The first listed song the caller can see names the album.
			head := cached.Songs[first]
			named := albumForSong(head, permitted[head.SetID])
			album.Title, album.Artist, album.ArtistKey = named.Title, named.Artist, named.ArtistKey
			album.Year, album.FromFolder = named.Year, named.FromFolder
			summarizeAlbum(&album)
			reheaded = true
		}
		result = append(result, builtAlbum{Album: album})
	}
	if reheaded {
		sortAlbums(result)
	}
	albums := make([]Album, len(result))
	for i := range result {
		albums[i] = result[i].Album
	}
	return albums
}

// musicCatalog serves the cached catalog of the built-in browse service.
func (s *mediaService) musicCatalog(ctx context.Context, userID int64) ([]Album, bool, error) {
	if provider, ok := s.MediaBrowseService.(musicCatalogProvider); ok {
		return provider.musicCatalog(ctx, userID)
	}
	return nil, false, nil
}
