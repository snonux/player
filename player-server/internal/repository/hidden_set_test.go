package repository

import (
	"context"
	"testing"
	"time"

	"git.buetow.org/player/player-server/internal/model"
)

func TestSQLite_HiddenSets(t *testing.T) {
	s := newTestStore(t)
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	alice, err := s.CreateUser(ctx, &model.User{Username: "alice", PasswordHash: "h", CreatedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	bob, err := s.CreateUser(ctx, &model.User{Username: "bob", PasswordHash: "h", CreatedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	movies, err := s.CreateSet(ctx, &model.Set{Name: "Movies", RootPath: "movies", CreatedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	music, err := s.CreateSet(ctx, &model.Set{Name: "Music", RootPath: "music", CreatedAt: now})
	if err != nil {
		t.Fatal(err)
	}

	if err := s.SetSetHidden(ctx, alice, movies, true); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSetHidden(ctx, alice, movies, true); err != nil {
		t.Fatal(err)
	}
	aliceHidden, err := s.ListHiddenSetIDs(ctx, alice)
	if err != nil {
		t.Fatal(err)
	}
	if len(aliceHidden) != 1 || aliceHidden[0] != movies {
		t.Fatalf("alice hidden = %v, want [%d]", aliceHidden, movies)
	}
	bobHidden, err := s.ListHiddenSetIDs(ctx, bob)
	if err != nil {
		t.Fatal(err)
	}
	if len(bobHidden) != 0 {
		t.Fatalf("bob hidden = %v, want none", bobHidden)
	}

	if err := s.SetSetHidden(ctx, alice, movies, false); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSetHidden(ctx, alice, movies, false); err != nil {
		t.Fatal(err)
	}
	aliceHidden, err = s.ListHiddenSetIDs(ctx, alice)
	if err != nil {
		t.Fatal(err)
	}
	if len(aliceHidden) != 0 {
		t.Fatalf("after show, alice hidden = %v", aliceHidden)
	}

	if err := s.SetSetHidden(ctx, alice, music, true); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteSet(ctx, music); err != nil {
		t.Fatal(err)
	}
	aliceHidden, err = s.ListHiddenSetIDs(ctx, alice)
	if err != nil {
		t.Fatal(err)
	}
	if len(aliceHidden) != 0 {
		t.Fatalf("deleted set still hidden: %v", aliceHidden)
	}

	if err := s.SetSetHidden(ctx, alice, movies, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`PRAGMA foreign_keys = OFF`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DELETE FROM sets WHERE id = ?`, movies); err != nil {
		t.Fatal(err)
	}
	if err := removeOrphanRows(s.db); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM hidden_sets WHERE set_id = ?`, movies).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Fatalf("orphan hidden rows = %d, want 0", left)
	}

	if _, err := s.db.Exec(`PRAGMA foreign_keys = ON`); err != nil {
		t.Fatal(err)
	}
	again, err := s.CreateSet(ctx, &model.Set{Name: "Again", RootPath: "again", CreatedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetSetHidden(ctx, bob, again, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`PRAGMA foreign_keys = OFF`); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteUser(ctx, bob); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM hidden_sets WHERE user_id = ?`, bob).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Fatalf("deleted user still hides %d sets", left)
	}
}
