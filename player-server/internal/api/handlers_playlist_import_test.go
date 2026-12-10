package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"git.buetow.org/player/player-server/internal"
	"git.buetow.org/player/player-server/internal/auth"
	"git.buetow.org/player/player-server/internal/clock"
	"git.buetow.org/player/player-server/internal/model"
	"git.buetow.org/player/player-server/internal/repository"
	"git.buetow.org/player/player-server/internal/service"
)

func TestPlaylistImportRoutes(t *testing.T) {
	store, err := repository.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	clk := &clock.MockClock{T: time.Now().UTC()}
	user, err := store.CreateUser(ctx, &model.User{Username: "import", PasswordHash: "x", CreatedAt: clk.T})
	must(err)
	set, err := store.CreateSet(ctx, &model.Set{Name: "Music", RootPath: "Music", CreatedAt: clk.T})
	must(err)
	must(store.GrantPermission(ctx, &model.SetPermission{UserID: user, SetID: set, Role: model.RoleViewer}))
	root := t.TempDir()
	must(os.MkdirAll(filepath.Join(root, "Music"), 0755))
	must(os.WriteFile(filepath.Join(root, "Music", "empty.m3u8"), []byte("#PLAYLIST:Empty import\n"), 0644))
	sm := auth.NewSessionManager(store, clk, time.Hour)
	browse := service.NewMediaService(store, clk, root, nil, nil)
	srv := newTestServer(t, store, nil, sm, &internal.Config{}, browse, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	srv.media.Playlists = service.NewPlaylistService(store, browse).WithImportRoot(root)
	cookie := addSessionCookie(t, store, sm, user)
	for _, prefix := range []string{"/api", "/api/v1"} {
		request := func(method, url, body string, authorized bool) *httptest.ResponseRecorder {
			r := httptest.NewRequest(method, prefix+url, strings.NewReader(body))
			if authorized {
				r.AddCookie(cookie)
			}
			w := httptest.NewRecorder()
			srv.ServeHTTP(w, r)
			return w
		}
		for _, route := range []string{"/playlists/import", "/playlists/missing/source"} {
			if w := request("POST", route, `{}`, false); w.Code != 401 {
				t.Fatalf("auth %d", w.Code)
			}
		}
		w := request("POST", "/playlists/import", `{"path":"Music/empty.m3u8","base":"folder","preview":true,"follow":true}`, true)
		if w.Code != 200 {
			t.Fatalf("preview %d %s", w.Code, w.Body)
		}
		var preview service.PlaylistImportPreview
		must(json.Unmarshal(w.Body.Bytes(), &preview))
		body, _ := json.Marshal(service.PlaylistImportRequest{Path: "Music/empty.m3u8", Base: "folder", Follow: true, Fingerprint: preview.Fingerprint})
		w = request("POST", "/playlists/import", string(body), true)
		if w.Code != 200 {
			t.Fatalf("import %d %s", w.Code, w.Body)
		}
		var result service.PlaylistImportPreview
		must(json.Unmarshal(w.Body.Bytes(), &result))
		id := result.Playlist.ID
		for _, method := range []string{"POST", "DELETE"} {
			w = request(method, "/playlists/"+id+"/source", ``, true)
			if w.Code != 200 {
				t.Fatalf("source %s %d %s", method, w.Code, w.Body)
			}
		}
		w = request("POST", "/playlists/import", `{"path":"/etc/passwd","base":"folder","preview":true}`, true)
		if w.Code != 400 || strings.Contains(w.Body.String(), root) {
			t.Fatalf("unsafe source %d %s", w.Code, w.Body)
		}
	}
}

// ew4: a path present in two readable libraries answers 409 with a message
// the clients show as is; library_id (accepted by the strict decoder) picks one.
func TestPlaylistImportAmbiguousLibrary(t *testing.T) {
	store, err := repository.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	clk := &clock.MockClock{T: time.Now().UTC()}
	rootA, rootB := t.TempDir(), t.TempDir()
	libA, err := store.EnsureDefaultMusicLibrary(ctx, rootA, clk.T)
	must(err)
	libB, err := store.CreateMusicLibrary(ctx, &model.MusicLibrary{Name: "B", RootPath: rootB, CreatedAt: clk.T})
	must(err)
	admin, err := store.CreateUser(ctx, &model.User{Username: "admin", PasswordHash: "x", IsAdmin: true, CreatedAt: clk.T})
	must(err)
	for _, lib := range []struct {
		id   int64
		root string
	}{{libA.ID, rootA}, {libB, rootB}} {
		_, err := store.CreateSet(ctx, &model.Set{LibraryID: lib.id, Name: "Music", RootPath: "Music", CreatedAt: clk.T})
		must(err)
		must(os.MkdirAll(filepath.Join(lib.root, "Music"), 0755))
		must(os.WriteFile(filepath.Join(lib.root, "Music", "list.m3u8"), []byte("#PLAYLIST:List\n"), 0644))
	}
	sm := auth.NewSessionManager(store, clk, time.Hour)
	browse := service.NewMediaService(store, clk, rootA, nil, nil)
	srv := newTestServer(t, store, nil, sm, &internal.Config{}, browse, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	srv.media.Playlists = service.NewPlaylistService(store, browse).WithImportRoot(rootA)
	cookie := addSessionCookie(t, store, sm, admin)
	request := func(body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/api/v1/playlists/import", strings.NewReader(body))
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		return w
	}
	w := request(`{"path":"Music/list.m3u8","base":"folder","preview":true}`)
	if w.Code != 409 || !strings.Contains(w.Body.String(), "more than one music library") {
		t.Fatalf("ambiguous preview %d %s", w.Code, w.Body)
	}
	// qw4: the 409 lists the candidate libraries (id and name) for a chooser.
	var conflict struct {
		Error     string `json:"error"`
		Libraries []struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
		} `json:"libraries"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &conflict); err != nil || len(conflict.Libraries) != 2 || conflict.Libraries[1].ID != libB || conflict.Libraries[1].Name != "B" || conflict.Error == "" {
		t.Fatalf("ambiguous preview body %s", w.Body)
	}
	w = request(`{"path":"Music/list.m3u8","base":"folder","preview":true,"library_id":` + strconv.FormatInt(libB, 10) + `}`)
	if w.Code != 200 {
		t.Fatalf("library preview %d %s", w.Code, w.Body)
	}
}

func (m *mockPingStore) ImportPlaylist(ctx context.Context, user int64, p model.Playlist, create bool) (bool, error) {
	return m.store.ImportPlaylist(ctx, user, p, create)
}
func (m *mockPingStore) PlaylistSources(ctx context.Context) ([]model.Playlist, error) {
	return m.store.PlaylistSources(ctx)
}
func (m *mockPingStore) DetachPlaylistSource(ctx context.Context, user int64, id string) (bool, error) {
	return m.store.DetachPlaylistSource(ctx, user, id)
}
