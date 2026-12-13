package service

import (
	"context"
	"errors"
	"testing"

	"git.buetow.org/player/player-server/internal/model"
	"git.buetow.org/player/player-server/internal/repository"
)

func TestBrowse_ListSetsKeepsHiddenSets(t *testing.T) {
	ctx := context.Background()
	store := &repository.MockStore{
		UserRepo: repository.MockUserRepo{
			GetUserByIDFunc: func(context.Context, int64) (*model.User, error) {
				return &model.User{ID: 1, IsAdmin: true}, nil
			},
		},
		SetRepo: repository.MockSetRepo{
			ListSetsFunc: func(context.Context) ([]model.Set, error) {
				return []model.Set{{ID: 1, Name: "Movies"}, {ID: 2, Name: "Music"}}, nil
			},
		},
		HiddenSetRepo: repository.MockHiddenSetRepo{
			ListHiddenSetIDsFunc: func(context.Context, int64) ([]int64, error) {
				return []int64{2}, nil
			},
		},
	}
	sets, err := NewBrowseService(store, newMockClock(), "/tmp/media", NewAccessHelper(store)).ListSets(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(sets) != 2 || sets[0].Hidden || !sets[1].Hidden {
		t.Fatalf("sets = %+v, want both rows and only Music hidden", sets)
	}
}

func TestBrowse_SetSetHidden(t *testing.T) {
	ctx := context.Background()
	var calls []bool
	store := &repository.MockStore{
		UserRepo: repository.MockUserRepo{
			GetUserByIDFunc: func(context.Context, int64) (*model.User, error) {
				return &model.User{ID: 7, IsAdmin: true}, nil
			},
		},
		SetRepo: repository.MockSetRepo{
			GetSetByIDFunc: func(context.Context, int64) (*model.Set, error) {
				return &model.Set{ID: 3, Name: "Movies"}, nil
			},
		},
		HiddenSetRepo: repository.MockHiddenSetRepo{
			SetSetHiddenFunc: func(_ context.Context, userID, setID int64, hidden bool) error {
				if userID != 7 || setID != 3 {
					t.Fatalf("write user %d set %d", userID, setID)
				}
				calls = append(calls, hidden)
				return nil
			},
		},
	}
	svc := NewBrowseService(store, newMockClock(), "/tmp/media", NewAccessHelper(store))
	if err := svc.SetSetHidden(ctx, 7, 3, true); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetSetHidden(ctx, 7, 3, true); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || !calls[0] || !calls[1] {
		t.Fatalf("calls = %v, want two hides", calls)
	}

	store.SetRepo.GetSetByIDFunc = func(context.Context, int64) (*model.Set, error) { return nil, nil }
	if err := svc.SetSetHidden(ctx, 7, 9, true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing set: %v", err)
	}

	store.SetRepo.GetSetByIDFunc = func(context.Context, int64) (*model.Set, error) {
		return &model.Set{ID: 3}, nil
	}
	store.UserRepo.GetUserByIDFunc = func(context.Context, int64) (*model.User, error) {
		return &model.User{ID: 8}, nil
	}
	store.SetPermissionRepo.GetPermissionFunc = func(context.Context, int64, int64) (*model.SetPermission, error) {
		return nil, nil
	}
	if err := svc.SetSetHidden(ctx, 8, 3, true); !errors.Is(err, ErrForbidden) {
		t.Fatalf("no access: %v", err)
	}
}
