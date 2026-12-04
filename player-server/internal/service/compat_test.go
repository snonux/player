package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.buetow.org/player/player-server/internal/model"
	"git.buetow.org/player/player-server/internal/repository"
	"git.buetow.org/player/player-server/internal/thumb"
	"git.buetow.org/player/player-server/internal/transcode"
)

// fakeRenditions is a RenditionProvider that records its calls.
type fakeRenditions struct {
	calls []transcode.Source
	err   error
}

func (f *fakeRenditions) Ensure(_ context.Context, src transcode.Source) (transcode.Rendition, error) {
	f.calls = append(f.calls, src)
	if f.err != nil {
		return transcode.Rendition{}, f.err
	}
	return transcode.Rendition{Path: "/cache/r.mp4", ContentType: "video/mp4", ETag: "tag"}, nil
}

// compatStore returns a store with one media item; user 1 is an admin, user 2
// has no permission on the item's set.
func compatStore(media *model.Media) *repository.MockStore {
	return &repository.MockStore{
		MediaRepo: repository.MockMediaRepo{
			GetMediaByIDFunc: func(_ context.Context, id int64) (*model.Media, error) {
				if media == nil || id != media.ID {
					return nil, nil
				}
				return media, nil
			},
		},
		UserRepo: repository.MockUserRepo{
			GetUserByIDFunc: func(_ context.Context, id int64) (*model.User, error) {
				return &model.User{ID: id, IsAdmin: id == 1}, nil
			},
		},
	}
}

func statusOf(err error) int {
	var s interface{ HTTPStatus() int }
	if errors.As(err, &s) {
		return s.HTTPStatus()
	}
	return 0
}

// mediaTree creates a media root with real files, because the service
// resolves symlinks before it hands a path to the transcoder. It returns the
// (symlink-free) root.
func mediaTree(t *testing.T, files ...string) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		path := filepath.Join(root, f)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("media"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestCompatStream_Success(t *testing.T) {
	root := mediaTree(t, "set/a.avi", "set/a.wma")
	tests := []struct {
		name     string
		media    *model.Media
		wantKind transcode.Kind
	}{
		{"video", &model.Media{ID: 5, Type: model.MediaTypeVideo, FileName: "a.avi", AbsPath: filepath.Join(root, "set/a.avi")}, transcode.KindVideo},
		{"audio", &model.Media{ID: 5, Type: model.MediaTypeAudio, FileName: "a.wma", AbsPath: filepath.Join(root, "set/a.wma")}, transcode.KindAudio},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			renditions := &fakeRenditions{}
			svc := NewCompatStreamService(NewAccessHelper(compatStore(tt.media)), nil, renditions, root)
			got, err := svc.CompatStream(context.Background(), 5, 1)
			if err != nil || got == nil || got.Path != "/cache/r.mp4" {
				t.Fatalf("CompatStream = %+v, %v", got, err)
			}
			want := transcode.Source{MediaID: 5, Path: tt.media.AbsPath, Kind: tt.wantKind, Requester: "user:1"}
			if len(renditions.calls) != 1 || renditions.calls[0] != want {
				t.Errorf("source = %+v, want %+v", renditions.calls, want)
			}
		})
	}
}

// rejection is a request the service must refuse before any transcode starts.
type rejection struct {
	name       string
	media      *model.Media
	mediaID    int64
	userID     int64
	wantErr    error
	wantStatus int
}

func compatRejections(t *testing.T, root string) []rejection {
	t.Helper()
	deleted := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	avi := filepath.Join(root, "set/a.avi")
	// A link inside the media root that points at a file outside of it.
	secret := filepath.Join(t.TempDir(), "secret.avi")
	if err := os.WriteFile(secret, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "set/link.avi")
	if err := os.Symlink(secret, link); err != nil {
		t.Fatal(err)
	}
	video := func(m model.Media) *model.Media {
		m.ID, m.SetID, m.Type = 5, 1, model.MediaTypeVideo
		return &m
	}
	return []rejection{
		{"no access", video(model.Media{FileName: "a.avi", AbsPath: avi}), 5, 2, ErrForbidden, http.StatusForbidden},
		{"unknown id", video(model.Media{FileName: "a.avi", AbsPath: avi}), 99, 1, ErrNotFound, http.StatusNotFound},
		{"soft deleted", video(model.Media{FileName: "a.avi", AbsPath: avi, DeletedAt: &deleted}), 5, 1, ErrNotFound, http.StatusNotFound},
		{"image media", &model.Media{ID: 5, Type: model.MediaTypeImage, FileName: "a.jpg", AbsPath: filepath.Join(root, "set/a.jpg")}, 5, 1, ErrNotTranscodable, http.StatusUnsupportedMediaType},
		// Media that plays natively is not transcoded on request.
		{"native mp4", video(model.Media{FileName: "a.mp4", Codec: "h264/aac", AbsPath: filepath.Join(root, "set/a.mp4")}), 5, 1, ErrCompatNotNeeded, http.StatusBadRequest},
		{"path outside media root", video(model.Media{FileName: "secret.avi", AbsPath: secret}), 5, 1, ErrForbidden, http.StatusForbidden},
		{"symlink leaving media root", video(model.Media{FileName: "link.avi", AbsPath: link}), 5, 1, ErrForbidden, http.StatusForbidden},
		{"file missing on disk", video(model.Media{FileName: "gone.avi", AbsPath: filepath.Join(root, "set/gone.avi")}), 5, 1, ErrNotFound, http.StatusNotFound},
	}
}

func TestCompatStream_Rejections(t *testing.T) {
	root := mediaTree(t, "set/a.avi", "set/a.jpg", "set/a.mp4")
	for _, tt := range compatRejections(t, root) {
		t.Run(tt.name, func(t *testing.T) {
			renditions := &fakeRenditions{}
			svc := NewCompatStreamService(NewAccessHelper(compatStore(tt.media)), nil, renditions, root)
			_, err := svc.CompatStream(context.Background(), tt.mediaID, tt.userID)
			if !errors.Is(err, tt.wantErr) || statusOf(err) != tt.wantStatus {
				t.Fatalf("error = %v (status %d), want %v (status %d)", err, statusOf(err), tt.wantErr, tt.wantStatus)
			}
			if len(renditions.calls) != 0 {
				t.Error("the transcoder must not be reached")
			}
			// These errors are shown to clients: no server paths in them.
			if strings.Contains(err.Error(), root) {
				t.Errorf("error leaks a server path: %v", err)
			}
		})
	}
}

func TestCompatStream_ProviderErrors(t *testing.T) {
	root := mediaTree(t, "set/a.avi")
	media := &model.Media{ID: 5, Type: model.MediaTypeVideo, FileName: "a.avi", AbsPath: filepath.Join(root, "set/a.avi")}
	withPath := func(sentinel error) error { return fmt.Errorf("%w: stat %s: no such file", sentinel, media.AbsPath) }
	ffmpegErr := errors.New("ffmpeg transcode: exit status 1")

	tests := []struct {
		name       string
		ensureErr  error
		wantErr    error
		wantStatus int    // 0: not a client-facing sentinel, the API answers 500
		wantText   string // exact client-facing text for sentinels
	}{
		{"still transcoding", transcode.ErrPending, ErrTranscodePending, http.StatusServiceUnavailable, "transcode in progress"},
		{"source changed mid-run", withPath(transcode.ErrSourceChanged), ErrTranscodePending, http.StatusServiceUnavailable, "transcode in progress"},
		{"transcoder busy", transcode.ErrBusy, ErrTranscodeBusy, http.StatusServiceUnavailable, "transcoder busy"},
		{"shutting down", transcode.ErrClosed, ErrTranscodeBusy, http.StatusServiceUnavailable, "transcoder busy"},
		{"disk full", withPath(transcode.ErrNoSpace), ErrTranscodeNoSpace, http.StatusInsufficientStorage, "insufficient storage for transcode"},
		{"rendition over budget", withPath(transcode.ErrTooLarge), ErrTranscodeNoSpace, http.StatusInsufficientStorage, "insufficient storage for transcode"},
		{"source file missing", withPath(transcode.ErrSourceMissing), ErrNotFound, http.StatusNotFound, "not found"},
		{"ffmpeg failure", ffmpegErr, ffmpegErr, 0, ""},
		{"failed recently", transcode.ErrFailedRecently, transcode.ErrFailedRecently, 0, ""},
		{"aborted by shutdown", transcode.ErrAborted, transcode.ErrAborted, 0, ""},
		{"cancelled request", context.Canceled, context.Canceled, 0, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := NewCompatStreamService(NewAccessHelper(compatStore(media)), nil, &fakeRenditions{err: tt.ensureErr}, root)
			_, err := svc.CompatStream(context.Background(), 5, 1)
			if !errors.Is(err, tt.wantErr) || statusOf(err) != tt.wantStatus {
				t.Fatalf("error = %v (status %d), want %v (status %d)", err, statusOf(err), tt.wantErr, tt.wantStatus)
			}
			if tt.wantStatus != 0 && err.Error() != tt.wantText {
				t.Errorf("client-facing text = %q, want exactly %q", err.Error(), tt.wantText)
			}
		})
	}
}

// sharedCase is one SharedCompatStream scenario.
type sharedCase struct {
	name      string
	share     *model.Share
	media     *model.Media
	ensureErr error
	wantErr   error // nil: success
}

func sharedCases(root string) []sharedCase {
	now := newMockClock().T
	video := &model.Media{ID: 5, Type: model.MediaTypeVideo, FileName: "a.flv", AbsPath: filepath.Join(root, "set/a.flv")}
	image := &model.Media{ID: 5, Type: model.MediaTypeImage, FileName: "a.png", AbsPath: filepath.Join(root, "set/a.png")}
	native := &model.Media{ID: 5, Type: model.MediaTypeVideo, FileName: "a.mp4", AbsPath: filepath.Join(root, "set/a.mp4")}
	one := 1
	valid := &model.Share{Token: "tok", MediaID: 5, ExpiresAt: now.Add(time.Hour)}
	expired := &model.Share{Token: "tok", MediaID: 5, ExpiresAt: now.Add(-time.Hour)}
	usedUp := &model.Share{Token: "tok", MediaID: 5, ExpiresAt: now.Add(time.Hour), MaxUses: &one, UsedCount: 1}
	boom := errors.New("ffmpeg transcode: exit status 1")
	return []sharedCase{
		{name: "ok", share: valid, media: video},
		{name: "unknown token", media: video, wantErr: ErrShareNotFound},
		{name: "expired", share: expired, media: video, wantErr: ErrShareExpired},
		{name: "max uses reached", share: usedUp, media: video, wantErr: ErrShareExpired},
		{name: "media gone", share: valid, wantErr: ErrMediaNotFound},
		{name: "image media", share: valid, media: image, wantErr: ErrNotTranscodable},
		{name: "native media", share: valid, media: native, wantErr: ErrCompatNotNeeded},
		{name: "pending", share: valid, media: video, ensureErr: transcode.ErrPending, wantErr: ErrTranscodePending},
		{name: "busy", share: valid, media: video, ensureErr: transcode.ErrBusy, wantErr: ErrTranscodeBusy},
		{name: "ffmpeg failure", share: valid, media: video, ensureErr: boom, wantErr: boom},
	}
}

// SharedCompatStream never counts a share use itself, whatever the outcome:
// the API layer settles the viewing (EnsureShareViewing) only when it is certain to
// deliver content.
func TestSharedCompatStream(t *testing.T) {
	root := mediaTree(t, "set/a.flv", "set/a.png", "set/a.mp4")
	for _, tt := range sharedCases(root) {
		t.Run(tt.name, func(t *testing.T) {
			uses := 0
			store := compatStore(tt.media)
			store.ShareRepo = repository.MockShareRepo{
				GetShareByTokenFunc: func(context.Context, string) (*model.Share, error) { return tt.share, nil },
				UseShareFunc: func(context.Context, string, time.Time) (bool, error) {
					uses++
					return true, nil
				},
			}
			helper := NewAccessHelper(store)
			renditions := &fakeRenditions{err: tt.ensureErr}
			svc := NewCompatStreamService(helper, NewShareService(store, newMockClock(), helper), renditions, root)

			got, err := svc.SharedCompatStream(context.Background(), "tok", "")
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("error = %v, want %v", err, tt.wantErr)
			}
			if uses != 0 {
				t.Errorf("SharedCompatStream consumed %d share uses, want none", uses)
			}
			// Every share request uses the one common requester budget.
			if tt.wantErr == nil && (got == nil || renditions.calls[0].Requester != shareRequester) {
				t.Errorf("rendition %+v, source %+v", got, renditions.calls)
			}
		})
	}
}

// EnsureShareViewing is the one place a compat share use is counted. It is
// atomic in the store, so a share whose last use was taken meanwhile (by
// another request, or while the rendition was being produced) is refused.
func TestCompatStreamService_EnsureShareViewing(t *testing.T) {
	tests := []struct {
		name    string
		used    bool
		wantErr error
	}{
		{"counts one use", true, nil},
		{"share ran out meanwhile", false, ErrShareExpired},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var tokens []string
			store := compatStore(nil)
			store.ShareRepo = repository.MockShareRepo{
				GetShareByTokenFunc: existingShare,
				UseShareFunc: func(_ context.Context, token string, _ time.Time) (bool, error) {
					tokens = append(tokens, token)
					return tt.used, nil
				},
			}
			helper := NewAccessHelper(store)
			svc := NewCompatStreamService(helper, NewShareService(store, newMockClock(), helper), &fakeRenditions{}, "")
			if _, err := svc.EnsureShareViewing(context.Background(), "tok", ""); !errors.Is(err, tt.wantErr) {
				t.Fatalf("error = %v, want %v", err, tt.wantErr)
			}
			if len(tokens) != 1 || tokens[0] != "tok" {
				t.Errorf("store asked for %v, want one use of tok", tokens)
			}
		})
	}
}

// existingShare is a store lookup that finds a share valid for another hour.
func existingShare(_ context.Context, token string) (*model.Share, error) {
	return &model.Share{Token: token, MediaID: 5, ExpiresAt: newMockClock().T.Add(time.Hour)}, nil
}

func TestEnsureShareViewing_StoreError(t *testing.T) {
	store := &repository.MockStore{ShareRepo: repository.MockShareRepo{
		GetShareByTokenFunc: existingShare,
		UseShareFunc:        func(context.Context, string, time.Time) (bool, error) { return false, errors.New("db down") },
	}}
	_, err := NewShareService(store, newMockClock(), NewAccessHelper(store)).EnsureShareViewing(context.Background(), "tok", "")
	if err == nil || errors.Is(err, ErrShareExpired) {
		t.Fatalf("error = %v, want the store error", err)
	}
}

func TestResolveSourcePath(t *testing.T) {
	root := mediaTree(t, "set/a.avi", "other/b.avi")
	// A symlinked directory inside the root that stays inside is fine.
	if err := os.Symlink(filepath.Join(root, "other"), filepath.Join(root, "set/alias")); err != nil {
		t.Fatal(err)
	}
	// The media root itself may be a symlink (e.g. to a mounted volume).
	rootLink := filepath.Join(t.TempDir(), "media")
	if err := os.Symlink(root, rootLink); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, root, path, want string
		wantErr                error
	}{
		{"plain file", root, filepath.Join(root, "set/a.avi"), filepath.Join(root, "set/a.avi"), nil},
		{"link staying inside", root, filepath.Join(root, "set/alias/b.avi"), filepath.Join(root, "other/b.avi"), nil},
		{"symlinked root", rootLink, filepath.Join(rootLink, "set/a.avi"), filepath.Join(root, "set/a.avi"), nil},
		{"dot-dot escape", root, filepath.Join(root, "set/../../etc/passwd"), "", ErrNotFound},
		{"missing file", root, filepath.Join(root, "set/none.avi"), "", ErrNotFound},
		{"missing root", filepath.Join(root, "absent"), filepath.Join(root, "set/a.avi"), "", ErrNotFound},
		{"no root configured", "", "/anything/at/all", "/anything/at/all", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := resolveSourcePath(tt.root, tt.path)
			if got != tt.want || !errors.Is(err, tt.wantErr) {
				t.Errorf("resolveSourcePath = %q, %v; want %q, %v", got, err, tt.want, tt.wantErr)
			}
		})
	}
}

func TestPathWithinRoot(t *testing.T) {
	tests := []struct {
		root, path string
		want       bool
	}{
		{"", "/anything", true},
		{"/media", "/media/set/a.avi", true},
		{"/media/", "/media/set/a.avi", true},
		{"/media", "/media/../etc/passwd", false},
		{"/media", "/mediaevil/a.avi", false},
		{"/media", "/media", false},
		{"/media", "", false},
	}
	for _, tt := range tests {
		if got := pathWithinRoot(tt.root, tt.path); got != tt.want {
			t.Errorf("pathWithinRoot(%q, %q) = %v, want %v", tt.root, tt.path, got, tt.want)
		}
	}
}

func TestBuildPlaybackHint_PlaybackURL(t *testing.T) {
	tests := []struct {
		name       string
		media      model.Media
		wantURL    string
		transcoded bool
	}{
		{"native mp4", model.Media{ID: 42, Type: model.MediaTypeVideo, FileName: "a.mp4", Codec: "h264/aac"}, "/api/v1/media/42/stream", false},
		// mkv sets the broad needs_transcode heuristic but plays natively.
		{"mkv stays on stream", model.Media{ID: 42, Type: model.MediaTypeVideo, FileName: "a.mkv", Codec: "h264"}, "/api/v1/media/42/stream", false},
		{"avi", model.Media{ID: 42, Type: model.MediaTypeVideo, FileName: "a.avi", Codec: "mpeg4"}, "/api/v1/media/42/compat", true},
		{"wma", model.Media{ID: 42, Type: model.MediaTypeAudio, FileName: "a.wma", Codec: "wmav2"}, "/api/v1/media/42/compat", true},
		{"mkv with ac3 audio", model.Media{ID: 42, Type: model.MediaTypeVideo, FileName: "a.mkv", Codec: "h264/ac3"}, "/api/v1/media/42/compat", true},
		{"image", model.Media{ID: 42, Type: model.MediaTypeImage, FileName: "a.jpg"}, "/api/v1/media/42/stream", false},
		// Audio media is judged by its audio codec only.
		{"ogg audio with theora track", model.Media{ID: 42, Type: model.MediaTypeAudio, FileName: "a.ogg", Codec: "theora/vorbis"}, "/api/v1/media/42/stream", false},
		{"mp3 with cover art (old row)", model.Media{ID: 42, Type: model.MediaTypeAudio, FileName: "a.mp3", Codec: "mjpeg/mp3"}, "/api/v1/media/42/stream", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hint := buildPlaybackHint(&tt.media)
			if hint.PlaybackURL != tt.wantURL || hint.Transcoded != tt.transcoded {
				t.Errorf("playback_url=%q transcoded=%v, want %q %v", hint.PlaybackURL, hint.Transcoded, tt.wantURL, tt.transcoded)
			}
			if hint.StreamURL != "/api/v1/media/42/stream" {
				t.Errorf("stream_url must always be the original, got %q", hint.StreamURL)
			}
		})
	}
}

// needs_transcode (the broad heuristic) may be true where transcoded is not,
// but it must never claim "plays natively" for something flagged transcoded,
// and an audio item's codec is reported as its audio codec.
func TestBuildPlaybackHint_Consistency(t *testing.T) {
	tests := []struct {
		name                   string
		media                  model.Media
		wantVideo, wantAudio   string
		transcoded, needsTrans bool
	}{
		{"theora video in ogg", model.Media{Type: model.MediaTypeVideo, FileName: "a.ogg", Codec: "theora/vorbis"}, "theora", "vorbis", true, true},
		{"theora in webm", model.Media{Type: model.MediaTypeVideo, FileName: "a.webm", Codec: "theora"}, "theora", "", true, true},
		{"mp3 audio", model.Media{Type: model.MediaTypeAudio, FileName: "a.mp3", Codec: "mp3"}, "", "mp3", false, false},
		{"wma audio", model.Media{Type: model.MediaTypeAudio, FileName: "a.wma", Codec: "wmav2"}, "", "wmav2", true, true},
		{"mp4 with ac3", model.Media{Type: model.MediaTypeVideo, FileName: "a.mp4", Codec: "h264/ac3"}, "h264", "ac3", true, true},
		{"mp4 h264 aac", model.Media{Type: model.MediaTypeVideo, FileName: "a.mp4", Codec: "h264/aac"}, "h264", "aac", false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := buildPlaybackHint(&tt.media)
			if h.VideoCodec != tt.wantVideo || h.AudioCodec != tt.wantAudio {
				t.Errorf("codecs = %q/%q, want %q/%q", h.VideoCodec, h.AudioCodec, tt.wantVideo, tt.wantAudio)
			}
			if h.Transcoded != tt.transcoded || h.NeedsTranscode != tt.needsTrans {
				t.Errorf("transcoded=%v needs_transcode=%v, want %v %v", h.Transcoded, h.NeedsTranscode, tt.transcoded, tt.needsTrans)
			}
			if h.Transcoded && !h.NeedsTranscode {
				t.Error("transcoded media reported as playing natively")
			}
		})
	}
}

func TestGetSharedMedia_PlaybackURL(t *testing.T) {
	now := newMockClock().T
	tests := []struct {
		name       string
		media      *model.Media
		wantURL    string
		transcoded bool
	}{
		{"native", &model.Media{ID: 1, Type: model.MediaTypeVideo, FileName: "a.mp4"}, "/s/tok/stream", false},
		{"legacy", &model.Media{ID: 1, Type: model.MediaTypeVideo, FileName: "a.wmv"}, "/s/tok/compat", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := compatStore(tt.media)
			store.ShareRepo = repository.MockShareRepo{
				GetShareByTokenFunc: func(context.Context, string) (*model.Share, error) {
					return &model.Share{Token: "tok", MediaID: 1, ExpiresAt: now.Add(time.Hour)}, nil
				},
			}
			res, err := NewShareService(store, newMockClock(), NewAccessHelper(store)).GetSharedMedia(context.Background(), ShareAccess{Token: "tok"})
			if err != nil {
				t.Fatalf("GetSharedMedia: %v", err)
			}
			if res.PlaybackURL != tt.wantURL || res.Transcoded != tt.transcoded || res.StreamURL != "/s/tok/stream" {
				t.Errorf("got playback_url=%q transcoded=%v stream_url=%q", res.PlaybackURL, res.Transcoded, res.StreamURL)
			}
		})
	}
}

// Purging an item removes everything derived from it: the generated
// thumbnail (task 683) and the cached transcode renditions, here with the
// real cache and real files. If the row cannot be deleted the item still
// exists, and both must stay.
func TestGCWorker_PurgeRemovesThumbnailAndRenditions(t *testing.T) {
	for _, rowDeleted := range []bool{true, false} {
		name := map[bool]string{true: "purged", false: "row delete fails"}[rowDeleted]
		t.Run(name, func(t *testing.T) {
			now := newMockClock().T
			root, cacheDir := t.TempDir(), t.TempDir()
			video := filepath.Join(root, "set", "clip.avi")
			videoThumb := thumb.ThumbnailPathFor(video)
			rendition := filepath.Join(cacheDir, "m1-10-1-v3.mp4")
			other := filepath.Join(cacheDir, "m11-10-1-v3.mp4") // another item's
			for _, f := range []string{video, videoThumb, rendition, other} {
				writeThumbFile(t, f)
			}
			deletedAt := now.Add(-8 * 24 * time.Hour)
			store := &repository.MockStore{MediaRepo: repository.MockMediaRepo{
				ListDeletedMediaFunc: func(context.Context) ([]model.Media, error) {
					return []model.Media{{ID: 1, RelPath: "clip.avi", AbsPath: video, ThumbnailPath: videoThumb, DeletedAt: &deletedAt}}, nil
				},
				HardDeleteMediaFunc: func(context.Context, int64) error {
					if !rowDeleted {
						return errors.New("database is locked")
					}
					return nil
				},
			}}
			cache := transcode.NewCache(context.Background(), nil, newMockClock(), nil, transcode.Options{Dir: cacheDir, MaxBytes: 1 << 20})
			w := NewGCWorker(store, newMockClock(), root, time.Minute, nil).WithRenditionCache(cache)
			if err := w.RunOnce(); err != nil {
				t.Fatal(err)
			}
			if gone := !fileExists(videoThumb); gone != rowDeleted {
				t.Errorf("thumbnail removed = %v, want %v", gone, rowDeleted)
			}
			if gone := !fileExists(rendition); gone != rowDeleted {
				t.Errorf("rendition removed = %v, want %v", gone, rowDeleted)
			}
			if !fileExists(other) {
				t.Error("rendition of another media item was removed")
			}
		})
	}
}

// fakeRenditionGC records what the GC worker asks of the transcode cache.
type fakeRenditionGC struct {
	pruned  int
	removed []int64
	err     error
}

func (f *fakeRenditionGC) Prune(context.Context) error { f.pruned++; return f.err }
func (f *fakeRenditionGC) Remove(id int64) error       { f.removed = append(f.removed, id); return f.err }

func TestGCWorker_MaintainsRenditionCache(t *testing.T) {
	root := t.TempDir()
	now := newMockClock().T
	old := now.Add(-8 * 24 * time.Hour)
	recent := now.Add(-time.Hour)
	trash := []model.Media{
		{ID: 1, AbsPath: filepath.Join(root, "nonexistent", "old.avi"), DeletedAt: &old},
		{ID: 2, AbsPath: filepath.Join(root, "nonexistent", "new.avi"), DeletedAt: &recent},
	}

	tests := []struct {
		name        string
		listErr     error
		cacheErr    error
		wantRemoved []int64
	}{
		{name: "removes renditions of hard-deleted media and prunes", wantRemoved: []int64{1}},
		// Cache errors are logged, never fatal for the GC run.
		{name: "cache errors are tolerated", cacheErr: errors.New("disk"), wantRemoved: []int64{1}},
		// Pruning is independent of the trash listing.
		{name: "prunes even when listing trash fails", listErr: errors.New("db")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &repository.MockStore{MediaRepo: repository.MockMediaRepo{
				ListDeletedMediaFunc: func(context.Context) ([]model.Media, error) { return trash, tt.listErr },
				HardDeleteMediaFunc:  func(context.Context, int64) error { return nil },
			}}
			cache := &fakeRenditionGC{err: tt.cacheErr}
			w := NewGCWorker(store, newMockClock(), root, time.Minute, nil).WithRenditionCache(cache)
			if err := w.RunOnce(); err != nil {
				t.Fatalf("RunOnce: %v", err)
			}
			if cache.pruned != 1 {
				t.Errorf("Prune calls = %d, want 1", cache.pruned)
			}
			if fmt.Sprint(cache.removed) != fmt.Sprint(tt.wantRemoved) {
				t.Errorf("removed = %v, want %v", cache.removed, tt.wantRemoved)
			}
		})
	}
}
