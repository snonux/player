package service

import (
	"bufio"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"git.buetow.org/player/player-server/internal/model"
)

// PlaylistImportRequest identifies an explicit server-local source, never a URL.
type PlaylistImportRequest struct {
	Path        string `json:"path"`
	Base        string `json:"base"`
	Follow      bool   `json:"follow"`
	Preview     bool   `json:"preview"`
	Fingerprint string `json:"fingerprint"`
	// LibraryID optionally names the music library holding Path. It is
	// required only when Path exists in more than one library the caller
	// can read; without it such an import is a conflict (409).
	LibraryID int64 `json:"library_id,omitempty"`
}

// PlaylistImportPreview discloses counts, never unavailable or inaccessible names.
type PlaylistImportPreview struct {
	Name             string        `json:"name"`
	Available        int           `json:"available"`
	Unavailable      int           `json:"unavailable"`
	Rejected         int           `json:"rejected"`
	UnavailableLines []int         `json:"unavailable_lines"`
	Fingerprint      string        `json:"fingerprint"`
	Playlist         *PlaylistView `json:"playlist,omitempty"`
}

// WithImportRoot configures filesystem import before serving requests.
func (s *PlaylistService) WithImportRoot(root string) *PlaylistService { s.mediaRoot = root; return s }

// ImportM3U previews or creates a private playlist from the reviewed source.
func (s *PlaylistService) ImportM3U(ctx context.Context, user int64, req PlaylistImportRequest) (*PlaylistImportPreview, error) {
	s.importMu.Lock()
	result, entries, library, err := s.readM3U(ctx, user, m3uSource{path: req.Path, base: req.Base, library: req.LibraryID})
	if err != nil {
		s.importMu.Unlock()
		return nil, err
	}
	if req.Preview {
		s.importMu.Unlock()
		return result, nil
	}
	if req.Fingerprint == "" || req.Fingerprint != result.Fingerprint {
		s.importMu.Unlock()
		return nil, &apiError{msg: "Source or available songs changed. Preview again before importing.", status: 409}
	}
	id, err := playlistID("pl")
	if err != nil {
		s.importMu.Unlock()
		return nil, err
	}
	p := model.Playlist{ID: id, Name: result.Name, Entries: entries}
	if req.Follow {
		// Pin the library the file was read from, so a later refresh reads
		// the same file even if another library gains the same path.
		p.Source = &model.PlaylistSource{Path: req.Path, Base: req.Base, Status: "ready", Unavailable: result.Unavailable, Rejected: result.Rejected, LibraryID: library}
	}
	_, err = s.repo.ImportPlaylist(ctx, user, p, true)
	s.importMu.Unlock()
	if err != nil {
		return nil, err
	}
	result.Playlist, err = s.Get(ctx, user, id)
	return result, err
}

// SyncSources refreshes all explicit bindings after a completed library rescan.
func (s *PlaylistService) SyncSources(ctx context.Context) error {
	bindings, err := s.repo.PlaylistSources(ctx)
	if err != nil {
		return err
	}
	for _, p := range bindings {
		if err := s.refreshSource(ctx, p); err != nil {
			return err
		}
	}
	return nil
}

// SyncPlaylist refreshes as the current owner, or detaches as an editor/admin.
func (s *PlaylistService) SyncPlaylist(ctx context.Context, user int64, id string, detach bool) (*PlaylistView, error) {
	p, err := s.repo.GetPlaylist(ctx, user, id)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, ErrNotFound
	}
	if !p.CanEdit {
		return nil, ErrForbidden
	}
	if detach {
		if _, err := s.repo.DetachPlaylistSource(ctx, user, id); err != nil {
			return nil, err
		}
	} else {
		if p.OwnerID != user {
			return nil, &apiError{msg: "Only the playlist owner can refresh this source.", status: 403}
		}
		if err := s.refreshSource(ctx, *p); err != nil {
			return nil, err
		}
	}
	return s.Get(ctx, user, id)
}

func (s *PlaylistService) refreshSource(ctx context.Context, p model.Playlist) error {
	if p.Source == nil {
		return nil
	}
	s.importMu.Lock()
	defer s.importMu.Unlock()
	// A binding without LibraryID (made before pinning) becomes unavailable
	// rather than silently switching files if its path turns ambiguous.
	result, entries, _, err := s.readM3U(ctx, p.OwnerID, m3uSource{path: p.Source.Path, base: p.Source.Base, library: p.Source.LibraryID})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		// Source errors (apiError, ImportLibraryConflict) carry an HTTP
		// status and mark the binding unavailable; anything else is a
		// store failure and aborts.
		var expected interface{ HTTPStatus() int }
		if !errors.As(err, &expected) {
			return err
		}
		p.Source.Status = "unavailable"
	} else {
		p.Source.Status = "ready"
		p.Source.Unavailable = result.Unavailable
		p.Source.Rejected = result.Rejected
		p.Entries = entries
	}
	_, err = s.repo.ImportPlaylist(ctx, p.OwnerID, p, false)
	return err
}

// m3uSource names an M3U file to read. path is relative to a library root
// and starts with a set's RootPath; base says how entries resolve ("folder"
// or "library"); library, when non-zero, restricts the lookup to that music
// library.
type m3uSource struct {
	path, base string
	library    int64
}

// importSet is the one accessible set an M3U file is read from.
type importSet struct {
	rootPath string // the set's RootPath (one path segment)
	libRoot  string // absolute root of the set's music library
	library  int64  // the set's music library id (0 for legacy sets)
}

var (
	// errInvalidImportSource never says whether a file exists in a set the
	// caller cannot read.
	errInvalidImportSource = &apiError{msg: "Source unavailable. Choose a readable UTF-8 M3U or M3U8 file inside a set you can access.", status: http.StatusBadRequest}
)

// ambiguousImportMessage explains an ImportLibraryConflict to the user.
const ambiguousImportMessage = "This playlist file exists in more than one music library you can access. Choose the library to import it from."

// ImportLibrary names one music library a conflicting M3U path exists in.
type ImportLibrary struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// ImportLibraryConflict is the 409 for an M3U path held by more than one
// library the caller can read. Two libraries may hold sets with the same
// RootPath, so one relative path can name two different files; picking
// whichever set ListSets returns first would import a file the caller did
// not choose. Libraries lists only the libraries holding the file (ordered
// by id) so clients can offer them and retry with library_id. Every listed
// library holds a set the caller can read, so its name discloses nothing new.
type ImportLibraryConflict struct {
	Libraries []ImportLibrary
}

// Error returns the user-facing conflict message.
func (e *ImportLibraryConflict) Error() string { return ambiguousImportMessage }

// HTTPStatus maps the conflict to 409.
func (e *ImportLibraryConflict) HTTPStatus() int { return http.StatusConflict }

// readM3U reads the source from the single accessible set that holds it and
// matches its entries against the caller's songs of that same library. It
// also returns the library the file was read from, so a followed source can
// be pinned to it.
func (s *PlaylistService) readM3U(ctx context.Context, user int64, src m3uSource) (*PlaylistImportPreview, []model.PlaylistEntry, int64, error) {
	if !s.validM3USource(src) {
		return nil, nil, 0, errInvalidImportSource
	}
	sets, err := s.source.ListSets(ctx, user)
	if err != nil {
		return nil, nil, 0, err
	}
	match, setLibrary, err := s.findImportSet(ctx, sets, src)
	if err != nil {
		return nil, nil, 0, err
	}
	data, err := readM3UFile(match, src.path)
	if err != nil {
		return nil, nil, 0, err
	}
	songs, err := s.visibleSongs(ctx, user)
	if err != nil {
		return nil, nil, 0, err
	}
	paths := librarySongPaths(sets, songs, setLibrary, match.libRoot)
	result, entries, err := parseM3U(data, src, paths, match.libRoot)
	if err != nil {
		return nil, nil, 0, err
	}
	// Include the resolved accessible membership and the library in the
	// review token, so ACL or index changes between preview and confirmation,
	// or confirming a different library's file, require another preview.
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "%s\x00%s\x00%s\x00%d\x00%d\x00%d", src.path, src.base, data, result.Unavailable, result.Rejected, match.library)
	for _, e := range entries {
		_, _ = fmt.Fprintf(hash, "/%d", e.MediaID)
	}
	result.Fingerprint = fmt.Sprintf("%x", hash.Sum(nil))
	return result, entries, match.library, nil
}

// validM3USource checks the request shape before any filesystem access.
func (s *PlaylistService) validM3USource(src m3uSource) bool {
	if s.mediaRoot == "" || !m3uLocalPath(src.path) || len(src.path) > 4096 || (src.base != "folder" && src.base != "library") || src.library < 0 {
		return false
	}
	ext := strings.ToLower(path.Ext(src.path))
	return ext == ".m3u" || ext == ".m3u8"
}

// findImportSet returns the one accessible set holding src.path, resolved
// against that set's own library, plus every set's library root. Two
// libraries may hold sets with the same RootPath: when more than one holds
// the file and src.library does not choose, the result is a conflict rather
// than whichever set happens to be listed first.
func (s *PlaylistService) findImportSet(ctx context.Context, sets []model.Set, src m3uSource) (importSet, map[int64]string, error) {
	setLibrary := make(map[int64]string, len(sets))
	var found []importSet
	for i := range sets {
		set := &sets[i]
		root, err := setLibraryRoot(ctx, s.repo, s.mediaRoot, set)
		if err != nil {
			return importSet{}, nil, err
		}
		setLibrary[set.ID] = root
		if src.library != 0 && set.LibraryID != src.library {
			continue
		}
		if !m3uLocalPath(set.RootPath) || strings.Contains(set.RootPath, "/") || !strings.HasPrefix(src.path, set.RootPath+"/") {
			continue
		}
		// Root limits symlink resolution to the authorized set. Reject lexical
		// symlinks as well, including the set itself; never read another set via links.
		if plainLibraryPath(root, src.path) {
			found = append(found, importSet{rootPath: set.RootPath, libRoot: root, library: set.LibraryID})
		}
	}
	switch len(found) {
	case 0:
		return importSet{}, nil, errInvalidImportSource
	case 1:
		return found[0], setLibrary, nil
	default:
		return importSet{}, nil, s.importLibraryConflict(ctx, found)
	}
}

// importLibraryConflict lists the libraries of the matching sets, ordered by
// id, with their names. A library without a stored name (a legacy set has
// id 0) is listed with an empty name; clients fall back to a generic label.
func (s *PlaylistService) importLibraryConflict(ctx context.Context, found []importSet) error {
	libs, _ := s.repo.(musicLibraryGetter)
	conflict := &ImportLibraryConflict{}
	for _, f := range found {
		entry := ImportLibrary{ID: f.library}
		if libs != nil && f.library != 0 {
			lib, err := libs.GetMusicLibrary(ctx, f.library)
			if err != nil {
				return err
			}
			if lib != nil {
				entry.Name = lib.Name
			}
		}
		conflict.Libraries = append(conflict.Libraries, entry)
	}
	sort.Slice(conflict.Libraries, func(i, j int) bool { return conflict.Libraries[i].ID < conflict.Libraries[j].ID })
	return conflict
}

// readM3UFile reads the source through an os.Root opened on the set, after
// checking the set directory is the one that was validated (not swapped for
// a symlink in between). The file must be regular UTF-8 of at most 1 MiB.
func readM3UFile(match importSet, source string) ([]byte, error) {
	setPath := filepath.Join(match.libRoot, filepath.FromSlash(match.rootPath))
	before, err := os.Lstat(setPath)
	if err != nil || !before.IsDir() || before.Mode()&os.ModeSymlink != 0 {
		return nil, errInvalidImportSource
	}
	root, err := os.OpenRoot(setPath)
	if err != nil {
		return nil, errInvalidImportSource
	}
	defer func() { _ = root.Close() }()
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(before, opened) {
		return nil, errInvalidImportSource
	}
	f, err := root.OpenFile(strings.TrimPrefix(source, match.rootPath+"/"), os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, errInvalidImportSource
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1024*1024 {
		return nil, errInvalidImportSource
	}
	data, err := io.ReadAll(io.LimitReader(f, 1024*1024+1))
	if err != nil || len(data) > 1024*1024 || !utf8.Valid(data) {
		return nil, errInvalidImportSource
	}
	return data, nil
}

// librarySongPaths maps library-relative paths to song ids. Paths in the file
// are relative to its library; a same-named set in another library must not
// match.
func librarySongPaths(sets []model.Set, songs map[int64]model.Media, setLibrary map[int64]string, libRoot string) map[string]int64 {
	roots := make(map[int64]string, len(sets))
	for _, set := range sets {
		roots[set.ID] = set.RootPath
	}
	paths := map[string]int64{}
	for _, song := range songs {
		if !sameDir(setLibrary[song.SetID], libRoot) {
			continue
		}
		r := roots[song.SetID]
		if m3uLocalPath(r) && m3uLocalPath(song.RelPath) {
			paths[path.Join(r, song.RelPath)] = song.ID
		}
	}
	return paths
}

// parseM3U resolves each entry line to an available song. Rejected lines are
// malformed or escape the library; unavailable ones name no visible song.
func parseM3U(data []byte, src m3uSource, paths map[string]int64, libRoot string) (*PlaylistImportPreview, []model.PlaylistEntry, error) {
	result := &PlaylistImportPreview{Name: strings.TrimSuffix(path.Base(src.path), path.Ext(src.path)), UnavailableLines: []int{}}
	entries := []model.PlaylistEntry{}
	scanner := bufio.NewScanner(strings.NewReader(strings.TrimPrefix(string(data), "\uFEFF")))
	scanner.Buffer(make([]byte, 4096), 1024*1024)
	line, count := 0, 0
	for scanner.Scan() {
		line++
		text := strings.TrimSpace(scanner.Text())
		if text == "" {
			continue
		}
		if strings.HasPrefix(text, "#") {
			m3uDirective(result, text)
			continue
		}
		count++
		if count > 10000 {
			return nil, nil, errInvalidImportSource
		}
		mediaID, ok := m3uEntry(result, src, paths, libRoot, text, line)
		if !ok {
			continue
		}
		id, err := playlistID("pe")
		if err != nil {
			return nil, nil, err
		}
		entries = append(entries, model.PlaylistEntry{ID: id, MediaID: mediaID})
		result.Available++
	}
	if scanner.Err() != nil {
		return nil, nil, errInvalidImportSource
	}
	if _, err := validatePlaylist(result.Name, ""); err != nil {
		result.Name = "Imported playlist"
	}
	return result, entries, nil
}

// m3uDirective applies a #PLAYLIST: name; other comments are ignored.
func m3uDirective(result *PlaylistImportPreview, text string) {
	if !strings.HasPrefix(text, "#PLAYLIST:") {
		return
	}
	name := strings.TrimSpace(strings.TrimPrefix(text, "#PLAYLIST:"))
	if _, err := validatePlaylist(name, ""); err == nil {
		result.Name = name
	}
}

// m3uEntry resolves one entry line, counting it as rejected or unavailable
// (with at most 30 reported line numbers) when it names no available song.
func m3uEntry(result *PlaylistImportPreview, src m3uSource, paths map[string]int64, libRoot, text string, line int) (int64, bool) {
	rel, ok := resolveM3UPath(src.path, src.base, text)
	if !ok {
		result.Rejected++
		return 0, false
	}
	mediaID, ok := paths[rel]
	if !ok || !plainLibraryPath(libRoot, rel) {
		result.Unavailable++
		if len(result.UnavailableLines) < 30 {
			result.UnavailableLines = append(result.UnavailableLines, line)
		}
		return 0, false
	}
	return mediaID, true
}

func resolveM3UPath(source, base, text string) (string, bool) {
	if text == "" || strings.HasPrefix(text, "/") || strings.Contains(text, "\\") || strings.IndexFunc(text, unicode.IsControl) >= 0 {
		return "", false
	}
	// A leading ./ makes URI-like *local* names unambiguous, matching M32.
	if !strings.HasPrefix(text, "./") && strings.Contains(strings.Split(text, "/")[0], ":") {
		return "", false
	}
	var rel string
	if base == "folder" {
		rel = path.Join(path.Dir(source), text)
	} else {
		rel = path.Clean(text)
	}
	if !m3uLocalPath(rel) {
		return "", false
	}
	return rel, true
}

func plainLibraryPath(root, rel string) bool {
	current := root
	for _, part := range strings.Split(rel, "/") {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return false
		}
	}
	info, err := os.Stat(current)
	return err == nil && info.Mode().IsRegular()
}
