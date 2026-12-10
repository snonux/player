package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"git.buetow.org/player/player-server/internal/model"
	"git.buetow.org/player/player-server/internal/repository"
	"git.buetow.org/player/player-server/internal/scanner"
)

var (
	// ErrIdentityConflictNotFound is returned when the conflict id is unknown or resolved.
	ErrIdentityConflictNotFound = errors.New("identity conflict not found")
	// ErrIdentityConflictBadAction is returned for an unknown resolve action.
	ErrIdentityConflictBadAction = errors.New("invalid identity conflict action")
)

// MusicIdentityStore is the persistence used by music identity recovery.
type MusicIdentityStore interface {
	repository.MusicIdentityRepo
	repository.ScannerStore
}

// MusicIdentityService lists and resolves ambiguous move matches.
type MusicIdentityService struct {
	store MusicIdentityStore
	clock interface{ Now() time.Time }
}

// NewMusicIdentityService wires conflict recovery.
func NewMusicIdentityService(store MusicIdentityStore, clk interface{ Now() time.Time }) *MusicIdentityService {
	return &MusicIdentityService{store: store, clock: clk}
}

// ListConflicts returns unresolved conflicts for Admin.
func (s *MusicIdentityService) ListConflicts(ctx context.Context) ([]model.MusicIdentityConflict, error) {
	return s.store.ListMusicIdentityConflicts(ctx)
}

// Resolve applies keep_separate or merge for one conflict.
// merge requires candidate_media_id of the path to adopt into missing_media_id.
func (s *MusicIdentityService) Resolve(ctx context.Context, conflictID int64, action string, candidateMediaID int64) error {
	c, err := s.store.GetMusicIdentityConflict(ctx, conflictID)
	if err != nil {
		return err
	}
	if c == nil || c.ResolvedAt != nil {
		return ErrIdentityConflictNotFound
	}
	switch action {
	case "keep_separate":
		return s.store.ResolveMusicIdentityConflict(ctx, conflictID, "keep_separate", s.clock.Now())
	case "merge":
		return s.resolveMerge(ctx, c, candidateMediaID)
	default:
		return ErrIdentityConflictBadAction
	}
}

// resolveMerge adopts the candidate's path into the conflict's kept row.
// Dropping the candidate, moving the kept row and marking the conflict happen
// in one transaction, so a failure leaves all three as before and the same
// merge can be retried.
func (s *MusicIdentityService) resolveMerge(ctx context.Context, c *model.MusicIdentityConflict, candidateMediaID int64) error {
	if err := checkConflictCandidate(c, candidateMediaID); err != nil {
		return err
	}
	keep, err := s.store.GetMediaByIDAny(ctx, c.MissingMediaID)
	if err != nil {
		return err
	}
	neu, err := s.store.GetMediaByIDAny(ctx, candidateMediaID)
	if err != nil {
		return err
	}
	resolution := fmt.Sprintf("merge:%d", candidateMediaID)
	if keep == nil {
		return ErrIdentityConflictNotFound
	}
	if neu == nil {
		return s.resolveCompletedMove(ctx, c, keep, resolution)
	}
	return s.store.MergeMusicIdentity(ctx, repository.MusicIdentityMerge{
		Keep:        scanner.AdoptMovedAudio(*keep, *neu),
		CandidateID: neu.ID,
		ConflictID:  c.ID,
		Resolution:  resolution,
		ResolvedAt:  s.clock.Now(),
	})
}

// resolveCompletedMove handles a candidate that is already gone. Releases
// before the transactional merge could drop the candidate and move the kept
// row, then fail to mark the conflict; then the kept row is live and no longer
// at the conflict's missing path, and only the mark is left to do. If the kept
// row never moved, the candidate's file is unknown and nothing can be merged.
func (s *MusicIdentityService) resolveCompletedMove(ctx context.Context, c *model.MusicIdentityConflict, keep *model.Media, resolution string) error {
	if keep.DeletedAt != nil || keep.RelPath == c.MissingPath {
		return ErrIdentityConflictNotFound
	}
	return s.store.ResolveMusicIdentityConflict(ctx, c.ID, resolution, s.clock.Now())
}

// checkConflictCandidate refuses a candidate id the conflict does not name,
// so a stale or forged id cannot adopt an unrelated file into the kept song.
func checkConflictCandidate(c *model.MusicIdentityConflict, candidateMediaID int64) error {
	var ids []int64
	if err := json.Unmarshal([]byte(c.CandidateMediaIDs), &ids); err != nil {
		return fmt.Errorf("conflict candidates: %w", err)
	}
	if candidateMediaID != 0 && slices.Contains(ids, candidateMediaID) {
		return nil
	}
	return fmt.Errorf("%w: candidate_media_id required", ErrIdentityConflictBadAction)
}
