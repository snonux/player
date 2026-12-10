package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"git.buetow.org/player/player-server/internal/clock"
	"git.buetow.org/player/player-server/internal/model"
	"git.buetow.org/player/player-server/internal/repository"
)

// mergeFixture is a file-backed store holding one unresolved conflict:
// keep ("old.mp3", the missing row with history) and cand ("new.mp3", the
// temporary scan row). The file lets a second connection inject failures.
type mergeFixture struct {
	store      *repository.SQLite
	path       string
	keep, cand int64
	conflictID int64
}

func newMergeFixture(t *testing.T) mergeFixture {
	t.Helper()
	path := filepath.Join(t.TempDir(), "merge.db")
	store, err := repository.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	set, err := store.CreateSet(ctx, &model.Set{Name: "Music", RootPath: "/music", CreatedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	f := mergeFixture{store: store, path: path}
	for _, row := range []struct {
		name string
		id   *int64
	}{{"old.mp3", &f.keep}, {"new.mp3", &f.cand}} {
		id, err := store.CreateMedia(ctx, &model.Media{SetID: set, Type: model.MediaTypeAudio, FileName: row.name, AbsPath: "/music/" + row.name, RelPath: row.name, CreatedAt: now})
		if err != nil {
			t.Fatal(err)
		}
		*row.id = id
	}
	if err := store.RecordMusicIdentityConflicts(ctx, []model.MusicIdentityConflict{{
		LibraryID: set, MissingMediaID: f.keep, CandidateMediaIDs: fmt.Sprintf("[%d]", f.cand),
		MissingPath: "old.mp3", Reason: "ambiguous", CreatedAt: now,
	}}); err != nil {
		t.Fatal(err)
	}
	list, err := store.ListMusicIdentityConflicts(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %v, %v", list, err)
	}
	f.conflictID = list[0].ID
	return f
}

// exec runs one statement on a second connection to the same database file,
// outside the store, so tests can add or drop failure-injecting triggers.
func (f mergeFixture) exec(t *testing.T, query string) {
	t.Helper()
	db, err := sql.Open("sqlite", f.path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(query); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

// Resolve merge must be all or nothing: when the kept-row update fails after
// the candidate delete, the candidate row, the kept row's path and the
// unresolved conflict must all be as before, and a retry must finish.
func TestMusicIdentityResolve_MergeFailureLeavesConflictRetryable(t *testing.T) {
	f := newMergeFixture(t)
	ctx := context.Background()
	svc := NewMusicIdentityService(f.store, clock.RealClock{})
	f.exec(t, fmt.Sprintf(`CREATE TRIGGER fail_keep BEFORE UPDATE ON media WHEN OLD.id = %d BEGIN SELECT RAISE(ABORT, 'injected kept-row failure'); END`, f.keep))

	if err := svc.Resolve(ctx, f.conflictID, "merge", f.cand); err == nil {
		t.Fatal("Resolve with failing kept-row update succeeded")
	}
	cand, err := f.store.GetMediaByIDAny(ctx, f.cand)
	if err != nil || cand == nil {
		t.Fatalf("candidate row must survive a failed merge: %+v, %v", cand, err)
	}
	keep, err := f.store.GetMediaByIDAny(ctx, f.keep)
	if err != nil || keep == nil || keep.RelPath != "old.mp3" {
		t.Fatalf("kept row must keep its old path: %+v, %v", keep, err)
	}
	if c, err := f.store.GetMusicIdentityConflict(ctx, f.conflictID); err != nil || c == nil || c.ResolvedAt != nil {
		t.Fatalf("conflict must stay unresolved: %+v, %v", c, err)
	}

	f.exec(t, `DROP TRIGGER fail_keep`)
	if err := svc.Resolve(ctx, f.conflictID, "merge", f.cand); err != nil {
		t.Fatalf("retry Resolve: %v", err)
	}
	assertMerged(t, f, fmt.Sprintf("merge:%d", f.cand))
}

// A failure while marking the conflict resolved must undo the delete and the
// path update as well, so the conflict still describes the database.
func TestMusicIdentityResolve_ResolveFailureRollsBackMerge(t *testing.T) {
	f := newMergeFixture(t)
	ctx := context.Background()
	svc := NewMusicIdentityService(f.store, clock.RealClock{})
	f.exec(t, `CREATE TRIGGER fail_resolve BEFORE UPDATE ON music_identity_conflicts BEGIN SELECT RAISE(ABORT, 'injected resolve failure'); END`)

	if err := svc.Resolve(ctx, f.conflictID, "merge", f.cand); err == nil {
		t.Fatal("Resolve with failing conflict update succeeded")
	}
	if cand, err := f.store.GetMediaByIDAny(ctx, f.cand); err != nil || cand == nil {
		t.Fatalf("candidate row must survive: %+v, %v", cand, err)
	}
	if keep, err := f.store.GetMediaByIDAny(ctx, f.keep); err != nil || keep == nil || keep.RelPath != "old.mp3" {
		t.Fatalf("kept row must keep its old path: %+v, %v", keep, err)
	}
}

// A merge interrupted by an older release can have deleted the candidate and
// moved the kept row without marking the conflict. A retry only marks it.
func TestMusicIdentityResolve_RetryAfterCompletedMoveOnlyResolves(t *testing.T) {
	f := newMergeFixture(t)
	ctx := context.Background()
	keep, err := f.store.GetMediaByIDAny(ctx, f.keep)
	if err != nil || keep == nil {
		t.Fatal(keep, err)
	}
	if err := f.store.HardDeleteMedia(ctx, f.cand); err != nil {
		t.Fatal(err)
	}
	keep.RelPath, keep.FileName, keep.AbsPath = "new.mp3", "new.mp3", "/music/new.mp3"
	if err := f.store.UpdateMedia(ctx, keep); err != nil {
		t.Fatal(err)
	}

	svc := NewMusicIdentityService(f.store, clock.RealClock{})
	if err := svc.Resolve(ctx, f.conflictID, "merge", f.cand); err != nil {
		t.Fatalf("Resolve after completed move: %v", err)
	}
	assertMerged(t, f, fmt.Sprintf("merge:%d", f.cand))
}

// When the candidate is gone but the kept row never moved, the conflict
// cannot be repaired: Resolve reports it missing and leaves it unresolved.
func TestMusicIdentityResolve_CandidateGoneKeepUnmovedNotFound(t *testing.T) {
	f := newMergeFixture(t)
	ctx := context.Background()
	if err := f.store.HardDeleteMedia(ctx, f.cand); err != nil {
		t.Fatal(err)
	}
	svc := NewMusicIdentityService(f.store, clock.RealClock{})
	if err := svc.Resolve(ctx, f.conflictID, "merge", f.cand); !errors.Is(err, ErrIdentityConflictNotFound) {
		t.Fatalf("Resolve err = %v, want ErrIdentityConflictNotFound", err)
	}
	if c, err := f.store.GetMusicIdentityConflict(ctx, f.conflictID); err != nil || c == nil || c.ResolvedAt != nil {
		t.Fatalf("conflict must stay unresolved: %+v, %v", c, err)
	}
}

func assertMerged(t *testing.T, f mergeFixture, resolution string) {
	t.Helper()
	ctx := context.Background()
	if cand, err := f.store.GetMediaByIDAny(ctx, f.cand); err != nil || cand != nil {
		t.Fatalf("candidate must be gone after merge: %+v, %v", cand, err)
	}
	keep, err := f.store.GetMediaByIDAny(ctx, f.keep)
	if err != nil || keep == nil || keep.RelPath != "new.mp3" || keep.AbsPath != "/music/new.mp3" {
		t.Fatalf("kept row must adopt the new path: %+v, %v", keep, err)
	}
	c, err := f.store.GetMusicIdentityConflict(ctx, f.conflictID)
	if err != nil || c == nil || c.ResolvedAt == nil || c.Resolution != resolution {
		t.Fatalf("conflict must be resolved as %q: %+v, %v", resolution, c, err)
	}
}
