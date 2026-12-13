// Package repository provides data access abstractions.
package repository

import (
	"context"
	"time"

	"git.buetow.org/player/player-server/internal/model"
)

// Store is the composite interface for all repositories.
type Store interface {
	MusicArtworkRepo
	MusicEnrichmentRepo
	MusicRatingRepo
	MusicFavoriteRepo
	MusicLibraryRepo
	MusicIdentityRepo
	SavedQueueRepo
	PlaylistRepo
	FinishProgress(ctx context.Context, progress *model.PlaybackProgress) error
	ResetProgress(ctx context.Context, userID, mediaID int64) error
	UserRepo
	APITokenRepo
	SetRepo
	SetPermissionRepo
	HiddenSetRepo
	MediaRepo
	TagRepo
	FavoriteRepo
	PlaybackProgressRepo
	PlaybackAccumulatorRepo
	SessionRepo
	ShareRepo
	NoteRepo
	BookmarkRepo
	RadioRepo
}

// CoreStore is the common subset embedded by service-specific store
// interfaces that need to look up users, sets, set permissions, and media
// items. Embedding CoreStore deduplicates the four-repo block that
// previously appeared verbatim in MediaServiceStore, AdminServiceStore,
// AccessHelperStore, BrowseServiceStore, and WriteServiceStore.
type CoreStore interface {
	UserRepo
	SetRepo
	SetPermissionRepo
	MusicLibraryRepo
	MediaRepo
}

// MediaServiceStore is the subset of Store required by service.MediaService.
type MediaServiceStore interface {
	BookmarkRepo
	CoreStore
	HiddenSetRepo
	TagRepo
	FavoriteRepo
	PlaybackProgressRepo
	ShareRepo
	NoteRepo
}

// AdminServiceStore is the subset of Store required by service.AdminService.
// AdminServiceStore needs exactly the CoreStore method set.
type AdminServiceStore interface {
	CoreStore
}

// AccessHelperStore is the subset of Store required by service.accessHelper.
// accessHelper resolves user access to sets and media, so it needs exactly
// the CoreStore method set.
type AccessHelperStore interface {
	CoreStore
}

// ProgressServiceStore is the subset of Store required by service.ProgressService.
type ProgressServiceStore interface {
	AccessHelperStore
	PlaybackProgressRepo
	PlaybackAccumulatorRepo
	// FinishProgress marks one user's media finished and clears its session counters atomically.
	FinishProgress(ctx context.Context, progress *model.PlaybackProgress) error
	// ResetProgress clears one user's progress and session counters atomically.
	ResetProgress(ctx context.Context, userID, mediaID int64) error
}

// GCStore is the subset of Store required by service.GCWorker.
type GCStore interface {
	MediaRepo
	// GetSetByID resolves set-relative paths of legacy rows without AbsPath.
	GetSetByID(ctx context.Context, id int64) (*model.Set, error)
	// GetMusicLibrary confines purges to the root of the set's library.
	GetMusicLibrary(ctx context.Context, id int64) (*model.MusicLibrary, error)
}

// AuthServiceStore is the subset of Store required by service.AuthService.
type AuthServiceStore interface {
	UserRepo
	APITokenRepo
}

// ScannerStore is the subset of Store required by scanner.FSScanner.
// MergeMusicIdentity is here because a moved-song merge (scanner and admin
// conflict recovery) must drop the temporary row and move the kept one in
// one transaction; two separate writes could lose the new row.
type ScannerStore interface {
	SetRepo
	MediaRepo
	MergeMusicIdentity(ctx context.Context, merge MusicIdentityMerge) error
}

// BrowseServiceStore is the subset of Store required by service.BrowseService.
type BrowseServiceStore interface {
	CoreStore
	HiddenSetRepo
	TagRepo
	FavoriteRepo
	PlaybackProgressRepo
	NoteRepo
}

// WriteServiceStore is the subset of Store required by service.WriteService.
// WriteServiceStore needs exactly the CoreStore method set.
type WriteServiceStore interface {
	CoreStore
}

// ShareServiceStore is the subset of Store required by service.ShareService.
type ShareServiceStore interface {
	MediaRepo
	ShareRepo
}

// TagServiceStore is the subset of Store required by service.TagService.
type TagServiceStore interface {
	MediaRepo
	TagRepo
}

// FavoriteServiceStore is the subset of Store required by service.FavService.
type FavoriteServiceStore interface {
	MediaRepo
	FavoriteRepo
}

// NoteServiceStore is the subset of Store required by service.NoteService.
type NoteServiceStore interface {
	MediaRepo
	NoteRepo
}

// TrashServiceStore is the subset of Store required by service.TrashService.
type TrashServiceStore interface {
	MediaRepo
}

// UserAdminServiceStore is the subset of Store required by service.UserAdminService.
type UserAdminServiceStore interface {
	UserRepo
}

// PermissionAdminServiceStore is the subset of Store required by service.PermissionAdminService.
type PermissionAdminServiceStore interface {
	UserRepo
	SetRepo
	SetPermissionRepo
}

// UserRepo manages application users.
type UserRepo interface {
	// CreateUser stores a new user and returns its database ID.
	CreateUser(ctx context.Context, user *model.User) (int64, error)
	// GetUserByID returns a user by database ID.
	GetUserByID(ctx context.Context, id int64) (*model.User, error)
	// GetUserByUsername returns a user by login name.
	GetUserByUsername(ctx context.Context, username string) (*model.User, error)
	// ListUsers returns all users.
	ListUsers(ctx context.Context) ([]model.User, error)
	// DeleteUser removes a user by database ID.
	DeleteUser(ctx context.Context, id int64) error
	// CountUsers returns the number of user accounts.
	CountUsers(ctx context.Context) (int, error)
}

// APITokenRepo manages API authentication tokens.
type APITokenRepo interface {
	// Create stores a new API token and returns its database ID.
	Create(ctx context.Context, token *model.APIToken) (int64, error)
	// GetByHash returns an API token by token hash.
	GetByHash(ctx context.Context, tokenHash string) (*model.APIToken, error)
	// ListByUser returns all API tokens for a user.
	ListByUser(ctx context.Context, userID int64) ([]model.APIToken, error)
	// DeleteByID removes an API token by database ID.
	DeleteByID(ctx context.Context, id int64) error
	// TouchLastUsed updates an API token's last-used timestamp.
	TouchLastUsed(ctx context.Context, id int64, lastUsedAt time.Time) error
}

// SetRepo manages media sets.
type SetRepo interface {
	// CreateSet stores a new media set and returns its database ID.
	CreateSet(ctx context.Context, set *model.Set) (int64, error)
	// GetSetByID returns a media set by database ID.
	GetSetByID(ctx context.Context, id int64) (*model.Set, error)
	// ListSets returns all media sets.
	ListSets(ctx context.Context) ([]model.Set, error)
	// UpdateSet replaces mutable fields for a media set.
	UpdateSet(ctx context.Context, set *model.Set) error
	// DeleteSet removes a media set by database ID.
	DeleteSet(ctx context.Context, id int64) error
}

// HiddenSetRepo stores which sets a user has chosen to leave out of the
// sets overview and the Sets list. It does not change who can open a set.
type HiddenSetRepo interface {
	// ListHiddenSetIDs returns the set ids this user has hidden.
	ListHiddenSetIDs(ctx context.Context, userID int64) ([]int64, error)
	// SetSetHidden records or clears one user's hidden choice for a set.
	// Repeating the same choice leaves the row as it is.
	SetSetHidden(ctx context.Context, userID, setID int64, hidden bool) error
}

// SetPermissionRepo manages set access grants.
type SetPermissionRepo interface {
	// GrantPermission creates or updates a user's access to a set.
	GrantPermission(ctx context.Context, perm *model.SetPermission) error
	// RevokePermission removes a user's access to a set.
	RevokePermission(ctx context.Context, setID, userID int64) error
	// GetPermission returns one user's permission for a set.
	GetPermission(ctx context.Context, setID, userID int64) (*model.SetPermission, error)
	// ListPermissionsBySet returns all permissions for a set.
	ListPermissionsBySet(ctx context.Context, setID int64) ([]model.SetPermission, error)
	// ListPermissionsByUser returns all set permissions for a user.
	ListPermissionsByUser(ctx context.Context, userID int64) ([]model.SetPermission, error)
}

// MediaFilter defines query parameters for listing media.
type MediaFilter struct {
	SetID         *int64           // SetID restricts results to one set.
	SetIDs        []int64          // SetIDs restricts results to multiple selected sets.
	AllowedSetIDs []int64          // AllowedSetIDs restricts results to sets visible to the user.
	Type          *model.MediaType // Type restricts results to one media type.
	Search        string           // Search filters by filename or relative path.
	Tags          []string         // Tags restricts results to media with all listed tags.
	Favorites     bool             // Favorites restricts results to the current user's favorites.
	UserID        int64            // UserID identifies the user for favorite and access filters.
	MinDuration   *float64         // MinDuration is the minimum duration in seconds.
	MaxDuration   *float64         // MaxDuration is the maximum duration in seconds.
	MinFileSize   *int64           // MinFileSize is the minimum file size in bytes.
	MaxFileSize   *int64           // MaxFileSize is the maximum file size in bytes.
	Sort          string           // Sort chooses the order: name, date, duration, play_count, or random.
	Limit         int              // Limit caps the number of returned rows.
	Offset        int              // Offset skips rows before returning results.

	// IncludeDeleted disables the implicit `deleted_at IS NULL` filter.
	// Required for scanner dedup loads so soft-deleted rows are visible to
	// the dedup map; without it a re-scan of a soft-deleted file would
	// reinsert and hit the UNIQUE(set_id, rel_path) constraint.
	IncludeDeleted bool
}

// MediaRepo manages media items.
type MediaRepo interface {
	// CreateMedia stores a new media item and returns its database ID.
	CreateMedia(ctx context.Context, media *model.Media) (int64, error)
	// UpdateMedia replaces mutable fields for a media item.
	UpdateMedia(ctx context.Context, media *model.Media) error
	// UpdateMediaThumbnail updates the thumbnail path for a media item.
	UpdateMediaThumbnail(ctx context.Context, id int64, thumbnailPath string) error
	// UpdateMediaMusic patches embedded tags and source size without changing user state.
	UpdateMediaMusic(ctx context.Context, id int64, music *model.MusicMetadata, fileSizeBytes int64) error
	// GetMediaByID returns a media item by database ID.
	GetMediaByID(ctx context.Context, id int64) (*model.Media, error)
	// ListMedia returns media matching the given filter.
	ListMedia(ctx context.Context, filter MediaFilter) ([]model.Media, error)
	// SoftDeleteMedia marks a media item deleted without removing its row.
	SoftDeleteMedia(ctx context.Context, id int64) error
	// RestoreMedia clears a media item's soft-delete marker.
	RestoreMedia(ctx context.Context, id int64) error
	// HardDeleteMedia permanently removes a media item.
	HardDeleteMedia(ctx context.Context, id int64) error
	// IncrementPlayCount increments the play counter for a media item.
	IncrementPlayCount(ctx context.Context, id int64) error
	// ListDeletedMedia returns soft-deleted media items.
	ListDeletedMedia(ctx context.Context) ([]model.Media, error)
}

// TagRepo manages tags and their assignment to media.
type TagRepo interface {
	// CreateTag stores a new tag and returns its database ID.
	CreateTag(ctx context.Context, name string) (int64, error)
	// GetTagByID returns a tag by database ID.
	GetTagByID(ctx context.Context, id int64) (*model.Tag, error)
	// GetTagByName returns a tag by name.
	GetTagByName(ctx context.Context, name string) (*model.Tag, error)
	// ListTags returns all tags.
	ListTags(ctx context.Context) ([]model.Tag, error)
	// DeleteTag removes a tag by database ID.
	DeleteTag(ctx context.Context, id int64) error
	// AssignTag attaches a tag to a media item.
	AssignTag(ctx context.Context, mediaID, tagID int64) error
	// RemoveTag detaches a tag from a media item.
	RemoveTag(ctx context.Context, mediaID, tagID int64) error
	// ListTagsByMedia returns all tags attached to a media item.
	ListTagsByMedia(ctx context.Context, mediaID int64) ([]model.Tag, error)
}

// FavoriteRepo manages user favorites.
type FavoriteRepo interface {
	// ToggleFavorite flips and returns a user's favorite state for a media item.
	ToggleFavorite(ctx context.Context, userID, mediaID int64) (bool, error)
	// IsFavorite reports whether a user has favorited a media item.
	IsFavorite(ctx context.Context, userID, mediaID int64) (bool, error)
	// ListFavoritesByUser returns all favorites for a user.
	ListFavoritesByUser(ctx context.Context, userID int64) ([]model.Favorite, error)
}

// PlaybackProgressRepo manages resume positions.
type PlaybackProgressRepo interface {
	// UpsertProgress creates or updates a user's playback position.
	UpsertProgress(ctx context.Context, progress *model.PlaybackProgress) error
	// GetProgress returns a user's playback position for a media item.
	GetProgress(ctx context.Context, userID, mediaID int64) (*model.PlaybackProgress, error)
	// DeleteProgress removes a user's playback position for a media item.
	DeleteProgress(ctx context.Context, userID, mediaID int64) error
	// MarkFinished marks a user's playback position as finished.
	MarkFinished(ctx context.Context, userID, mediaID int64) error
	// ListProgressByUser returns all saved playback positions for a user.
	ListProgressByUser(ctx context.Context, userID int64) ([]model.PlaybackProgress, error)
	// ListInProgressMedia returns unfinished media with at least 60s accumulated playback.
	ListInProgressMedia(ctx context.Context, userID int64, filter MediaFilter) ([]model.Media, error)
}

// PlaybackAccumulatorRepo manages the 60s playback counter rule.
type PlaybackAccumulatorRepo interface {
	// UpsertAccumulator creates or updates a playback accumulator.
	UpsertAccumulator(ctx context.Context, acc *model.PlaybackAccumulator) error
	// GetAccumulator returns the accumulator for a session and media item.
	GetAccumulator(ctx context.Context, sessionID string, mediaID int64) (*model.PlaybackAccumulator, error)
	// DeleteAccumulatorByMedia removes all accumulators for a media item.
	DeleteAccumulatorByMedia(ctx context.Context, mediaID int64) error
}

// ProgressUpdateStore is the narrow store needed for applying playback updates.
type ProgressUpdateStore interface {
	UpsertProgress(ctx context.Context, progress *model.PlaybackProgress) error
	GetProgress(ctx context.Context, userID, mediaID int64) (*model.PlaybackProgress, error)
	GetAccumulator(ctx context.Context, sessionID string, mediaID int64) (*model.PlaybackAccumulator, error)
	UpsertAccumulator(ctx context.Context, acc *model.PlaybackAccumulator) error
	IncrementPlayCount(ctx context.Context, id int64) error
}

// ProgressTransactionStore applies progress updates inside one database transaction.
type ProgressTransactionStore interface {
	WithProgressTransaction(ctx context.Context, fn func(ProgressUpdateStore) error) error
}

// SessionRepo manages browser sessions.
type SessionRepo interface {
	// CreateSession stores a browser session.
	CreateSession(ctx context.Context, session *model.Session) error
	// GetSessionByID returns a browser session by token.
	GetSessionByID(ctx context.Context, id string) (*model.Session, error)
	// DeleteSession removes a browser session by token.
	DeleteSession(ctx context.Context, id string) error
	// DeleteExpiredSessions removes sessions that expired before now.
	DeleteExpiredSessions(ctx context.Context, now time.Time) error
}

// ShareRepo manages public share links.
type ShareRepo interface {
	// UpdateShare changes only supplied description/expiry fields, returning false if deleted.
	UpdateShare(context.Context, string, *string, *time.Time, ...*string) (bool, error)
	// CreateShare stores a public share link.
	CreateShare(ctx context.Context, share *model.Share) error
	// GetShareByToken returns a share link by token.
	GetShareByToken(ctx context.Context, token string) (*model.Share, error)
	// ListSharesByMedia returns all shares for a media item.
	ListSharesByMedia(ctx context.Context, mediaID int64) ([]model.Share, error)
	// ListSharesByUser returns all shares created by a user.
	ListSharesByUser(ctx context.Context, userID int64) ([]model.Share, error)
	// UseShare atomically claims one use if the share has not expired or reached its limit.
	UseShare(ctx context.Context, token string, now time.Time) (bool, error)
	// ShareViewingKey returns the persistent key that signs share viewing
	// credentials, creating it on first use.
	ShareViewingKey(ctx context.Context) ([]byte, error)
	// DeleteShare removes a share link by token.
	DeleteShare(ctx context.Context, token string) error
	// DeleteExpiredShares removes shares that expired before now.
	DeleteExpiredShares(ctx context.Context, now time.Time) error
}

// NoteRepo manages per-user, per-media notes.
type NoteRepo interface {
	// UpsertNote creates or updates a note.
	UpsertNote(ctx context.Context, note *model.Note) error
	// GetNote returns a user's note for a media item.
	GetNote(ctx context.Context, mediaID, userID int64) (*model.Note, error)
	// DeleteNote removes a user's note for a media item.
	DeleteNote(ctx context.Context, mediaID, userID int64) error
}

// RadioRepo manages the radio stations users bookmarked.
type RadioRepo interface {
	// UpsertRadioBookmark saves a bookmark, refreshing the station data
	// but keeping the original bookmark time when it exists already.
	UpsertRadioBookmark(ctx context.Context, b *model.RadioBookmark) (*model.RadioBookmark, error)
	// ListRadioBookmarks returns a user's bookmarks, newest first.
	ListRadioBookmarks(ctx context.Context, userID int64) ([]model.RadioBookmark, error)
	// GetRadioBookmark returns nil, nil when the station is not bookmarked.
	GetRadioBookmark(ctx context.Context, userID int64, uuid string) (*model.RadioBookmark, error)
	DeleteRadioBookmark(ctx context.Context, userID int64, uuid string) error
}

// BookmarkRepo manages named playback positions owned by one user.
type BookmarkRepo interface {
	CreateBookmark(ctx context.Context, bookmark *model.Bookmark) (int64, error)
	ListBookmarks(ctx context.Context, mediaID, userID int64) ([]model.Bookmark, error)
	DeleteBookmark(ctx context.Context, id, mediaID, userID int64) (bool, error)
}
