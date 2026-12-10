package repository

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"git.buetow.org/player/player-server/internal/model"
)

// seedIdentityConflict stores a missing song plus two candidates (the first
// soft-deleted) and one unresolved conflict naming the candidates in that order.
func seedIdentityConflict(t *testing.T, s *SQLite) (trashed, live int64) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	set, err := s.CreateSet(ctx, &model.Set{Name: "Music", RootPath: "/music", CreatedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	mk := func(name string) int64 {
		id, err := s.CreateMedia(ctx, &model.Media{SetID: set, Type: model.MediaTypeAudio, FileName: name, AbsPath: "/music/" + name, RelPath: name, CreatedAt: now})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	missing := mk("old.mp3")
	trashed = mk("trashed.mp3")
	live = mk("live.mp3")
	if err := s.SoftDeleteMedia(ctx, trashed); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal([]int64{trashed, live})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RecordMusicIdentityConflicts(ctx, []model.MusicIdentityConflict{{
		LibraryID: set, MissingMediaID: missing, CandidateMediaIDs: string(raw),
		MissingPath: "old.mp3", Reason: "ambiguous", CreatedAt: now,
	}}); err != nil {
		t.Fatal(err)
	}
	return trashed, live
}

// A trashed candidate must keep its slot (empty path) so clients that pair
// candidate_paths with candidate_media_ids by index never label the live
// candidate's merge action with another file's path, or vice versa.
func TestListMusicIdentityConflicts_PathSlotPerCandidate(t *testing.T) {
	s := newTestStore(t)
	t.Cleanup(func() { _ = s.Close() })
	seedIdentityConflict(t, s)

	list, err := s.ListMusicIdentityConflicts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("conflicts = %d, want 1", len(list))
	}
	got := list[0].CandidatePaths
	if len(got) != 2 || got[0] != "" || got[1] != "live.mp3" {
		t.Fatalf("candidate paths = %q, want [\"\" \"live.mp3\"]", got)
	}
}

// Malformed candidate JSON yields no paths rather than failing the whole list.
func TestListMusicIdentityConflicts_MalformedIDs(t *testing.T) {
	s := newTestStore(t)
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()
	if err := s.RecordMusicIdentityConflicts(ctx, []model.MusicIdentityConflict{{
		MissingMediaID: 1, CandidateMediaIDs: "not json", CreatedAt: time.Now().UTC(),
	}}); err != nil {
		t.Fatal(err)
	}
	list, err := s.ListMusicIdentityConflicts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || len(list[0].CandidatePaths) != 0 {
		t.Fatalf("list = %+v, want one conflict without paths", list)
	}
}

// A lookup failure other than "not found" must surface instead of silently
// dropping the slot.
func TestListMusicIdentityConflicts_LookupError(t *testing.T) {
	s := newTestStore(t)
	t.Cleanup(func() { _ = s.Close() })
	seedIdentityConflict(t, s)
	if _, err := s.db.Exec(`ALTER TABLE media RENAME TO media_gone`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ListMusicIdentityConflicts(context.Background()); err == nil {
		t.Fatal("want error when candidate media lookup fails")
	}
}

// A merge whose kept row no longer exists must fail and roll back the
// candidate delete and the conflict mark, not commit a half merge.
func TestMergeMusicIdentity_MissingKeptRowRollsBack(t *testing.T) {
	s := newTestStore(t)
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()
	_, live := seedIdentityConflict(t, s)
	list, err := s.ListMusicIdentityConflicts(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %v, %v", list, err)
	}
	cand, err := s.GetMediaByIDAny(ctx, live)
	if err != nil || cand == nil {
		t.Fatal(cand, err)
	}
	ghost := *cand
	ghost.ID = 99999
	err = s.MergeMusicIdentity(ctx, MusicIdentityMerge{
		Keep: ghost, CandidateID: live, ConflictID: list[0].ID,
		Resolution: "merge", ResolvedAt: time.Now().UTC(),
	})
	if err == nil {
		t.Fatal("merge into a missing kept row succeeded")
	}
	if m, err := s.GetMediaByIDAny(ctx, live); err != nil || m == nil {
		t.Fatalf("candidate must survive: %+v, %v", m, err)
	}
	if c, err := s.GetMusicIdentityConflict(ctx, list[0].ID); err != nil || c == nil || c.ResolvedAt != nil {
		t.Fatalf("conflict must stay unresolved: %+v, %v", c, err)
	}
}
