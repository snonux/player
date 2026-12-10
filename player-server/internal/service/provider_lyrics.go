package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"syscall"
	"time"

	"git.buetow.org/player/player-server/internal/model"
	"git.buetow.org/player/player-server/internal/probe"
	"git.buetow.org/player/player-server/internal/repository"
)

// ProviderLyrics owns one explicitly configured, account-scoped lyric agent.
type ProviderLyrics struct {
	endpoint string
	store    repository.ProviderLyricsRepo
	client   *http.Client
	gate     chan struct{}     // one fetch or hash at a time
	memoMu   sync.Mutex        // guards memo; never held while hashing
	memo     map[string]string // content identities by file stamp; at most 128 entries
}

// errIdentityNotCached: the identity is not memoised and needs hashing.
var errIdentityNotCached = errors.New("content identity not cached")

// NewProviderLyrics creates an optional adapter. Invalid URLs leave it disabled.
func NewProviderLyrics(endpoint string, store repository.ProviderLyricsRepo) *ProviderLyrics {
	u, err := url.Parse(endpoint)
	if err != nil || u.User != nil || u.Fragment != "" || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || store == nil {
		return nil
	}
	return &ProviderLyrics{endpoint: endpoint, store: store, gate: make(chan struct{}, 1), memo: make(map[string]string), client: &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func (s *browseService) loadLyrics(ctx context.Context, media *model.Media, user int64, action string) *Lyrics {
	root := mediaLibraryRoot(ctx, s.store, s.mediaRoot, media)
	local := localLyrics(ctx, root, media)
	p := s.lyricsProvider
	if p == nil || media.Type != model.MediaTypeAudio {
		return local
	}
	local.ProviderEnabled = true
	local.ProviderState = "unfetched"
	if action == "remove" {
		if err := p.store.DeleteProviderLyrics(ctx, user, media.ID); err != nil {
			local.ProviderState = "error"
		}
		return local
	}
	if len(local.Lines) > 0 {
		return local
	}
	if action != "fetch" {
		found, err := p.store.HasProviderLyrics(ctx, user, media.ID)
		if err != nil || !found {
			return local
		}
	}
	// Bound hashing and external work together, and refuse excess concurrent work.
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if action != "fetch" {
		// Reading stored lyrics needs no gate while the identity is known:
		// another user's fetch must not hide everyone's saved lyrics.
		identity, err := p.contentIdentity(ctx, root, media, false)
		if err == nil {
			return p.storedLyrics(ctx, user, media.ID, identity, local)
		}
		if !errors.Is(err, errIdentityNotCached) {
			local.ProviderState = "unavailable"
			return local
		}
	}
	select {
	case p.gate <- struct{}{}:
		defer func() { <-p.gate }()
	default:
		local.ProviderState = "busy"
		return local
	}
	identity, err := p.contentIdentity(ctx, root, media, true)
	if err != nil {
		local.ProviderState = "unavailable"
		return local
	}
	local = p.storedLyrics(ctx, user, media.ID, identity, local)
	if action != "fetch" {
		return local
	}
	fresh, fetchErr := p.fetch(ctx, media)
	// A provider response cannot displace newly added local lyrics or survive a
	// source replacement while the agent was working.
	current, err := s.helper.verifyAccess(ctx, media.ID, user)
	if err != nil {
		return &Lyrics{Lines: []LyricsLine{}}
	}
	if current.Type != model.MediaTypeAudio {
		return &Lyrics{Lines: []LyricsLine{}}
	}
	root = mediaLibraryRoot(ctx, s.store, s.mediaRoot, current)
	latest := localLyrics(ctx, root, current)
	if len(latest.Lines) > 0 {
		latest.ProviderEnabled = true
		return latest
	}
	next, err := p.contentIdentity(ctx, root, current, true)
	if err != nil || next != identity {
		return &Lyrics{Lines: []LyricsLine{}, ProviderEnabled: true, ProviderState: "unavailable"}
	}
	if fetchErr != nil {
		local.ProviderState = "error"
		return local
	}
	data, err := json.Marshal(fresh)
	if err != nil || p.store.SaveProviderLyrics(ctx, user, media.ID, identity, data) != nil {
		local.ProviderState = "error"
		return local
	}
	fresh.ProviderEnabled = true
	fresh.ProviderState = "ready"
	if len(fresh.Lines) == 0 {
		fresh.ProviderState = "empty"
	}
	return fresh
}

func (p *ProviderLyrics) fetch(ctx context.Context, media *model.Media) (*Lyrics, error) {
	u, err := url.Parse(p.endpoint)
	if err != nil {
		return nil, err
	}
	q := u.Query()
	if media.Music == nil || media.Music.Title == "" || media.Music.Artist == "" {
		return nil, fmt.Errorf("track tags required")
	}
	for key, value := range map[string]string{"title": media.Music.Title, "artist": media.Music.Artist, "album": media.Music.Album, "recording_mbid": media.Music.RecordingMBID} {
		if len(value) > 4096 {
			return nil, fmt.Errorf("track tags too long")
		}
		q.Set(key, value)
	}
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	response, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode == 204 {
		return &Lyrics{Lines: []LyricsLine{}}, nil
	}
	if response.StatusCode != 200 {
		return nil, fmt.Errorf("provider HTTP %d", response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, probe.MaxLyricsBytes+1))
	if err != nil {
		return nil, err
	}
	return decodeProviderLyrics(data)
}

func decodeProviderLyrics(data []byte) (*Lyrics, error) {
	if len(data) > probe.MaxLyricsBytes {
		return nil, fmt.Errorf("lyrics too large")
	}
	var value Lyrics
	if err := json.Unmarshal(data, &value); err != nil {
		return nil, err
	}
	if len(value.Lines) > 16384 {
		return nil, fmt.Errorf("too many lyric lines")
	}
	last := float64(-1)
	for i := range value.Lines {
		line := &value.Lines[i]
		if line.Start != nil && (math.IsNaN(*line.Start) || math.IsInf(*line.Start, 0) || *line.Start < 0 || *line.Start > 1e9) {
			return nil, fmt.Errorf("invalid lyric timing")
		}
		if value.Synced && (line.Start == nil || *line.Start < last) {
			return nil, fmt.Errorf("unordered lyrics")
		}
		if line.Start != nil {
			last = *line.Start
		}
		sanitizeRichLine(line)
	}
	if !validLyricLanguage(value.Language) {
		value.Language = ""
	}
	boundRichLyrics(&value)
	value.Source = "provider"
	value.ProviderEnabled = false
	value.ProviderState = ""
	if value.Lines == nil {
		value.Lines = []LyricsLine{}
	}
	return &value, nil
}

// storedLyrics returns the lyrics saved for identity, or local when none are.
func (p *ProviderLyrics) storedLyrics(ctx context.Context, user, mediaID int64, identity string, local *Lyrics) *Lyrics {
	cached, err := p.store.LoadProviderLyrics(ctx, user, mediaID, identity)
	if err != nil || len(cached) == 0 {
		return local
	}
	value, err := decodeProviderLyrics(cached)
	if err != nil {
		return local
	}
	value.ProviderEnabled = true
	value.ProviderState = "ready"
	if len(value.Lines) == 0 {
		value.ProviderState = "empty"
	}
	return value
}

// contentIdentity hashes the source (with its tags and the endpoint) into
// the key provider lyrics are stored under. A memoised identity is
// returned at once; otherwise, without hash, errIdentityNotCached. Hashing
// runs only while the caller holds the gate.
func (p *ProviderLyrics) contentIdentity(ctx context.Context, root string, media *model.Media, hash bool) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	path, err := resolveSourcePath(root, media.AbsPath)
	if err != nil {
		return "", err
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(realRoot, path)
	if err != nil {
		return "", err
	}
	dir, err := os.OpenRoot(realRoot)
	if err != nil {
		return "", err
	}
	defer func() { _ = dir.Close() }()
	file, err := dir.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	before, err := file.Stat()
	if err != nil || !before.Mode().IsRegular() || before.Size() > 512*1024*1024 {
		return "", fmt.Errorf("unavailable source")
	}
	tags, _ := json.Marshal(media.Music)
	stamp := identityStamp(path, before, tags, p.endpoint)
	p.memoMu.Lock()
	cached := p.memo[stamp]
	p.memoMu.Unlock()
	if cached != "" {
		return cached, nil
	}
	if !hash {
		return "", errIdentityNotCached
	}
	sum := sha256.New()
	_, _ = sum.Write([]byte(p.endpoint + "\x00" + string(tags) + "\x00"))
	buf := make([]byte, 64*1024)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, e := file.Read(buf)
		if n > 0 {
			total += int64(n)
			if total > 512*1024*1024 {
				return "", fmt.Errorf("source too large")
			}
			_, _ = sum.Write(buf[:n])
		}
		if e == io.EOF {
			break
		}
		if e != nil {
			return "", e
		}
	}
	after, err := file.Stat()
	if err != nil || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) || changedFileCheckpoint(before, after) {
		return "", fmt.Errorf("source changed")
	}
	identity := fmt.Sprintf("%x", sum.Sum(nil))
	p.memoMu.Lock()
	if len(p.memo) >= 128 {
		clear(p.memo)
	}
	p.memo[identityStamp(path, after, tags, p.endpoint)] = identity
	p.memoMu.Unlock()
	return identity, nil
}

// identityStamp keys the identity memo: path, size, mtime, inode identity
// (device and inode), ctime, tags, and endpoint. It must leave out atime: every
// open for reading may advance it, so a key including it (as the whole
// Stat_t once did) missed on the next read, which then needed the gate and
// reported "busy" while another fetch ran. ctime stays in, so an in-place
// edit that restores mtime still misses the memo.
func identityStamp(path string, info os.FileInfo, tags []byte, endpoint string) string {
	return fmt.Sprintf("%s:%d:%d:%s:%s:%s", path, info.Size(), info.ModTime().UnixNano(),
		statFields(info, "Dev", "Ino", "Ctim", "Ctimespec", "Ctime", "Ctimensec"), tags, endpoint)
}

// statFields formats the named fields of info.Sys() that exist on this OS
// (field names differ by platform); missing fields are skipped.
func statFields(info os.FileInfo, names ...string) string {
	v := reflect.ValueOf(info.Sys())
	if v.Kind() != reflect.Pointer || v.IsNil() || v.Elem().Kind() != reflect.Struct {
		return ""
	}
	v = v.Elem()
	out := ""
	for _, name := range names {
		if field := v.FieldByName(name); field.IsValid() {
			out += fmt.Sprintf("%s=%v;", name, field.Interface())
		}
	}
	return out
}

// Ignore atime (our read may update it), but detect in-place edits restoring
// mtime and inode replacement while hashing. Sys field names differ by OS.
func changedFileCheckpoint(before, after os.FileInfo) bool {
	if !os.SameFile(before, after) {
		return true
	}
	a, b := reflect.ValueOf(before.Sys()), reflect.ValueOf(after.Sys())
	if a.Kind() != reflect.Pointer || b.Kind() != reflect.Pointer || a.IsNil() || b.IsNil() {
		return false
	}
	a, b = a.Elem(), b.Elem()
	if a.Kind() != reflect.Struct || b.Kind() != reflect.Struct {
		return false
	}
	for _, field := range []string{"Ctim", "Ctimespec", "Ctime", "Ctimensec"} {
		x, y := a.FieldByName(field), b.FieldByName(field)
		if x.IsValid() && y.IsValid() && !reflect.DeepEqual(x.Interface(), y.Interface()) {
			return true
		}
	}
	return false
}
