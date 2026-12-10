package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"git.buetow.org/player/player-server/internal/model"
)

type lyricStoreFixture struct{}

func (lyricStoreFixture) HasProviderLyrics(context.Context, int64, int64) (bool, error) {
	return false, nil
}
func (lyricStoreFixture) LoadProviderLyrics(context.Context, int64, int64, string) ([]byte, error) {
	return nil, nil
}
func (lyricStoreFixture) SaveProviderLyrics(context.Context, int64, int64, string, []byte) error {
	return nil
}
func (lyricStoreFixture) DeleteProviderLyrics(context.Context, int64, int64) error { return nil }

func TestProviderLyricsHTTPBoundsAndRedirect(t *testing.T) {
	media := &model.Media{Music: &model.MusicMetadata{Title: "Song", Artist: "Artist"}}
	for _, tt := range []struct {
		name, body string
		status     int
		fail       bool
	}{
		{"rich", `{"synced":true,"lines":[{"text":"Hello world","start":0,"words":[{"text":"Hello ","start":0},{"text":"world","start":1}]}]}`, 200, false},
		{"empty", "", 204, false},
		{"error", "", 503, true},
		{"redirect", "", 302, true},
		{"too large", strings.Repeat("x", 1024*1024+1), 200, true},
		{"invalid JSON", "{", 200, true},
		{"unordered", `{"synced":true,"lines":[{"text":"later","start":2},{"text":"earlier","start":1}]}`, 200, true},
		{"negative", `{"synced":true,"lines":[{"text":"bad","start":-1}]}`, 200, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			count := 0
			fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				count++
				if r.URL.Path != "/lookup" {
					t.Error("followed provider redirect")
				}
				if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
					t.Error("forwarded credentials")
				}
				w.Header().Set("Location", "/redirect")
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer fixture.Close()
			p := &ProviderLyrics{endpoint: fixture.URL + "/lookup", client: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
			result, err := p.fetch(context.Background(), media)
			if (err != nil) != tt.fail {
				t.Fatalf("result=%+v error=%v", result, err)
			}
			if count != 1 {
				t.Fatal("unexpected request count", count)
			}
		})
	}
	for _, endpoint := range []string{"", "file:///etc/passwd", "http://user:password@localhost/", "https://provider.test/#fragment"} {
		if NewProviderLyrics(endpoint, lyricStoreFixture{}) != nil {
			t.Fatal("enabled invalid endpoint", endpoint)
		}
	}
}

func TestProviderLyricsIdentityMemoAndCancellation(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "song.mp3")
	if err := os.WriteFile(path, []byte("first"), 0600); err != nil {
		t.Fatal(err)
	}
	p := &ProviderLyrics{endpoint: "http://fixture/lookup", memo: map[string]string{}}
	media := &model.Media{AbsPath: path, Music: &model.MusicMetadata{Title: "Song", Artist: "Artist"}}
	identity := func() string {
		t.Helper()
		value, err := p.contentIdentity(context.Background(), root, media, true)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	first := identity()
	if first != identity() {
		t.Fatal("unstable memo")
	}
	media.Music.Title = "Retagged"
	retagged := identity()
	if first == retagged {
		t.Fatal("tags reused identity")
	}
	p.endpoint = "http://different/lookup"
	if identity() == retagged {
		t.Fatal("provider config reused identity")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.contentIdentity(ctx, root, &model.Media{AbsPath: path}, true); err == nil {
		t.Fatal("ignored cancellation")
	}
	if err := os.Truncate(path, 512*1024*1024+1); err != nil {
		t.Fatal(err)
	}
	if _, err := p.contentIdentity(context.Background(), root, media, true); err == nil {
		t.Fatal("unbounded source hashing")
	}
}

type storedLyricFixture struct{ lyricStoreFixture }

func (storedLyricFixture) HasProviderLyrics(context.Context, int64, int64) (bool, error) {
	return true, nil
}
func (storedLyricFixture) LoadProviderLyrics(context.Context, int64, int64, string) ([]byte, error) {
	return []byte(`{"synced":false,"lines":[{"text":"saved"}]}`), nil
}

// D2: reading saved provider lyrics does not wait for (or fail on) another
// user's fetch holding the gate, once the identity is known.
func TestProviderLyrics_SavedLyricsServedWhileFetchRuns(t *testing.T) {
	f := newTwoLibraryFixture(t)
	ctx := context.Background()
	id := musicMedia(f, t, f.rootA, f.setA, "song.mp3")
	p := NewProviderLyrics("https://provider.test/lookup", storedLyricFixture{})
	svc := NewMediaService(f.store, newMockClock(), f.rootA, nil, nil).WithLyricsProvider(p)
	if got, err := svc.GetLyrics(ctx, id, f.admin); err != nil || got.ProviderState != "ready" {
		t.Fatalf("first read: %+v %v", got, err)
	}
	p.gate <- struct{}{} // another user's fetch is running
	defer func() { <-p.gate }()
	got, err := svc.GetLyrics(ctx, id, f.admin)
	if err != nil || got.ProviderState != "ready" || len(got.Lines) != 1 || got.Lines[0].Text != "saved" {
		t.Fatalf("read during a fetch: %+v %v", got, err)
	}
}

// statInfo wraps a FileInfo with a replacement Sys() value.
type statInfo struct {
	os.FileInfo
	sys any
}

func (i statInfo) Sys() any { return i.sys }

// 7w4: the identity memo key ignores atime (every read may advance it), but a
// different mtime, inode, or ctime still changes it. os.Chtimes cannot move
// atime alone (it bumps ctime), so the atime-only case edits a copy of the
// real stat structure instead.
func TestProviderLyricsIdentityStampIgnoresAtime(t *testing.T) {
	path := filepath.Join(t.TempDir(), "song.mp3")
	if err := os.WriteFile(path, []byte("audio"), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	sys := reflect.ValueOf(info.Sys())
	if sys.Kind() != reflect.Pointer || sys.IsNil() {
		t.Skip("no stat structure on this OS")
	}
	stamp := func(edit func(reflect.Value)) string {
		copied := reflect.New(sys.Elem().Type())
		copied.Elem().Set(sys.Elem())
		if edit != nil {
			edit(copied.Elem())
		}
		return identityStamp(path, statInfo{info, copied.Interface()}, []byte("tags"), "http://fixture/lookup")
	}
	bump := func(names ...string) func(reflect.Value) {
		return func(v reflect.Value) {
			for _, name := range names {
				if field := v.FieldByName(name); field.IsValid() {
					field.Set(reflect.Zero(field.Type()))
				}
			}
		}
	}
	base := stamp(nil)
	if stamp(bump("Atim", "Atimespec", "Atime", "Atimensec")) != base {
		t.Fatal("atime change altered the memo key")
	}
	if stamp(bump("Ino")) == base || stamp(bump("Ctim", "Ctimespec", "Ctime", "Ctimensec")) == base {
		t.Fatal("inode or ctime change kept the memo key")
	}
	later := time.Now().Add(2 * time.Hour)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	if moved, _ := os.Stat(path); identityStamp(path, moved, []byte("tags"), "http://fixture/lookup") == base {
		t.Fatal("mtime change kept the memo key")
	}
}
