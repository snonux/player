package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"git.buetow.org/player/player-server/internal/model"
)

// Album is a caller-visible aggregate over existing media identities.
type Album struct {
	AddedAt time.Time `json:"added_at"`
	model.ListeningStats
	Rating       int                      `json:"rating"`
	IsFavorite   bool                     `json:"is_favorite"`
	Discs        []AlbumDisc              `json:"discs,omitempty"`
	Credits      []ArtistCredit           `json:"credits,omitempty"`
	SongCredits  map[int64][]ArtistCredit `json:"song_credits,omitempty"`
	Key          string                   `json:"album_key"`
	Title        string                   `json:"title"`
	Artist       string                   `json:"artist"`
	ArtistKey    string                   `json:"artist_key"`
	Year         int                      `json:"year,omitempty"`
	FromFolder   bool                     `json:"from_folder"`
	CoverMediaID int64                    `json:"cover_media_id,omitempty"`
	SongCount    int                      `json:"song_count"`
	Duration     float64                  `json:"duration"`
	Songs        []model.Media            `json:"songs,omitempty"`
}

// AlbumDisc describes one caller-visible disc in canonical song order.
type AlbumDisc struct {
	Number       int     `json:"number"`
	Subtitle     string  `json:"subtitle,omitempty"`
	CoverMediaID int64   `json:"cover_media_id,omitempty"`
	SongIDs      []int64 `json:"song_ids"`
}

// CatalogSource exposes only permission-aware reads needed by the music lens.
type CatalogSource interface {
	ListSets(context.Context, int64) ([]model.Set, error)
	ListMedia(context.Context, int64, MediaQueryFilter) ([]model.Media, error)
}

var releaseIDPattern = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
var spokenSourcePattern = regexp.MustCompile(`(?i)(^|[^a-z])audio[\s_-]*books?([^a-z]|$)`)

// MusicAlbums builds aggregates only after the source has applied caller ACLs.
// A source that keeps a built catalog (the media service) answers from it;
// any other source builds the albums from its sets and media on each call.
func MusicAlbums(ctx context.Context, source CatalogSource, userID int64) ([]Album, error) {
	if cached, ok := source.(musicCatalogProvider); ok {
		if albums, ok, err := cached.musicCatalog(ctx, userID); err != nil || ok {
			return albums, err
		}
	}
	sets, err := source.ListSets(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("music sets: %w", err)
	}
	permitted := map[int64]model.Set{}
	for _, set := range sets {
		permitted[set.ID] = set
	}
	audioType := model.MediaTypeAudio
	media, err := source.ListMedia(ctx, userID, MediaQueryFilter{Type: &audioType})
	if err != nil {
		return nil, fmt.Errorf("music songs: %w", err)
	}
	built := buildAlbums(media, permitted)
	result := make([]Album, len(built))
	for i := range built {
		result[i] = built[i].Album
	}
	return result, nil
}

// builtAlbum is an album with, for each of its songs in canonical order, the
// song's position in the media listing the album was built from. The first
// listed song decides the album's title, artist and year.
type builtAlbum struct {
	Album
	seen []int
}

// isCatalogSong reports whether a media row belongs in the music catalog:
// live audio in a permitted set that is not a spoken-word book.
func isCatalogSong(song model.Media, set model.Set) bool {
	return song.Type == model.MediaTypeAudio && song.DeletedAt == nil &&
		!strings.EqualFold(path.Ext(song.FileName), ".m4b") &&
		!spokenSourcePattern.MatchString(set.Name+" "+song.RelPath+" "+song.FileName)
}

// buildAlbums groups the catalog songs of media into summarized albums in
// catalog order.
func buildAlbums(media []model.Media, permitted map[int64]model.Set) []builtAlbum {
	groups := map[string]*builtAlbum{}
	order := []*builtAlbum{}
	for i, song := range media {
		set, ok := permitted[song.SetID]
		if !ok || !isCatalogSong(song, set) {
			continue
		}
		album := albumForSong(song, set)
		group := groups[album.Key]
		if group == nil {
			group = &builtAlbum{Album: album}
			groups[album.Key] = group
			order = append(order, group)
		}
		group.Songs = append(group.Songs, song)
		group.seen = append(group.seen, i)
	}
	result := make([]builtAlbum, 0, len(order))
	for _, album := range order {
		sortAlbumSongs(album)
		summarizeAlbum(&album.Album)
		result = append(result, *album)
	}
	sortAlbums(result)
	return result
}

// sortAlbumSongs puts an album's songs, and their listing positions with
// them, in canonical order.
func sortAlbumSongs(album *builtAlbum) {
	sort.Sort(albumSongOrder{album})
}

type albumSongOrder struct{ *builtAlbum }

func (o albumSongOrder) Len() int           { return len(o.Songs) }
func (o albumSongOrder) Less(i, j int) bool { return albumSongLess(o.Songs[i], o.Songs[j]) }
func (o albumSongOrder) Swap(i, j int) {
	o.Songs[i], o.Songs[j] = o.Songs[j], o.Songs[i]
	o.seen[i], o.seen[j] = o.seen[j], o.seen[i]
}

// sortAlbums orders albums by artist, then title, then key. The normalized
// names are computed once per album, not once per comparison.
func sortAlbums(albums []builtAlbum) {
	type sortKey struct{ artist, title string }
	keys := make(map[string]sortKey, len(albums))
	for _, album := range albums {
		keys[album.Key] = sortKey{normalized(album.Artist), normalized(album.Title)}
	}
	sort.Slice(albums, func(i, j int) bool {
		a, b := keys[albums[i].Key], keys[albums[j].Key]
		if a.artist != b.artist {
			return a.artist < b.artist
		}
		if a.title != b.title {
			return a.title < b.title
		}
		return albums[i].Key < albums[j].Key
	})
}

// summarizeAlbum (re)derives every song-based field of album from
// album.Songs, which must already be in canonical order: song count,
// duration, listening totals, discs, per-song and merged credits, cover and
// added time. Each field is reset first, so callers that narrow album.Songs
// (the library filter in MusicAlbumsInLibraries) get an album that describes
// only the songs it still holds.
func summarizeAlbum(album *Album) {
	album.SongCount = len(album.Songs)
	album.Discs = albumDiscs(album.Songs)
	album.SongCredits, album.Credits = albumCredits(album.Songs)
	album.Duration, album.ListeningStats = 0, model.ListeningStats{}
	album.AddedAt, album.CoverMediaID = time.Time{}, 0
	for _, song := range album.Songs {
		if song.CreatedAt.After(album.AddedAt) {
			album.AddedAt = song.CreatedAt
		}
		album.Duration += song.Duration
		album.ListeningStats.Add(song.ListeningStats)
		// The cover is the first song in canonical order that has artwork.
		if album.CoverMediaID == 0 && song.ThumbnailPath != "" {
			album.CoverMediaID = song.ID
		}
	}
}

// albumCredits returns each song's credits by song id and the album's
// credits: one entry per person with the union of their roles, sorted by name.
func albumCredits(songs []model.Media) (map[int64][]ArtistCredit, []ArtistCredit) {
	bySong := map[int64][]ArtistCredit{}
	people := map[string]*ArtistCredit{}
	for _, song := range songs {
		credits := MusicCredits(song)
		bySong[song.ID] = credits
		for _, credit := range credits {
			person := people[credit.Key]
			if person == nil {
				copy := credit
				// Own Roles: appending below must not write into the
				// per-song credits, which the catalog shares.
				copy.Roles = append([]string(nil), credit.Roles...)
				people[credit.Key] = &copy
				continue
			}
			for _, role := range credit.Roles {
				if !containsRole(person.Roles, role) {
					person.Roles = append(person.Roles, role)
				}
			}
		}
	}
	var merged []ArtistCredit
	for _, person := range people {
		merged = append(merged, *person)
	}
	names := make(map[string]string, len(merged))
	for _, person := range merged {
		names[person.Key] = normalized(person.Name)
	}
	sort.Slice(merged, func(i, j int) bool { return names[merged[i].Key] < names[merged[j].Key] })
	return bySong, merged
}

func albumForSong(song model.Media, set model.Set) Album {
	m := song.Music
	if m == nil {
		m = &model.MusicMetadata{}
	}
	title, artist := strings.TrimSpace(m.Album), strings.TrimSpace(m.AlbumArtist)
	if artist == "" && m.Compilation {
		artist = "Various Artists"
	}
	if artist == "" {
		artist = strings.TrimSpace(m.Artist)
	}
	if artist == "" {
		artist = "Unknown artist"
	}
	identity := normalized(artist) + "\x00" + normalized(title)
	fromFolder := title == ""
	if fromFolder {
		folder := path.Dir(song.RelPath)
		title = path.Base(folder)
		if folder == "." || folder == "" {
			title = set.Name
		}
		identity = fmt.Sprintf("folder:%d:%s", song.SetID, folder)
	}
	if releaseIDPattern.MatchString(strings.TrimSpace(m.ReleaseMBID)) {
		identity = "mbid:" + strings.ToLower(strings.TrimSpace(m.ReleaseMBID))
	}
	return Album{Key: catalogKey("al", identity), Title: title, Artist: artist, ArtistKey: catalogKey("ar", normalized(artist)), Year: m.Year, FromFolder: fromFolder}
}

func catalogKey(prefix, value string) string {
	sum := sha256.Sum256([]byte(value))
	return prefix + "_" + hex.EncodeToString(sum[:])
}
func normalized(value string) string {
	return strings.ToLower(strings.Join(strings.Fields(value), " "))
}
func albumSongLess(a, b model.Media) bool {
	number := func(m *model.MusicMetadata, disc bool) int {
		if m == nil {
			return int(^uint(0) >> 1)
		}
		n := m.Track
		if disc {
			n = m.Disc
		}
		if n <= 0 {
			return int(^uint(0) >> 1)
		}
		return n
	}
	for _, disc := range []bool{true, false} {
		x, y := number(a.Music, disc), number(b.Music, disc)
		if x != y {
			return x < y
		}
	}
	if a.FileName != b.FileName {
		return a.FileName < b.FileName
	}
	if a.RelPath != b.RelPath {
		return a.RelPath < b.RelPath
	}
	return a.ID < b.ID
}

func albumDiscs(songs []model.Media) []AlbumDisc {
	var discs []AlbumDisc
	for _, song := range songs {
		number, subtitle := 0, ""
		if song.Music != nil {
			number, subtitle = song.Music.Disc, song.Music.DiscSubtitle
		}
		if len(discs) == 0 || discs[len(discs)-1].Number != number {
			discs = append(discs, AlbumDisc{Number: number})
		}
		disc := &discs[len(discs)-1]
		disc.SongIDs = append(disc.SongIDs, song.ID)
		if disc.Subtitle == "" {
			disc.Subtitle = subtitle
		}
		if disc.CoverMediaID == 0 && song.ThumbnailPath != "" {
			disc.CoverMediaID = song.ID
		}
	}
	return discs
}
