// Package service contains application business logic.
package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"git.buetow.org/player/player-server/internal/model"
)

// apiError is a sentinel error that knows its own HTTP status. It implements
// the api.HTTPStatuser interface (which is satisfied structurally — no import
// of the api package is needed here) so that api.handleError can dispatch
// based on the sentinel's own metadata instead of an ever-growing switch.
//
// Sentinels are declared as *apiError pointers, which makes errors.Is work via
// pointer equality even when the error is wrapped with fmt.Errorf("%w: …").
type apiError struct {
	msg    string
	status int
}

// Error returns the sentinel's human-readable message.
func (e *apiError) Error() string { return e.msg }

// HTTPStatus returns the HTTP status code this sentinel should map to.
func (e *apiError) HTTPStatus() int { return e.status }

// badRequestError is a 400 error whose message is shown to the client as
// written (a full sentence, unlike a Go error string).
func badRequestError(msg string) error { return &apiError{msg: msg, status: 400} }

// Sentinel errors returned by the service layer. Each one carries the HTTP
// status that the API layer should emit, so handleError stays open for
// extension (new sentinel) but closed for modification.
//
// Where the previous handleError emitted a fixed message that differed from
// the sentinel's text (e.g. "forbidden" instead of "access denied"), the
// sentinel text now matches that message so the dispatcher can use the
// error chain's own text uniformly.
var (
	ErrReadOnlySet          = &apiError{msg: "set is read-only", status: http.StatusForbidden}
	ErrNotFound             = &apiError{msg: "not found", status: http.StatusNotFound}
	ErrForbidden            = &apiError{msg: "forbidden", status: http.StatusForbidden}
	ErrShareNotFound        = &apiError{msg: "share not found", status: http.StatusNotFound}
	ErrMediaNotFound        = &apiError{msg: "media not found", status: http.StatusNotFound}
	ErrUnsupportedExtension = &apiError{msg: "unsupported file extension", status: http.StatusBadRequest}
	ErrEmptySetForCover     = &apiError{msg: "no media files available for cover", status: http.StatusBadRequest}
	ErrAlreadyBootstrapped  = &apiError{msg: "bootstrap already complete", status: http.StatusForbidden}
	ErrInvalidCredentials   = &apiError{msg: "invalid credentials", status: http.StatusUnauthorized}
	ErrInvalidFeed          = &apiError{msg: "invalid feed", status: http.StatusBadRequest}
	ErrCannotDeleteSelf     = &apiError{msg: "cannot delete self", status: http.StatusBadRequest}
	ErrWeakPassword         = &apiError{msg: "password must be at least 8 characters", status: http.StatusBadRequest}
	// ErrUnreadableMedia means a file is not media of the type its name
	// claims (see probe.ErrUnreadable): an upload, download or thumbnail
	// request for it is refused (415). It is returned bare, never wrapped
	// with detail, because its text goes to the client and the detail
	// (absolute paths, ffprobe diagnostics) must not; see probeError.
	ErrUnreadableMedia = &apiError{msg: "unsupported or unreadable media file", status: http.StatusUnsupportedMediaType}
	// ErrTranscodePending means the compatibility rendition is still being
	// produced in the background; the client should retry shortly (503).
	ErrTranscodePending = &apiError{msg: "transcode in progress", status: http.StatusServiceUnavailable}
	// ErrTranscodeBusy means no transcode can be started right now (queue
	// full or the requester's job limit reached); retry shortly (503).
	ErrTranscodeBusy = &apiError{msg: "transcoder busy", status: http.StatusServiceUnavailable}
	// ErrTranscodeNoSpace means the transcode cache volume is full (507).
	ErrTranscodeNoSpace = &apiError{msg: "insufficient storage for transcode", status: http.StatusInsufficientStorage}
	// ErrCompatNotNeeded means the item plays natively: the compatibility
	// stream is only offered for media flagged "transcoded".
	ErrCompatNotNeeded = &apiError{msg: "media does not need transcoding; play the stream endpoint instead", status: http.StatusBadRequest}
	// ErrNotTranscodable means the media type (e.g. an image) has no
	// audio/video compatibility rendition.
	ErrNotTranscodable = &apiError{msg: "media type cannot be transcoded", status: http.StatusUnsupportedMediaType}

	// ErrShareExpired is handled directly by share handlers (not via
	// handleError); it stays a plain sentinel because no dispatch metadata
	// is needed.
	ErrShareExpired = errors.New("share expired")
)

// MediaQueryFilter defines query parameters for listing media from the API layer.
// It mirrors repository.MediaFilter but lives in the service layer to avoid coupling.
type MediaQueryFilter struct {
	SetID       *int64           // SetID restricts results to one set.
	SetIDs      []int64          // SetIDs restricts results to multiple selected sets.
	Type        *model.MediaType // Type restricts results to one media type.
	Search      string           // Search filters by filename or relative path.
	Tags        []string         // Tags restricts results to media with all listed tags.
	Favorites   bool             // Favorites restricts results to the current user's favorites.
	MinDuration *float64         // MinDuration is the minimum duration in seconds.
	MaxDuration *float64         // MaxDuration is the maximum duration in seconds.
	MinFileSize *int64           // MinFileSize is the minimum file size in bytes.
	MaxFileSize *int64           // MaxFileSize is the maximum file size in bytes.
	Sort        string           // Sort chooses the order: name, date, duration, play_count, or random.
	Limit       int              // Limit caps the number of returned rows.
	Offset      int              // Offset skips rows before returning results.
}

// MediaBrowseService handles browsing, media streaming, and the per-user
// choice to hide a set from the sets overview.
type MediaBrowseService interface {
	GetLyrics(ctx context.Context, mediaID, userID int64) (*Lyrics, error)
	// GetAudioFormat reports codec and quality of an audio item; empty when unknown.
	GetAudioFormat(ctx context.Context, mediaID, userID int64) (*AudioFormat, error)
	// ListSets returns the sets visible to a user. Hidden is set for sets
	// this user has chosen to leave out of the overview; those sets are
	// still included.
	ListSets(ctx context.Context, userID int64) ([]model.Set, error)
	// SetSetHidden records or clears one user's choice to hide a set they
	// can already browse. A missing set is ErrNotFound; no access is ErrForbidden.
	SetSetHidden(ctx context.Context, userID, setID int64, hidden bool) error
	// GetMediaDetail returns media metadata and user-specific related state.
	GetMediaDetail(ctx context.Context, mediaID, userID int64) (*MediaDetail, error)
	// ListMedia returns media visible to a user for the given filter.
	ListMedia(ctx context.Context, userID int64, filter MediaQueryFilter) ([]model.Media, error)
	// StreamMedia returns a playable file for an authorized user.
	StreamMedia(ctx context.Context, mediaID, userID int64) (*FileResult, error)
	// DownloadMedia returns a downloadable file for an authorized user.
	DownloadMedia(ctx context.Context, mediaID, userID int64) (*FileResult, error)
	// GetThumbnail returns a media thumbnail for an authorized user.
	GetThumbnail(ctx context.Context, mediaID, userID int64) (*FileResult, error)
	// BrowseSet returns folders and media below a set path.
	BrowseSet(ctx context.Context, setID, userID int64, parent string) (*BrowseResult, error)
	// GetSetCover returns the cover image for a set folder.
	GetSetCover(ctx context.Context, setID int64, folder string, userID int64) (*FileResult, error)
}

// MediaWriteService handles mutations such as upload, soft-delete and restore.
type MediaWriteService interface {
	// SoftDeleteMedia marks a media item deleted for an authorized user.
	SoftDeleteMedia(ctx context.Context, mediaID, userID int64) error
	// RestoreMedia restores a soft-deleted media item for an authorized user.
	RestoreMedia(ctx context.Context, mediaID, userID int64) error
	// UploadMedia stores an uploaded media file in a set.
	UploadMedia(ctx context.Context, setID, userID int64, filename string, data io.Reader, size int64) (*model.Media, error)
	// RegenerateThumbnail refreshes a media item's thumbnail.
	RegenerateThumbnail(ctx context.Context, mediaID, userID int64) error
	// RegenerateSetCover refreshes a folder cover image for a set.
	RegenerateSetCover(ctx context.Context, setID int64, folder string, userID int64) error
}

// BrowseFolder is a named folder within a set's directory tree.
type BrowseFolder struct {
	Name     string `json:"name"`
	HasCover bool   `json:"has_cover"`
}

// BrowseResult is the content of one directory inside a set.
type BrowseResult struct {
	CurrentPath string         `json:"current_path"`
	Folders     []BrowseFolder `json:"folders"`
	Media       []model.Media  `json:"media"`
}

// SharedMediaView exposes only the metadata fields needed for a public share page.
type SharedMediaView struct {
	Music         *model.MusicMetadata `json:"music,omitempty"`
	ID            int64                `json:"id"`
	FileName      string               `json:"file_name"`
	Type          model.MediaType      `json:"type"`
	Duration      float64              `json:"duration"`
	Codec         string               `json:"codec"`
	Resolution    string               `json:"resolution"`
	Bitrate       int                  `json:"bitrate"`
	FileSizeBytes int64                `json:"file_size_bytes"`
}

// GetSharedMediaResult wraps media metadata needed to render a share page.
type GetSharedMediaResult struct {
	AudioQuality    string                 `json:"audio_quality"`
	Description     string                 `json:"description,omitempty"`
	Unavailable     bool                   `json:"unavailable,omitempty"`
	CollectionTitle string                 `json:"collection_title,omitempty"`
	Items           []GetSharedMediaResult `json:"items,omitempty"`
	Media           *SharedMediaView       `json:"media"`
	HasThumb        bool                   `json:"has_thumb"`
	StreamURL       string                 `json:"stream_url"`
	// PlaybackURL is the URL the share viewer should play: StreamURL, or the
	// compatibility rendition when Transcoded is true.
	PlaybackURL string `json:"playback_url"`
	Transcoded  bool   `json:"transcoded"`
	DownloadURL string `json:"download_url"`
	ThumbURL    string `json:"thumb_url,omitempty"`
	// View is the viewing credential and ViewExpiresAt its expiry. They are
	// only filled in by WithViewCredential, for clients that cannot rely on
	// the viewing cookie.
	View          string     `json:"view,omitempty"`
	ViewExpiresAt *time.Time `json:"view_expires_at,omitempty"`
	// Viewing is the viewing the request runs under, whether this request
	// opened it or not. It is not serialized: only WithViewCredential puts
	// the credential into a response body, for clients that asked for the
	// JSON form.
	Viewing ShareViewing `json:"-"`
}

// WithViewCredential returns a copy for clients that carry the viewing
// credential themselves (media players without a cookie jar): View is set
// and every URL already has the credential appended as the "view" query
// parameter, so such clients need no string building. Without a viewing
// (a HEAD probe) the copy equals the original.
func (r GetSharedMediaResult) WithViewCredential() GetSharedMediaResult {
	credential := r.Viewing.Credential
	if credential == "" {
		return r
	}
	expiresAt := r.Viewing.ExpiresAt.UTC()
	r.View = credential
	r.ViewExpiresAt = &expiresAt
	r.StreamURL = withShareView(r.StreamURL, credential)
	r.PlaybackURL = withShareView(r.PlaybackURL, credential)
	r.DownloadURL = withShareView(r.DownloadURL, credential)
	r.ThumbURL = withShareView(r.ThumbURL, credential)
	r.Items = append([]GetSharedMediaResult(nil), r.Items...)
	for i := range r.Items {
		r.Items[i].Viewing = r.Viewing
		r.Items[i] = r.Items[i].WithViewCredential()
	}
	return r
}

// ShareInfo augments a share with its associated media metadata.
type ShareInfo struct {
	AudioQuality string          `json:"audio_quality"`
	Description  string          `json:"description,omitempty"`
	Token        string          `json:"token"`
	MediaID      int64           `json:"media_id"`
	FileName     string          `json:"file_name"`
	MediaType    model.MediaType `json:"media_type"`
	CreatedAt    time.Time       `json:"created_at"`
	ExpiresAt    time.Time       `json:"expires_at"`
	MaxUses      *int            `json:"max_uses,omitempty"`
	UsedCount    int             `json:"used_count"`
}

// MediaShareService handles creation, validation and revocation of share links.
// ErrInvalidCollection indicates invalid collection share settings.
var ErrInvalidCollection = &apiError{msg: "invalid collection share", status: http.StatusBadRequest}

type MediaShareService interface {
	// UpdateShare edits the existing link without resetting its token or viewings.
	UpdateShare(context.Context, string, int64, *string, *time.Time, ...*string) (*model.Share, error)
	GetSharedItemThumbnail(context.Context, ShareAccess) (*FileResult, error)
	CreateCollectionShare(context.Context, int64, string, []int64, time.Time, *int, ...string) (*model.Share, error)
	ResolveSharedItem(context.Context, ShareAccess) (*model.Media, error)
	GetSharedLyrics(ctx context.Context, token string, credentials ...string) (*Lyrics, error)
	// GetSharedAudioFormat reports codec and quality of shared audio; empty when unknown.
	GetSharedAudioFormat(ctx context.Context, token string, credentials ...string) (*AudioFormat, error)
	// CreateShare creates a public share link for a media item.
	CreateShare(ctx context.Context, userID, mediaID int64, expiresAt time.Time, maxUses *int, audioQuality ...string) (*model.Share, error)
	// ListShares returns shares for a media item visible to a user.
	ListShares(ctx context.Context, mediaID, userID int64) ([]model.Share, error)
	// RevokeShare removes a share link owned by a user.
	RevokeShare(ctx context.Context, token string, userID int64) error
	// ValidateShareToken returns a share that exists, has not expired and
	// has uses left.
	ValidateShareToken(ctx context.Context, token string) (*model.Share, error)
	// StreamSharedMedia returns the shared original file and the viewing
	// the request runs under. A share use is consumed only when the request
	// has no valid viewing credential and is not a probe; the returned
	// viewing then has Opened set.
	StreamSharedMedia(ctx context.Context, access ShareAccess) (*FileResult, ShareViewing, error)
	// GetSharedMedia returns public metadata and URLs for a share, opening
	// a viewing under the same rule as StreamSharedMedia.
	GetSharedMedia(ctx context.Context, access ShareAccess) (*GetSharedMediaResult, error)
	// GetSharedThumbnail returns the shared item's thumbnail. It never
	// consumes a use; a valid credential lets it work after max_uses is
	// reached.
	GetSharedThumbnail(ctx context.Context, token string, credentials ...string) (*FileResult, error)
	// ListMyShares returns all shares created by a user.
	ListMyShares(ctx context.Context, userID int64) ([]ShareInfo, error)
}

// MediaTagService handles tagging of media items.
type MediaTagService interface {
	// ListTags returns known tag names.
	ListTags(ctx context.Context, userID int64) ([]model.Tag, error)
	// AssignTag attaches a named tag to a media item.
	AssignTag(ctx context.Context, mediaID, userID int64, tagName string) error
	// RemoveTag detaches a named tag from a media item.
	RemoveTag(ctx context.Context, mediaID, userID int64, tagName string) error
}

// MediaFavoriteService handles toggling favorite status.
type MediaFavoriteService interface {
	// ToggleFavorite flips and returns the user's favorite state for a media item.
	ToggleFavorite(ctx context.Context, userID, mediaID int64) (bool, error)
}

// MediaNoteService handles CRUD for per-user per-media notes.
type MediaNoteService interface {
	// GetNote returns a user's note for a media item.
	GetNote(ctx context.Context, mediaID, userID int64) (*model.Note, error)
	// UpsertNote creates or updates a user's note.
	UpsertNote(ctx context.Context, note *model.Note) error
	// DeleteNote removes a user's note for a media item.
	DeleteNote(ctx context.Context, mediaID, userID int64) error
}

// MediaBookmarkService handles user-owned audio/video playback bookmarks.
type MediaBookmarkService interface {
	ListBookmarks(ctx context.Context, mediaID, userID int64) ([]model.Bookmark, error)
	CreateBookmark(ctx context.Context, mediaID, userID int64, position float64, label string) (*model.Bookmark, error)
	DeleteBookmark(ctx context.Context, id, mediaID, userID int64) error
}

// MediaService is the composite interface combining all media-related roles.
type MediaService interface {
	MediaBrowseService
	MediaWriteService
	MediaShareService
	MediaTagService
	MediaFavoriteService
	MediaNoteService
	MediaBookmarkService
}

// AdminService handles admin-only operations.
type AdminService interface {
	// ListTrash returns soft-deleted media.
	ListTrash(ctx context.Context) ([]model.Media, error)
	// TriggerRescan starts a media library scan.
	TriggerRescan(ctx context.Context) error
	// CancelScan cancels active and queued scan work.
	CancelScan(ctx context.Context) error
	// ScanProgress returns the current or last scan state.
	ScanProgress(ctx context.Context) model.ScanProgress
	// ListUsers returns all application users.
	ListUsers(ctx context.Context) ([]model.User, error)
	// CreateUser creates a user account.
	CreateUser(ctx context.Context, username, password string, isAdmin bool) (*model.User, error)
	// DeleteUser removes a user account.
	DeleteUser(ctx context.Context, callerID, id int64) error
	// ListPermissions returns the set permission matrix.
	ListPermissions(ctx context.Context) (*PermissionsMatrix, error)
	// GrantPermission grants a user access to a set.
	GrantPermission(ctx context.Context, setID, userID int64, role model.Role) error
	// RevokePermission removes a user's access to a set.
	RevokePermission(ctx context.Context, setID, userID int64) error
}

// AuthService handles bootstrap, login, and user lookups for middleware.
type AuthService interface {
	// Bootstrap creates the first admin account and session.
	Bootstrap(ctx context.Context, username, password string) (*AuthResult, error)
	// Login authenticates a user and creates a session.
	Login(ctx context.Context, username, password string) (*AuthResult, error)
	// VerifyPassword authenticates username/password without creating a session.
	// Used by optional Subsonic/OpenSubsonic clients (A01a).
	VerifyPassword(ctx context.Context, username, password string) (*model.User, error)
	// CreateAPIToken creates a hashed API token and returns the one-time plaintext value.
	CreateAPIToken(ctx context.Context, userID int64, name string, expiresAt *time.Time) (*CreateAPITokenResult, error)
	// ListAPITokens returns API tokens owned by a user.
	ListAPITokens(ctx context.Context, userID int64) ([]model.APIToken, error)
	// RevokeAPIToken deletes an API token owned by a user.
	RevokeAPIToken(ctx context.Context, userID, tokenID int64) error
	// AuthenticateBearer validates a Bearer token and returns a synthetic session.
	AuthenticateBearer(ctx context.Context, plaintext string) (*model.Session, error)
	// AuthenticateProxyUser maps a reverse-proxy username to an existing account
	// and returns a synthetic session. Unknown usernames are rejected; accounts
	// are never auto-created (operators create matching Player users).
	AuthenticateProxyUser(ctx context.Context, username string) (*model.Session, error)
	// CountUsers returns the number of user accounts.
	CountUsers(ctx context.Context) (int, error)
	// GetUserByID returns a user by database ID.
	GetUserByID(ctx context.Context, id int64) (*model.User, error)
}

// CreateAPITokenResult contains the stored token metadata and one-time plaintext token.
type CreateAPITokenResult struct {
	Token     *model.APIToken
	Plaintext string
}

// AuthResult contains the authenticated user and session ID.
type AuthResult struct {
	User      *model.User
	SessionID string
}

// ProgressService handles playback progress updates.
type ProgressService interface {
	// UpdateProgress stores a playback position and updates play-count accounting.
	UpdateProgress(ctx context.Context, sessionID string, userID, mediaID int64, position float64) error
	// BatchUpdateProgress stores playback positions ordered by observation time.
	BatchUpdateProgress(ctx context.Context, sessionID string, userID int64, updates []ProgressUpdate) error
	// MarkFinished stores completed playback progress for a media item.
	MarkFinished(ctx context.Context, userID, mediaID int64) error
	// MarkNotStarted clears saved playback progress and playback counters for a media item.
	MarkNotStarted(ctx context.Context, userID, mediaID int64) error
	// ListInProgress returns unfinished media with saved playback positions visible to the user.
	ListInProgress(ctx context.Context, userID int64) ([]model.Media, error)
}

// ProgressUpdate is one observed playback position from a client.
type ProgressUpdate struct {
	ListeningSessionID string
	MediaID            int64
	PositionSeconds    float64
	ObservedAt         time.Time
}

// MediaStreamer prepares authorized file results for HTTP streaming.
type MediaStreamer interface {
	// Open opens a file result and returns the headers/reader needed by the API.
	Open(ctx context.Context, file *FileResult, attachment bool) (*StreamResult, error)
	// Remux writes a remuxed stream to w for results where StreamResult.Remuxed is true.
	Remux(ctx context.Context, stream *StreamResult, w io.Writer) error
}

// PermissionsMatrix is the shape returned by ListPermissions.
type PermissionsMatrix struct {
	Sets        []model.Set           `json:"sets"`
	Users       []model.User          `json:"users"`
	Permissions []model.SetPermission `json:"permissions"`
}

// FileResult contains info for serving a file.
type FileResult struct {
	Path     string
	FileName string
	FileSize int64
	Duration float64 // DB-stored duration (seconds), used for remuxed streams.
}

// StreamResult contains an opened file and metadata needed for HTTP streaming.
type StreamResult struct {
	// Revision is captured from the opened descriptor, never a later path stat.
	Revision    string
	File        io.ReadSeekCloser
	Path        string
	FileName    string
	Size        int64
	ModTime     time.Time
	ContentType string
	Attachment  bool
	Remuxed     bool
	Duration    float64
}

// MediaDetail combines media with related data.
type MediaDetail struct {
	Media    *model.Media            `json:"media"`
	Tags     []model.Tag             `json:"tags"`
	Favorite bool                    `json:"favorite"`
	Note     *model.Note             `json:"note,omitempty"`
	Progress *model.PlaybackProgress `json:"progress,omitempty"`
}

// ResumeFrom returns the saved playback position in seconds, or 0 if none.
func (d *MediaDetail) ResumeFrom() float64 {
	if d.Progress != nil {
		return d.Progress.PositionSeconds
	}
	return 0
}
