// Package scanner implements media library scanning logic.
package scanner

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"git.buetow.org/player/player-server/internal/clock"
	"git.buetow.org/player/player-server/internal/model"
	"git.buetow.org/player/player-server/internal/probe"
	"git.buetow.org/player/player-server/internal/repository"
	"git.buetow.org/player/player-server/internal/thumb"
)

// Scanner defines the filesystem scanning contract.
type Scanner interface {
	Scan(ctx context.Context, root string, progress *model.ScanProgress) error
}

// FSScanner recursively scans media root for sets and media files.
//
// The scanner does not own thumbnail policy: it delegates path derivation,
// directory creation, generator invocation, and failure-tolerant warning
// to a thumb.Maker. This keeps SRP intact — FSScanner orchestrates the
// scan, thumb.Maker decides how thumbnails get produced on disk.
//
// Scan itself is orchestrated by delegating to focused collaborators:
//   - fileDiscoverer: walks the filesystem to find media files and cover images
//   - probeWorker:    runs ffprobe in parallel workers to build media records,
//     and regenerates thumbnails stored under an older naming scheme
//   - scanWriter:     persists probed results to the database
//   - thumbSwitcher:  points migrated rows at their new thumbnail and deletes
//     the old file (driven by the scanWriter)
type FSScanner struct {
	afterScan func(context.Context) error
	store     repository.ScannerStore
	prober    probe.Prober
	thumbMkr  thumb.Maker
	clock     clock.Clock
	mediaRoot string
	fs        FS
	// remover deletes thumbnails the migration made obsolete and stale
	// temporary thumbnail files. It is separate from fs because nothing
	// else in a scan may delete files.
	remover      fileRemover
	logger       *slog.Logger
	workers      int
	ignoredPaths []string
	// layout says where thumbnails are created (see WithThumbnailLayout).
	// It must be the layout of thumbMkr: the scanner does not create
	// thumbnails, but it decides which stored ones are out of place.
	layout thumb.Layout
	// scanMu serialises Scan calls, see Scan.
	scanMu sync.Mutex
	// trashLock coordinates artwork switches with regeneration and GC.
	trashLock *sync.Mutex
}

// NewFSScanner creates a filesystem scanner with injected dependencies.
// A default thumb.FSMaker is constructed from thumbGen so existing callers
// keep working without having to know about the Maker interface.
func NewFSScanner(store repository.ScannerStore, prober probe.Prober, thumbGen thumb.Generator, clk clock.Clock, mediaRoot string) *FSScanner {
	return NewFSScannerWithLogger(store, prober, thumbGen, clk, mediaRoot, slog.Default())
}

// NewFSScannerWithLogger creates a filesystem scanner with an injected logger.
// Like NewFSScanner this wraps thumbGen in a default thumb.FSMaker; callers
// that want a custom Maker should use NewFSScannerWithMaker instead.
func NewFSScannerWithLogger(store repository.ScannerStore, prober probe.Prober, thumbGen thumb.Generator, clk clock.Clock, mediaRoot string, logger *slog.Logger) *FSScanner {
	if logger == nil {
		logger = slog.Default()
	}
	maker := thumb.NewFSMaker(thumbGen, nil, logger)
	return NewFSScannerWithMaker(store, prober, maker, clk, mediaRoot, logger)
}

// NewFSScannerWithMaker creates a filesystem scanner with an explicit
// thumb.Maker. Production wiring (cmd/player/main.go) prefers this form
// so the Maker can be constructed once and shared with any other
// component that needs to produce thumbnails consistently.
func NewFSScannerWithMaker(store repository.ScannerStore, prober probe.Prober, maker thumb.Maker, clk clock.Clock, mediaRoot string, logger *slog.Logger) *FSScanner {
	if logger == nil {
		logger = slog.Default()
	}
	return &FSScanner{
		store:     store,
		prober:    prober,
		thumbMkr:  maker,
		clock:     clk,
		mediaRoot: mediaRoot,
		fs:        osFS{},
		remover:   osFS{},
		logger:    logger,
		workers:   runtime.NumCPU(),
		trashLock: new(sync.Mutex),
	}
}

// WithAfterScan configures a completion hook before the first scan.
func (s *FSScanner) WithAfterScan(fn func(context.Context) error) *FSScanner {
	s.afterScan = fn
	return s
}

// WithIgnoredPaths excludes generated caches from all discovery and observation.
// Configure before the first scan. Paths are absolute and component-confined.
func (s *FSScanner) WithIgnoredPaths(paths ...string) *FSScanner {
	for _, path := range paths {
		if path == "" {
			continue
		}
		if abs, err := filepath.Abs(path); err == nil {
			s.ignoredPaths = append(s.ignoredPaths, abs)
		}
	}
	return s
}

// WithThumbnailLayout tells the scanner where thumbnails are created, which
// it needs to recognise stored thumbnails that are out of place or missing.
// Pass the layout the scanner's thumb.Maker was given; without this call
// thumbnails are expected beside their source. It returns the scanner for
// chaining and must be called before the first Scan.
func (s *FSScanner) WithThumbnailLayout(layout thumb.Layout) *FSScanner {
	s.layout = layout
	return s
}

// WithTrashLock coordinates artwork switches with media mutations and GC.
// Configure it before the first scan, using the application's shared lock.
func (s *FSScanner) WithTrashLock(lock *sync.Mutex) *FSScanner {
	if lock != nil {
		s.trashLock = lock
	}
	return s
}

func (s *FSScanner) log() *slog.Logger {
	if s.logger != nil {
		return s.logger
	}
	return slog.Default()
}

// Scan walks every registered music library root (or the given root when no
// libraries exist yet), treating each immediate subdirectory as a set.
//
// Scans on one FSScanner run one at a time. A rescan triggered while another
// is running cancels that one but does not wait for it, so without the lock
// the two would briefly overlap, each working from its own snapshot of the
// rows: both could insert the same new file or migrate the same thumbnail.
// The cancelled scan stops quickly, then the new one starts from a fresh
// snapshot.
func (s *FSScanner) Scan(ctx context.Context, root string, progress *model.ScanProgress) error {
	return s.scan(ctx, root, progress, false)
}

// ScanInventory adds and refreshes files without orphan/trash reconciliation.
// Automatic work must not interpret a temporarily disconnected root as deletion.
// It skips existing thumbnail repair and temporary cleanup; manual Scan repairs them.
func (s *FSScanner) ScanInventory(ctx context.Context, root string, progress *model.ScanProgress) error {
	return s.scan(ctx, root, progress, true)
}

func (s *FSScanner) scan(ctx context.Context, root string, progress *model.ScanProgress, inventory bool) error {
	s.scanMu.Lock()
	defer s.scanMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}

	roots, err := s.scanRoots(ctx, root)
	if err != nil {
		return err
	}

	var setCount int
	for _, r := range roots {
		entries, err := s.fs.ReadDir(r.path)
		if err != nil {
			return fmt.Errorf("read media root %q: %w", r.path, err)
		}
		for _, entry := range entries {
			if isSetDir(entry) && !ignoredPath(filepath.Join(r.path, entry.Name()), s.ignoredPaths) {
				setCount++
			}
		}
	}
	if progress != nil {
		progress.Start(setCount)
	}
	s.log().Info("scanner scan started", "roots", len(roots), "sets", setCount)

	ledger := &identityLedger{inventory: inventory}
	for _, r := range roots {
		entries, err := s.fs.ReadDir(r.path)
		if err != nil {
			return fmt.Errorf("read media root %q: %w", r.path, err)
		}
		visited := map[string]bool{}
		for _, entry := range entries {
			if !isSetDir(entry) || ignoredPath(filepath.Join(r.path, entry.Name()), s.ignoredPaths) {
				continue
			}
			setPath := filepath.Join(r.path, entry.Name())
			if err := s.scanSetMode(ctx, r.id, r.path, setPath, progress, ledger, inventory); err != nil {
				return err
			}
			visited[entry.Name()] = true
			if progress != nil {
				progress.IncrementSet()
			}
		}
		// An empty root says nothing reliable (an unmounted volume looks
		// the same), and inventory scans never reconcile.
		if !inventory && len(visited) > 0 {
			if err := s.reconcileVanishedSets(ctx, r, visited, ledger); err != nil {
				return err
			}
		}
		s.log().Info("scanner library finished", "library_id", r.id, "root", r.path)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.reconcileMusicIdentity(ctx, ledger, progress); err != nil {
		return err
	}
	s.log().Info("scanner scan finished", "roots", len(roots), "sets", setCount)
	if s.afterScan != nil {
		return s.afterScan(ctx)
	}
	return nil
}

type scanRoot struct {
	id   int64
	path string
}

func (s *FSScanner) scanRoots(ctx context.Context, fallback string) ([]scanRoot, error) {
	if lister, ok := s.store.(interface {
		ListMusicLibraries(context.Context) ([]model.MusicLibrary, error)
	}); ok {
		libs, err := lister.ListMusicLibraries(ctx)
		if err != nil {
			return nil, fmt.Errorf("list music libraries: %w", err)
		}
		if len(libs) > 0 {
			out := make([]scanRoot, 0, len(libs))
			for _, lib := range libs {
				path := lib.RootPath
				if path == "" {
					path = fallback
				}
				if path == "" {
					continue
				}
				out = append(out, scanRoot{id: lib.ID, path: path})
			}
			if len(out) > 0 {
				return out, nil
			}
		}
	}
	return []scanRoot{{id: 0, path: fallback}}, nil
}

// isSetDir reports whether a media root entry is scanned as a set: visible
// directories only, matching nested discovery. .thumbnails is reserved for
// generated thumbnails. The server itself never creates one directly in
// the media root (uploads go into a set), but if one is there, indexing it
// as a set would turn its files into media whose thumbnail is the file
// itself, living in a directory the rest of the code treats as disposable.
func isSetDir(entry os.DirEntry) bool {
	return entry.IsDir() && !strings.HasPrefix(entry.Name(), ".")
}

// fileExists reports whether path can be stat'ed.
func (s *FSScanner) fileExists(path string) bool {
	_, err := s.fs.Stat(path)
	return err == nil
}

// ensureSet returns the set ID for the given library/root/relative paths, creating the set if necessary.
func (s *FSScanner) ensureSet(ctx context.Context, libraryID int64, root, setPath string) (int64, string, error) {
	setName := filepath.Base(setPath)
	relRoot, err := filepath.Rel(root, setPath)
	if err != nil {
		relRoot = setName
	}

	sets, err := s.store.ListSets(ctx)
	if err != nil {
		return 0, "", fmt.Errorf("list sets for %q: %w", setName, err)
	}

	for i := range sets {
		samePath := sets[i].RootPath == relRoot
		sameLibrary := libraryID == 0 || sets[i].LibraryID == 0 || sets[i].LibraryID == libraryID
		if samePath && sameLibrary {
			changed := false
			if libraryID != 0 && sets[i].LibraryID != libraryID {
				sets[i].LibraryID = libraryID
				changed = true
			}
			if isPodcastRoot(relRoot) && !sets[i].IsPodcast {
				sets[i].IsPodcast = true
				changed = true
			}
			if changed {
				if err := s.store.UpdateSet(ctx, &sets[i]); err != nil {
					return 0, "", fmt.Errorf("update set %q: %w", setName, err)
				}
			}
			return sets[i].ID, setName, nil
		}
	}

	newSet := &model.Set{
		LibraryID: libraryID,
		Name:      setName,
		RootPath:  relRoot,
		IsPodcast: isPodcastRoot(relRoot),
		CreatedAt: s.clock.Now(),
	}
	id, err := s.store.CreateSet(ctx, newSet)
	if err != nil {
		return 0, "", fmt.Errorf("create set %q: %w", setName, err)
	}
	return id, setName, nil
}

func isPodcastRoot(rootPath string) bool {
	return strings.EqualFold(filepath.ToSlash(rootPath), "podcast")
}

// loadExistingMedia builds a lookup map of existing media keyed by relPath.
// IncludeDeleted = true so soft-deleted rows show up in the dedup map; if we
// omitted them, probeFile would treat the file as new and the writer would
// hit the UNIQUE(set_id, rel_path) constraint, failing the whole scan.
func (s *FSScanner) loadExistingMedia(ctx context.Context, setID int64, setName string) (map[string]model.Media, error) {
	existing := make(map[string]model.Media)
	mediaList, err := s.store.ListMedia(ctx, repository.MediaFilter{
		SetID:          &setID,
		IncludeDeleted: true,
	})
	if err != nil {
		return nil, fmt.Errorf("list media for set %q: %w", setName, err)
	}
	for _, m := range mediaList {
		existing[m.RelPath] = m
	}
	return existing, nil
}

// reconcileOrphans soft-deletes media rows whose underlying file is no
// longer present on disk. seenRel is the set of relPaths produced by the
// current scan; any active media row in existing whose key is NOT in
// seenRel had its file deleted between scans, unless its directory was skipped.
// Soft-deleted rows are left alone so the soft-delete state survives the rescan.
func (s *FSScanner) reconcileOrphans(ctx context.Context, existing map[string]model.Media, seenRel map[string]struct{}, skipped map[string]error, setPath, setName string, ledger *identityLedger) {
	for relPath, media := range existing {
		if _, ok := seenRel[relPath]; ok {
			continue
		}
		if belowSkippedDirectory(filepath.Join(setPath, filepath.FromSlash(relPath)), skipped) {
			// Discovery could not establish whether this file still exists.
			continue
		}
		if media.DeletedAt != nil {
			// Already soft-deleted; nothing to reconcile.
			continue
		}
		if err := s.store.SoftDeleteMedia(ctx, media.ID); err != nil {
			s.log().Warn("scanner orphan soft-delete failed", "set", setName, "rel_path", relPath, "id", media.ID, "err", err)
			continue
		}
		if ledger != nil {
			ledger.noteMissing(media)
		}
		s.log().Info("scanner soft-deleted orphan", "set", setName, "rel_path", relPath, "id", media.ID)
	}
}

// reconcileVanishedSets soft-deletes the active media of sets of library r
// whose directory no longer exists: a set directory deleted or renamed
// between scans. It runs only after r was read and found to hold at least
// one set, so a disconnected mount never empties the library. A set
// directory that cannot be checked for any reason other than "does not
// exist", and ignored paths are left alone. Podcast sets (IsPodcast, e.g. a
// directory named "podcast") get no exemption: the podcast service that once
// owned their rows was removed, so nothing else would ever retire them.
func (s *FSScanner) reconcileVanishedSets(ctx context.Context, r scanRoot, visited map[string]bool, ledger *identityLedger) error {
	sets, err := s.store.ListSets(ctx)
	if err != nil {
		return fmt.Errorf("list sets: %w", err)
	}
	for _, set := range sets {
		if set.LibraryID != r.id || set.RootPath == "" || visited[set.RootPath] {
			continue
		}
		dir := filepath.Join(r.path, filepath.FromSlash(set.RootPath))
		if ignoredPath(dir, s.ignoredPaths) {
			continue
		}
		if _, err := s.fs.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
			continue
		}
		rows, err := s.store.ListMedia(ctx, repository.MediaFilter{SetID: &set.ID})
		if err != nil {
			return fmt.Errorf("list media for set %q: %w", set.Name, err)
		}
		for _, row := range rows {
			if row.DeletedAt != nil {
				continue
			}
			if err := s.store.SoftDeleteMedia(ctx, row.ID); err != nil {
				s.log().Warn("scanner vanished-set soft-delete failed", "set", set.Name, "id", row.ID, "err", err)
				continue
			}
			ledger.noteMissing(row)
		}
		if len(rows) > 0 {
			s.log().Info("scanner soft-deleted media of vanished set", "set", set.Name, "path", dir, "media", len(rows))
		}
	}
	return nil
}

// belowSkippedDirectory matches complete path components, so skipping "private"
// does not preserve missing files in a sibling named "private-old".
func belowSkippedDirectory(path string, skipped map[string]error) bool {
	for dir := range skipped {
		rel, err := filepath.Rel(dir, path)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// updateAudioThumbnails picks up Beets artwork added after a track was indexed,
// including a preferred cover replacing an older selection. Shared album art is
// read directly and never replaced or deleted by the scanner.
func (s *FSScanner) updateAudioThumbnails(ctx context.Context, mediaList []model.Media, coverImages map[string]string, setPath string, skipped map[string]error) {
	// Load references only when generated artwork might be removed. Most
	// rescans do not replace it, so they need no library-wide query.
	var referencesLoaded bool
	var refErr error
	references := make(map[string]int)
	sources := make(map[string]bool)
	for _, m := range mediaList {
		sources[filepath.Join(setPath, filepath.FromSlash(m.RelPath))] = true
	}
	for _, m := range mediaList {
		if m.Type != model.MediaTypeAudio || m.DeletedAt != nil {
			continue
		}
		source := filepath.Join(setPath, filepath.FromSlash(m.RelPath))
		if belowSkippedDirectory(source, skipped) {
			continue // the album's artwork could not be discovered reliably
		}
		candidate := findCoverImage(source, coverImages, setPath)
		if candidate == "" && m.ThumbnailPath != "" {
			// Preserve custom/generated artwork and paths whose accessibility
			// is unknown (for example an unreadable directory). Only a file
			// known to have disappeared should lose its reference.
			if _, err := s.fs.Stat(m.ThumbnailPath); !errors.Is(err, fs.ErrNotExist) {
				continue
			}
		}
		if candidate != m.ThumbnailPath {
			if !referencesLoaded && s.layout.Holds(m.ThumbnailPath, source) {
				// Include every set and trashed row: even a legacy cross-set
				// reference must keep its file. A failed lookup disables cleanup.
				var allMedia []model.Media
				allMedia, refErr = s.store.ListMedia(ctx, repository.MediaFilter{IncludeDeleted: true})
				referencesLoaded = true
				for _, row := range allMedia {
					references[row.ThumbnailPath]++
					sources[row.AbsPath] = true
				}
			}
			if err := s.store.UpdateMediaThumbnail(ctx, m.ID, candidate); err != nil {
				s.log().Warn("scanner failed to update thumbnail", "file", m.FileName, "err", err)
				continue
			}
			if referencesLoaded {
				references[m.ThumbnailPath]--
				references[candidate]++
			}
			// Only this track's generated thumbnail may be removed, once no
			// active or trashed row references it. Source artwork is never deleted.
			if refErr == nil && references[m.ThumbnailPath] == 0 && !sources[m.ThumbnailPath] && s.layout.Holds(m.ThumbnailPath, source) {
				if err := s.remover.Remove(m.ThumbnailPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
					s.log().Warn("scanner replaced audio thumbnail removal failed", "path", m.ThumbnailPath, "err", err)
				}
			}
		}
	}
}

// setScan carries the state of one set's scan between its phases.
type setScan struct {
	inventory bool
	ctx       context.Context
	id        int64
	name      string
	path      string
	// existing holds the set's rows as of the start of the scan, keyed by
	// relPath; soft-deleted rows are included.
	existing    map[string]model.Media
	coverImages map[string]string
	files       []string
	seenRel     map[string]struct{}
	skipped     map[string]error
	// stale holds the relPaths of the rows that get a thumbnail generated
	// in this scan, and why (see staleThumbnails).
	stale  map[string]staleKind
	ledger *identityLedger
}

// scanSetMode scans a single set in three phases: discoverSet finds the
// files and brings the already indexed rows up to date, probeAndStore probes
// and persists the new files, and finally audio tracks pick up cover images
// that appeared since they were indexed. inventory runs the same discovery
// without reconciling orphans.
func (s *FSScanner) scanSetMode(ctx context.Context, libraryID int64, root, setPath string, progress *model.ScanProgress, ledger *identityLedger, inventory bool) error {
	setID, setName, err := s.ensureSet(ctx, libraryID, root, setPath)
	if err != nil {
		return err
	}
	s.log().Info("scanner set started", "name", setName, "path", setPath)
	if progress != nil {
		progress.SetCurrentSet(setName)
	}

	existing, err := s.loadExistingMedia(ctx, setID, setName)
	if err != nil {
		return err
	}
	sc := &setScan{id: setID, name: setName, path: setPath, existing: existing, ledger: ledger, ctx: ctx, inventory: inventory}
	if err := s.discoverSet(ctx, sc, progress); err != nil {
		return fmt.Errorf("scan set %q: %w", setName, err)
	}
	newFiles, err := s.probeAndStore(ctx, sc, progress)
	if err != nil {
		return fmt.Errorf("scan set %q: %w", setName, err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !inventory {
		s.reconcileOrphans(ctx, sc.existing, sc.seenRel, sc.skipped, sc.path, sc.name, sc.ledger)
	} else {
		for rel, row := range sc.existing {
			if _, seen := sc.seenRel[rel]; seen && row.DeletedAt == nil && row.Music != nil && row.Music.InventoryPending {
				sc.ledger.noteCreated(row.ID)
			}
		}
		// Only genuinely absent sources from a fully processed set may enter
		// existing move matching. Unmatched rows remain active and untouched.
		for rel, row := range sc.existing {
			if _, seen := sc.seenRel[rel]; seen || row.DeletedAt != nil {
				continue
			}
			path := filepath.Join(sc.path, filepath.FromSlash(rel))
			if belowSkippedDirectory(path, sc.skipped) || ignoredPath(path, s.ignoredPaths) {
				continue
			}
			if _, err := s.fs.Stat(path); errors.Is(err, fs.ErrNotExist) {
				sc.ledger.noteMissing(row)
			}
		}
	}

	s.refreshAudioThumbnails(ctx, setID, sc.coverImages, setPath, sc.skipped)

	s.log().Info("scanner set completed", "name", setName, "existing_media", len(existing), "new_media", newFiles)
	return nil
}

// refreshAudioThumbnails keeps the row snapshot, reference checks and deletion
// under the same lock as regeneration, so it cannot delete a newly selected image.
func (s *FSScanner) refreshAudioThumbnails(ctx context.Context, setID int64, covers map[string]string, setPath string, skipped map[string]error) {
	if s.trashLock != nil {
		s.trashLock.Lock()
		defer s.trashLock.Unlock()
	}
	if ctx.Err() != nil {
		return
	}
	mediaList, err := s.store.ListMedia(ctx, repository.MediaFilter{SetID: &setID, IncludeDeleted: true})
	if err != nil {
		s.log().Warn("scanner failed to load audio artwork", "set_id", setID, "err", err)
		return
	}
	s.updateAudioThumbnails(ctx, mediaList, covers, setPath, skipped)
}

// discoverSet uses fileDiscoverer to collect the set's media files and
// cover images into sc, then reconciles the already indexed rows with what
// is on disk: rows whose file disappeared are soft-deleted, temporary
// thumbnail files of a killed generation are swept, and the rows whose
// thumbnail is stored under an older naming scheme, is missing or was never
// made are noted in sc.stale for probeAndStore to generate.
func (s *FSScanner) discoverSet(ctx context.Context, sc *setScan, progress *model.ScanProgress) error {
	disc := newFileDiscoverer(s.fs)
	disc.ctx, disc.ignored = sc.ctx, s.ignoredPaths
	sc.coverImages = disc.gatherCoverImages(sc.path)
	files, skipped, err := disc.Discover(sc.path)
	if err != nil {
		return err
	}
	for path, err := range skipped {
		s.log().Warn("scanner skipped unreadable directory", "set", sc.name, "path", path, "err", err)
	}
	sc.files = files
	sc.skipped = skipped

	// Build the set of relPaths we just saw on disk so reconcileOrphans
	// can soft-delete media rows whose files disappeared between scans.
	seenRel := make(map[string]struct{}, len(files))
	for _, p := range files {
		if rel, relErr := filepath.Rel(sc.path, p); relErr == nil {
			seenRel[filepath.ToSlash(rel)] = struct{}{}
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	sc.seenRel = seenRel

	if !sc.inventory {
		s.sweepStaleTemporaries(sc.path, files)
		sc.stale = staleThumbnails(sc.existing, seenRel, sc.path, s.fileExists, s.layout)
	}
	if len(sc.stale) > 0 {
		// old_names is the migration backlog and unreachable the rows of
		// an abandoned thumbnail cache; both reach zero once their
		// thumbnails can be generated. The other two can recur: files no
		// thumbnail can be made for are retried on every rescan.
		var counts [staleLost + 1]int
		for _, kind := range sc.stale {
			counts[kind]++
		}
		s.log().Info("scanner regenerating thumbnails", "set", sc.name,
			"old_names", counts[staleOldName], "missing", counts[staleMissing],
			"without", counts[staleNone], "unreachable", counts[staleLost])
	}

	if progress != nil {
		progress.AddFilesTotal(len(files))
	}
	return nil
}

// probeAndStore runs sc.files through the probe/persist pipeline and
// returns the number of media rows created. probeWorkers probe new files
// and regenerate stale thumbnails in parallel; a single scanWriter
// goroutine persists the results, because SQLite does not take concurrent
// writes. The first error cancels the rest.
func (s *FSScanner) probeAndStore(ctx context.Context, sc *setScan, progress *model.ScanProgress) (int32, error) {
	workers := min(max(s.workers, 1), 4)
	pathChan := make(chan string, workers*2)
	resultChan := make(chan fileResult, workers)

	scanCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	errChan := make(chan error, 1)
	var errOnce sync.Once
	sendErr := func(err error) {
		errOnce.Do(func() { errChan <- err; cancel() })
	}

	workerWg := s.startProbeWorkers(ctx, scanCtx, sc, workers, pathChan, resultChan, progress, sendErr)

	// scanWriter persists results sequentially to avoid SQLite write conflicts.
	thumbs := newThumbSwitcher(s.store, s.remover, s.log(), sc.existing, sc.files, s.layout)
	sw := newScanWriter(s.store, thumbs, s.log(), sc.ledger)
	var newFiles int32
	var writerWg sync.WaitGroup
	writerWg.Add(1)
	go func() {
		defer writerWg.Done()
		sw.run(ctx, scanCtx, resultChan, sc.name, sc.path, &newFiles, sendErr)
	}()

	feedPaths(scanCtx, sc.files, pathChan)

	// Wait for workers to finish, then close the result channel so the
	// writer exits, and wait for it to drain all results.
	workerWg.Wait()
	close(resultChan)
	writerWg.Wait()

	select {
	case err := <-errChan:
		return newFiles, err
	default:
		return newFiles, nil
	}
}

// startProbeWorkers launches n probeWorker goroutines that probe the paths
// arriving on pathChan concurrently and send their results to resultChan.
// The returned WaitGroup is done once pathChan is closed and drained.
func (s *FSScanner) startProbeWorkers(
	ctx, scanCtx context.Context,
	sc *setScan,
	n int,
	pathChan <-chan string,
	resultChan chan<- fileResult,
	progress *model.ScanProgress,
	sendErr func(error),
) *sync.WaitGroup {
	pw := newProbeWorker(s.prober, s.thumbMkr, s.fs, s.clock, s.log(), sc.stale)
	pw.inventory = sc.inventory
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			pw.run(ctx, scanCtx, pathChan, resultChan, sc.path, sc.id, sc.name, sc.existing, sc.coverImages, progress, sendErr)
		}()
	}
	return &wg
}

// feedPaths sends files to the worker pool and closes pathChan, which lets
// the workers return. It stops early once scanCtx is cancelled.
func feedPaths(scanCtx context.Context, files []string, pathChan chan<- string) {
	defer close(pathChan)
	for _, path := range files {
		select {
		case pathChan <- path:
		case <-scanCtx.Done():
			return
		}
	}
}

// collectFiles walks the set and returns the absolute paths of all supported media files.
// Kept for backward compatibility with existing tests that call it directly.
func (s *FSScanner) collectFiles(setPath string) ([]string, error) {
	files, _, err := newFileDiscoverer(s.fs).Discover(setPath)
	return files, err
}

func findCoverImage(filePath string, coverImages map[string]string, setPath string) string {
	for dir := filepath.Dir(filePath); len(dir) >= len(setPath); dir = filepath.Dir(dir) {
		if coverRel, ok := coverImages[dir]; ok {
			return filepath.Join(setPath, coverRel)
		}
		if dir == setPath {
			break
		}
	}
	return ""
}
