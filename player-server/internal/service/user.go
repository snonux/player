package service

import (
	"context"
	"fmt"

	"git.buetow.org/player/player-server/internal/auth"
	"git.buetow.org/player/player-server/internal/clock"
	"git.buetow.org/player/player-server/internal/model"
	"git.buetow.org/player/player-server/internal/repository"
)

// minPasswordLen is the minimum acceptable password length for new accounts.
const minPasswordLen = 8

// userAdminService handles user account management.
type userAdminService struct {
	store  repository.UserAdminServiceStore
	clock  clock.Clock
	hasher auth.Hasher
}

// NewUserAdminService creates a UserAdminService.
func NewUserAdminService(store repository.UserAdminServiceStore, clk clock.Clock, hasher auth.Hasher) *userAdminService {
	return &userAdminService{store: store, clock: clk, hasher: hasher}
}

func (s *userAdminService) ListUsers(ctx context.Context) ([]model.User, error) {
	return s.store.ListUsers(ctx)
}

func (s *userAdminService) CreateUser(ctx context.Context, username, password string, isAdmin bool) (*model.User, error) {
	// Reject blank or short passwords before hashing to prevent weak account creation.
	if len(password) < minPasswordLen {
		return nil, ErrWeakPassword
	}

	hash, err := s.hasher.Hash(password)
	if err != nil {
		return nil, fmt.Errorf("hash password: %w", err)
	}

	user := &model.User{
		Username:     username,
		PasswordHash: hash,
		IsAdmin:      isAdmin,
		CreatedAt:    s.clock.Now(),
	}

	id, err := s.store.CreateUser(ctx, user)
	if err != nil {
		return nil, fmt.Errorf("create user: %w", err)
	}
	user.ID = id
	return user, nil
}

func (s *userAdminService) DeleteUser(ctx context.Context, callerID, id int64) error {
	if callerID == id {
		return ErrCannotDeleteSelf
	}
	return s.store.DeleteUser(ctx, id)
}
