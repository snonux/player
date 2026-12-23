package repository

import (
	"context"
	"reflect"
	"testing"
	"time"

	"git.buetow.org/player/player-server/internal/model"
)

// TestMusicListeningForMatchesList: the one-item read reports what the
// whole-history read reports for that item, and zero for an unplayed one.
func TestMusicListeningForMatchesList(t *testing.T) {
	ctx := context.Background()
	s, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	now := time.Now().UTC()
	user, _ := s.CreateUser(ctx, &model.User{Username: "u", PasswordHash: "x", CreatedAt: now})
	set, _ := s.CreateSet(ctx, &model.Set{Name: "s", RootPath: "/s", CreatedAt: now})
	played, _ := s.CreateMedia(ctx, &model.Media{SetID: set, RelPath: "a.mp3", FileName: "a.mp3", AbsPath: "/s/a.mp3", Type: model.MediaTypeAudio, CreatedAt: now})
	unplayed, _ := s.CreateMedia(ctx, &model.Media{SetID: set, RelPath: "b.mp3", FileName: "b.mp3", AbsPath: "/s/b.mp3", Type: model.MediaTypeAudio, CreatedAt: now})
	for i, ms := range []int64{1000, 5000} {
		if err := mergeMusicPlay(ctx, s.db, user, played, model.SyncedMusicPlay{ID: string(rune('a' + i)), ObservedMS: ms}); err != nil {
			t.Fatal(err)
		}
	}
	all, err := s.ListMusicListening(ctx, user)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{played, unplayed} {
		one, err := s.MusicListeningFor(ctx, user, id)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(one, all[id]) {
			t.Fatalf("media %d: one %+v, list %+v", id, one, all[id])
		}
	}
	if all[played].PersonalPlayCount != 2 {
		t.Fatalf("plays = %d, want 2", all[played].PersonalPlayCount)
	}
}
