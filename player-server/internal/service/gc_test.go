package service

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"git.buetow.org/player/player-server/internal/clock"
	"git.buetow.org/player/player-server/internal/model"
	"git.buetow.org/player/player-server/internal/repository"
)

func TestGCWorker_RunOnce(t *testing.T) {
	now := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	tmpDir := t.TempDir()

	// Create two files.
	oldFile := filepath.Join(tmpDir, "old.mp4")
	err := os.WriteFile(oldFile, []byte("old"), 0o644)
	if err != nil {
		t.Fatalf("write file: %v", err)
	}
	newFile := filepath.Join(tmpDir, "new.mp4")
	err = os.WriteFile(newFile, []byte("new"), 0o644)
	if err != nil {
		t.Fatalf("write file: %v", err)
	}

	deletedAtOld := now.Add(-8 * 24 * time.Hour)
	deletedAtNew := now.Add(-1 * 24 * time.Hour)

	var hardDeleted int64
	store := &repository.MockStore{
		MediaRepo: repository.MockMediaRepo{
			ListDeletedMediaFunc: func(ctx context.Context) ([]model.Media, error) {
				return []model.Media{
					{ID: 1, AbsPath: oldFile, DeletedAt: &deletedAtOld},
					{ID: 2, AbsPath: newFile, DeletedAt: &deletedAtNew},
				}, nil
			},
			HardDeleteMediaFunc: func(ctx context.Context, id int64) error {
				hardDeleted = id
				return nil
			},
		},
	}

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	w := NewGCWorker(store, &clock.MockClock{T: now}, tmpDir, time.Minute, logger).WithAge(7 * 24 * time.Hour)
	w.RunOnce()

	if _, err := os.Stat(oldFile); !os.IsNotExist(err) {
		t.Fatal("expected old file to be deleted")
	}
	if _, err := os.Stat(newFile); err != nil {
		t.Fatal("expected new file to still exist")
	}
	if hardDeleted != 1 {
		t.Fatalf("expected hard delete id=1, got %d", hardDeleted)
	}
}

func TestGCWorker_PreservesGeneratedCover(t *testing.T) {
	now := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	root := t.TempDir()
	cover := filepath.Join(root, "set", ".cover.jpg")
	nestedCover := filepath.Join(root, "set", "album", ".cover.jpg")
	media := filepath.Join(root, "set", "photo.jpg")
	if err := os.MkdirAll(filepath.Dir(nestedCover), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{cover, nestedCover, media} {
		if err := os.WriteFile(path, []byte("image"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	deletedAt := now.Add(-8 * 24 * time.Hour)
	var deletedIDs []int64
	store := &repository.MockStore{MediaRepo: repository.MockMediaRepo{
		ListDeletedMediaFunc: func(context.Context) ([]model.Media, error) {
			return []model.Media{
				{ID: 1, RelPath: ".cover.jpg", AbsPath: cover, DeletedAt: &deletedAt},
				{ID: 2, RelPath: "photo.jpg", AbsPath: media, DeletedAt: &deletedAt},
				{ID: 3, RelPath: "album/.cover.jpg", AbsPath: nestedCover, DeletedAt: &deletedAt},
			}, nil
		},
		HardDeleteMediaFunc: func(_ context.Context, id int64) error {
			deletedIDs = append(deletedIDs, id)
			return nil
		},
	}}
	w := NewGCWorker(store, &clock.MockClock{T: now}, root, time.Minute, nil).WithAge(7 * 24 * time.Hour)
	if err := w.RunOnce(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(cover); err != nil {
		t.Fatalf("generated cover should remain after GC: %v", err)
	}
	if _, err := os.Stat(nestedCover); err != nil {
		t.Fatalf("generated folder cover should remain after GC: %v", err)
	}
	if _, err := os.Stat(media); !os.IsNotExist(err) {
		t.Fatalf("ordinary deleted media should be removed, stat err = %v", err)
	}
	if len(deletedIDs) != 3 || deletedIDs[0] != 1 || deletedIDs[1] != 2 || deletedIDs[2] != 3 {
		t.Fatalf("hard-deleted row IDs = %v, want [1 2 3]", deletedIDs)
	}
}

func TestGCWorker_FileRemovedBeforeDBHardDelete(t *testing.T) {
	now := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	tmpDir := t.TempDir()

	file := filepath.Join(tmpDir, "old.mp4")
	if err := os.WriteFile(file, []byte("old"), 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}

	deletedAt := now.Add(-8 * 24 * time.Hour)
	checkedOrdering := false
	store := &repository.MockStore{
		MediaRepo: repository.MockMediaRepo{
			ListDeletedMediaFunc: func(ctx context.Context) ([]model.Media, error) {
				return []model.Media{
					{ID: 1, AbsPath: file, DeletedAt: &deletedAt},
				}, nil
			},
			HardDeleteMediaFunc: func(ctx context.Context, id int64) error {
				if _, err := os.Stat(file); !os.IsNotExist(err) {
					t.Fatalf("expected file to be removed before hard-deleting DB record")
				}
				checkedOrdering = true
				return nil
			},
		},
	}

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	w := NewGCWorker(store, &clock.MockClock{T: now}, tmpDir, time.Minute, logger).WithAge(7 * 24 * time.Hour)
	w.RunOnce()

	if !checkedOrdering {
		t.Fatal("expected hard delete ordering check to run")
	}
}

func TestGCWorker_SkipsDBHardDeleteWhenFileRemoveFails(t *testing.T) {
	now := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	tmpDir := t.TempDir()

	file := filepath.Join(tmpDir, "old.mp4")
	// A non-empty directory produces ENOTEMPTY, not a read-only error.
	if err := os.Mkdir(file, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(file, "child"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}

	deletedAt := now.Add(-8 * 24 * time.Hour)
	var hardDeleteCalled bool
	store := &repository.MockStore{
		MediaRepo: repository.MockMediaRepo{
			ListDeletedMediaFunc: func(ctx context.Context) ([]model.Media, error) {
				return []model.Media{
					{ID: 1, AbsPath: file, DeletedAt: &deletedAt},
				}, nil
			},
			HardDeleteMediaFunc: func(ctx context.Context, id int64) error {
				hardDeleteCalled = true
				return nil
			},
		},
	}

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	w := NewGCWorker(store, &clock.MockClock{T: now}, tmpDir, time.Minute, logger).WithAge(7 * 24 * time.Hour)
	w.RunOnce()

	if hardDeleteCalled {
		t.Fatal("expected HardDeleteMedia to not be called when file removal fails")
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("expected file to remain when file removal fails: %v", err)
	}
}

func TestGCWorker_StartStop(t *testing.T) {
	now := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	tmpDir := t.TempDir()

	deletedAt := now.Add(-8 * 24 * time.Hour)
	file := filepath.Join(tmpDir, "gone.mp4")
	os.WriteFile(file, []byte("data"), 0o644)

	var called bool
	store := &repository.MockStore{
		MediaRepo: repository.MockMediaRepo{
			ListDeletedMediaFunc: func(ctx context.Context) ([]model.Media, error) {
				called = true
				return []model.Media{
					{ID: 1, AbsPath: file, DeletedAt: &deletedAt},
				}, nil
			},
			HardDeleteMediaFunc: func(ctx context.Context, id int64) error {
				return nil
			},
		},
	}

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	w := NewGCWorker(store, &clock.MockClock{T: now}, tmpDir, 10*time.Millisecond, logger).WithAge(7 * 24 * time.Hour)
	tickCh := make(chan time.Time, 1)
	runDoneCh := make(chan struct{}, 1)
	w.tickCh = tickCh
	w.runDoneCh = runDoneCh
	w.Start()
	tickCh <- now
	select {
	case <-runDoneCh:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for gc run")
	}
	w.Stop()

	if !called {
		t.Fatal("expected gc run to be called")
	}
}

func TestGCWorker_RecoversPanicAndContinues(t *testing.T) {
	now := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	var calls int
	store := &repository.MockStore{
		MediaRepo: repository.MockMediaRepo{
			ListDeletedMediaFunc: func(ctx context.Context) ([]model.Media, error) {
				calls++
				if calls == 1 {
					panic("list deleted panic")
				}
				return nil, nil
			},
		},
	}

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	w := NewGCWorker(store, &clock.MockClock{T: now}, "/tmp", time.Minute, logger)
	tickCh := make(chan time.Time, 2)
	runDoneCh := make(chan struct{}, 2)
	w.tickCh = tickCh
	w.runDoneCh = runDoneCh
	w.Start()
	defer w.Stop()

	tickCh <- now
	select {
	case <-runDoneCh:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for recovered gc run")
	}

	tickCh <- now
	select {
	case <-runDoneCh:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for gc run after panic")
	}
	if calls != 3 {
		t.Fatalf("expected gc worker to continue after panic, got %d calls", calls)
	}
}

func TestGCWorker_ListDeletedError(t *testing.T) {
	now := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	store := &repository.MockStore{
		MediaRepo: repository.MockMediaRepo{
			ListDeletedMediaFunc: func(ctx context.Context) ([]model.Media, error) {
				return nil, errors.New("boom")
			},
		},
	}

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	w := NewGCWorker(store, &clock.MockClock{T: now}, "/tmp", time.Minute, logger)
	w.RunOnce()
}

func TestGCWorker_StopBeforeStart(t *testing.T) {
	now := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	w := NewGCWorker(&repository.MockStore{}, &clock.MockClock{T: now}, "/tmp", time.Minute, logger)
	w.Stop() // must not panic
}

func TestGCWorker_DoubleStop(t *testing.T) {
	now := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	w := NewGCWorker(&repository.MockStore{}, &clock.MockClock{T: now}, "/tmp", time.Minute, logger)
	w.Start()
	w.Stop()
	w.Stop() // must not panic
}

// TestGCWorker_DoubleStartIdempotent verifies that calling Start more than
// once does not spawn additional goroutines. Each spawned worker increments
// wg by 1; we drain a single tick and assert only one run happens, then Stop
// must return promptly (would deadlock on wg.Wait if extra goroutines existed
// without their own stop signal handling).
func TestGCWorker_DoubleStartIdempotent(t *testing.T) {
	now := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	var runCount int32
	store := &repository.MockStore{
		MediaRepo: repository.MockMediaRepo{
			ListDeletedMediaFunc: func(ctx context.Context) ([]model.Media, error) {
				atomic.AddInt32(&runCount, 1)
				return nil, nil
			},
		},
	}

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	w := NewGCWorker(store, &clock.MockClock{T: now}, "/tmp", time.Minute, logger)
	tickCh := make(chan time.Time, 4)
	runDoneCh := make(chan struct{}, 4)
	w.tickCh = tickCh
	w.runDoneCh = runDoneCh

	// Call Start multiple times: only the first should spawn a goroutine.
	w.Start()
	w.Start()
	w.Start()

	// A single tick must produce exactly one run; if extra goroutines were
	// spawned they would also pick up ticks from the same channel.
	tickCh <- now
	select {
	case <-runDoneCh:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for gc run")
	}

	// No additional runs should be pending.
	select {
	case <-runDoneCh:
		t.Fatal("unexpected extra run from duplicate Start")
	case <-time.After(50 * time.Millisecond):
	}

	w.Stop()

	if got := atomic.LoadInt32(&runCount); got != 2 {
		t.Fatalf("expected startup and one tick (2 runs), got %d", got)
	}
}

func TestGCWorker_RelPathFallback(t *testing.T) {
	now := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	tmpDir := t.TempDir()

	rel := "song.mp3"
	sourceRel := "music/song.mp3"
	dir := filepath.Join(tmpDir, filepath.Dir(sourceRel))
	os.MkdirAll(dir, 0o755)
	fpath := filepath.Join(tmpDir, sourceRel)
	os.WriteFile(fpath, []byte("data"), 0o644)

	deletedAt := now.Add(-8 * 24 * time.Hour)
	var hardDeleted int64
	store := &repository.MockStore{
		SetRepo: repository.MockSetRepo{GetSetByIDFunc: func(context.Context, int64) (*model.Set, error) { return &model.Set{ID: 1, RootPath: "music"}, nil }},
		MediaRepo: repository.MockMediaRepo{
			ListDeletedMediaFunc: func(ctx context.Context) ([]model.Media, error) {
				return []model.Media{
					{ID: 5, SetID: 1, RelPath: rel, AbsPath: "", DeletedAt: &deletedAt},
				}, nil
			},
			HardDeleteMediaFunc: func(ctx context.Context, id int64) error {
				hardDeleted = id
				return nil
			},
		},
	}

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	w := NewGCWorker(store, &clock.MockClock{T: now}, tmpDir, time.Minute, logger).WithAge(7 * 24 * time.Hour)
	w.RunOnce()

	if hardDeleted != 5 {
		t.Fatalf("expected hard delete id=5, got %d", hardDeleted)
	}
	if _, err := os.Stat(fpath); !os.IsNotExist(err) {
		t.Fatal("expected file to be deleted")
	}
}

func TestGCWorker_WithInterval(t *testing.T) {
	now := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	w := NewGCWorker(&repository.MockStore{}, &clock.MockClock{T: now}, "/tmp", time.Minute, logger).WithInterval(2 * time.Minute)
	if w.interval != 2*time.Minute {
		t.Fatalf("expected interval 2m, got %v", w.interval)
	}
}

func TestGCWorker_RunOnce_NotStarted(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	w := NewGCWorker(&repository.MockStore{}, &clock.MockClock{}, "/tmp", 0, logger)
	err := w.RunOnce()
	if err == nil {
		t.Fatal("expected error when interval is 0")
	}
}
