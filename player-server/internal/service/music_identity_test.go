package service

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"git.buetow.org/player/player-server/internal/clock"
	"git.buetow.org/player/player-server/internal/model"
	"git.buetow.org/player/player-server/internal/repository"
)

// Resolve must refuse to merge a media id the conflict does not name, even
// when that row exists, so a stale or forged candidate id cannot adopt an
// unrelated file into the kept song.
func TestMusicIdentityResolve_RefusesForeignCandidate(t *testing.T) {
	store, err := repository.Open(":memory:")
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
	ids := map[string]int64{}
	for _, name := range []string{"old.mp3", "cand.mp3", "other.mp3"} {
		id, err := store.CreateMedia(ctx, &model.Media{SetID: set, Type: model.MediaTypeAudio, FileName: name, AbsPath: "/music/" + name, RelPath: name, CreatedAt: now})
		if err != nil {
			t.Fatal(err)
		}
		ids[name] = id
	}
	if err := store.RecordMusicIdentityConflicts(ctx, []model.MusicIdentityConflict{{
		LibraryID: set, MissingMediaID: ids["old.mp3"], CandidateMediaIDs: fmt.Sprintf("[%d]", ids["cand.mp3"]),
		MissingPath: "old.mp3", Reason: "ambiguous", CreatedAt: now,
	}}); err != nil {
		t.Fatal(err)
	}
	list, err := store.ListMusicIdentityConflicts(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %v, %v", list, err)
	}

	svc := NewMusicIdentityService(store, clock.RealClock{})
	err = svc.Resolve(ctx, list[0].ID, "merge", ids["other.mp3"])
	if !errors.Is(err, ErrIdentityConflictBadAction) {
		t.Fatalf("Resolve foreign candidate err = %v, want ErrIdentityConflictBadAction", err)
	}
	c, err := store.GetMusicIdentityConflict(ctx, list[0].ID)
	if err != nil || c == nil || c.ResolvedAt != nil {
		t.Fatalf("conflict must stay unresolved: %+v, %v", c, err)
	}
}
