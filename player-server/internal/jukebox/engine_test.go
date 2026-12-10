package jukebox_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"git.buetow.org/player/player-server/internal/jukebox"
)

func TestEngine_Disabled(t *testing.T) {
	e := jukebox.New(jukebox.Options{Enabled: false, Adapter: jukebox.NewFake()})
	if _, err := e.Snapshot(context.Background(), true); err != jukebox.ErrDisabled {
		t.Fatalf("Snapshot: got %v", err)
	}
}

func TestEngine_PermissionAndIndependence(t *testing.T) {
	root := t.TempDir()
	track := filepath.Join(root, "a.mp3")
	fake := jukebox.NewFake()
	fake.SetDuration(30)
	e := jukebox.New(jukebox.Options{
		Enabled:   true,
		AdminOnly: true,
		Adapter:   fake,
		MediaRoot: root,
		Resolve: func(ctx context.Context, mediaID, userID int64) (string, float64, error) {
			return track, 30, nil
		},
	})
	session := "0123456789abcdef0123456789abcdef"
	_, err := e.Control(context.Background(), jukebox.Command{
		UserID: 2, IsAdmin: false, SessionID: session, Revision: 1, Action: "load", MediaID: 7,
	})
	if err != jukebox.ErrForbidden {
		t.Fatalf("non-admin: got %v", err)
	}
	st, err := e.Control(context.Background(), jukebox.Command{
		UserID: 1, IsAdmin: true, SessionID: session, Revision: 1, Action: "load", MediaID: 7, Position: 2,
	})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if st.State != "PLAYING" || st.Index != 0 || len(st.Queue) != 1 || st.Queue[0] != 7 {
		t.Fatalf("status after load: %+v", st)
	}
	if len(fake.Loads) != 1 || fake.Loads[0] != track {
		t.Fatalf("adapter loads: %v", fake.Loads)
	}
	if _, err := e.Control(context.Background(), jukebox.Command{
		UserID: 1, IsAdmin: true, SessionID: session, Revision: 1, Action: "volume", Volume: 40,
	}); err != nil {
		t.Fatalf("volume: %v", err)
	}
	if fake.Volume() != 40 {
		t.Fatalf("volume=%d", fake.Volume())
	}
	if _, err := e.Control(context.Background(), jukebox.Command{
		UserID: 1, IsAdmin: true, SessionID: session, Revision: 1, Action: "set_device", OutputID: "hdmi",
	}); err != nil {
		t.Fatalf("device: %v", err)
	}
	if fake.DeviceID() != "hdmi" {
		t.Fatalf("device=%s", fake.DeviceID())
	}
	if _, err := e.Control(context.Background(), jukebox.Command{
		UserID: 1, IsAdmin: true, SessionID: session, Revision: 1, Action: "seek", Position: 12,
	}); err != nil {
		t.Fatalf("seek: %v", err)
	}
	other := "fedcba9876543210fedcba9876543210"
	if _, err := e.Control(context.Background(), jukebox.Command{
		UserID: 3, IsAdmin: true, SessionID: other, Revision: 1, Action: "pause",
	}); err != jukebox.ErrConflict {
		t.Fatalf("foreign session: got %v", err)
	}
	if _, err := e.Control(context.Background(), jukebox.Command{
		UserID: 1, IsAdmin: true, SessionID: session, Revision: 2, Action: "stop",
	}); err != nil {
		t.Fatalf("stop: %v", err)
	}
}

func TestEngine_QueueAppendAndPathConfine(t *testing.T) {
	root := t.TempDir()
	inside := filepath.Join(root, "ok.flac")
	fake := jukebox.NewFake()
	e := jukebox.New(jukebox.Options{
		Enabled: true, AdminOnly: true, Adapter: fake, MediaRoot: root,
		Resolve: func(ctx context.Context, mediaID, userID int64) (string, float64, error) {
			if mediaID == 99 {
				return "/etc/passwd", 1, nil
			}
			return inside, 10, nil
		},
	})
	session := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	if _, err := e.Control(context.Background(), jukebox.Command{
		UserID: 1, IsAdmin: true, SessionID: session, Revision: 1,
		Action: "set_queue", MediaIDs: []int64{1, 2, 3},
	}); err != nil {
		t.Fatalf("set_queue: %v", err)
	}
	if _, err := e.Control(context.Background(), jukebox.Command{
		UserID: 1, IsAdmin: true, SessionID: session, Revision: 1,
		Action: "append", MediaIDs: []int64{4},
	}); err != nil {
		t.Fatalf("append: %v", err)
	}
	st, err := e.Snapshot(context.Background(), true)
	if err != nil || len(st.Queue) != 4 {
		t.Fatalf("queue: %+v %v", st, err)
	}
	if _, err := e.Control(context.Background(), jukebox.Command{
		UserID: 1, IsAdmin: true, SessionID: session, Revision: 2,
		Action: "load", MediaID: 99,
	}); err != jukebox.ErrBadPath {
		t.Fatalf("confine: got %v", err)
	}
	if len(fake.Loads) != 0 {
		t.Fatalf("escaped load: %v", fake.Loads)
	}
	// The rejected load must not leave the bad id in the queue (8w4).
	st, err = e.Snapshot(context.Background(), true)
	if err != nil || !slices.Equal(st.Queue, []int64{1, 2, 3, 4}) || st.Index != 0 {
		t.Fatalf("queue after rejected load: queue=%v index=%d err=%v", st.Queue, st.Index, err)
	}
}

// failingLoadAdapter is a FakeAdapter whose Load always fails, standing in
// for mpv refusing a file.
type failingLoadAdapter struct{ *jukebox.FakeAdapter }

var errLoadFailed = errors.New("mpv refused the file")

func (failingLoadAdapter) Load(context.Context, string, float64) error { return errLoadFailed }

// TestEngine_FailedLoadKeepsQueue checks every branch of a load: when the
// track is rejected (bad path, resolve error, adapter Load error) the queue
// and index stay as they were before the command.
func TestEngine_FailedLoadKeepsQueue(t *testing.T) {
	root := t.TempDir()
	resolve := func(_ context.Context, mediaID, _ int64) (string, float64, error) {
		switch mediaID {
		case 99:
			return "/etc/passwd", 1, nil
		case 98:
			return "", 0, errResolve
		}
		return filepath.Join(root, "ok.flac"), 10, nil
	}
	cases := []struct {
		name    string
		adapter jukebox.Adapter
		cmd     jukebox.Command
		want    error
	}{
		{"single id bad path", nil, jukebox.Command{MediaID: 99}, jukebox.ErrBadPath},
		{"single id resolve error", nil, jukebox.Command{MediaID: 98}, errResolve},
		{"id outside list", nil, jukebox.Command{MediaID: 99, MediaIDs: []int64{5, 6}}, jukebox.ErrBadPath},
		{"id inside list", nil, jukebox.Command{MediaID: 99, MediaIDs: []int64{5, 99}}, jukebox.ErrBadPath},
		{"list with index", nil, jukebox.Command{MediaIDs: []int64{5, 99}, Index: 1}, jukebox.ErrBadPath},
		{"index into queue", nil, jukebox.Command{Index: 2}, jukebox.ErrBadPath},
		{"index out of range", nil, jukebox.Command{Index: 7}, jukebox.ErrBadIndex},
		{"adapter load fails", failingLoadAdapter{jukebox.NewFake()}, jukebox.Command{MediaID: 5}, errLoadFailed},
		{"adapter load fails on list", failingLoadAdapter{jukebox.NewFake()}, jukebox.Command{MediaIDs: []int64{5, 6}}, errLoadFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			adapter := tc.adapter
			if adapter == nil {
				adapter = jukebox.NewFake()
			}
			e := jukebox.New(jukebox.Options{
				Enabled: true, AdminOnly: true, Adapter: adapter, MediaRoot: root, Resolve: resolve,
			})
			base := jukebox.Command{UserID: 1, IsAdmin: true, SessionID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Revision: 1}
			setup := base
			setup.Action, setup.MediaIDs = "set_queue", []int64{1, 2, 99}
			if _, err := e.Control(context.Background(), setup); err != nil {
				t.Fatalf("set_queue: %v", err)
			}
			load := tc.cmd
			load.UserID, load.IsAdmin, load.SessionID, load.Revision, load.Action = base.UserID, true, base.SessionID, 2, "load"
			if _, err := e.Control(context.Background(), load); !errors.Is(err, tc.want) {
				t.Fatalf("load: got %v, want %v", err, tc.want)
			}
			st, err := e.Snapshot(context.Background(), true)
			if err != nil || !slices.Equal(st.Queue, []int64{1, 2, 99}) || st.Index != 0 || st.State == "PLAYING" {
				t.Fatalf("state after failed load: queue=%v index=%d state=%s err=%v", st.Queue, st.Index, st.State, err)
			}
		})
	}
}

var errResolve = errors.New("media not found")

// TestEngine_LoadCommitsQueue is the positive counterpart: a load that
// succeeds replaces the queue and index as requested.
func TestEngine_LoadCommitsQueue(t *testing.T) {
	root := t.TempDir()
	e := jukebox.New(jukebox.Options{
		Enabled: true, AdminOnly: true, Adapter: jukebox.NewFake(), MediaRoot: root,
		Resolve: func(context.Context, int64, int64) (string, float64, error) {
			return filepath.Join(root, "ok.flac"), 10, nil
		},
	})
	cmd := jukebox.Command{UserID: 1, IsAdmin: true, SessionID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Revision: 1, Action: "load"}
	steps := []struct {
		mediaID   int64
		mediaIDs  []int64
		index     int
		wantQueue []int64
		wantIndex int
	}{
		{7, nil, 0, []int64{7}, 0},
		{0, []int64{1, 2, 3}, 2, []int64{1, 2, 3}, 2},
		{0, nil, 1, []int64{1, 2, 3}, 1},
		{0, nil, -1, []int64{1, 2, 3}, 1},
		{3, []int64{1, 2, 3}, 0, []int64{1, 2, 3}, 2},
		{9, []int64{1, 2}, 0, []int64{9, 1, 2}, 0},
	}
	for i, s := range steps {
		cmd.MediaID, cmd.MediaIDs, cmd.Index = s.mediaID, s.mediaIDs, s.index
		st, err := e.Control(context.Background(), cmd)
		if err != nil || !slices.Equal(st.Queue, s.wantQueue) || st.Index != s.wantIndex || st.State != "PLAYING" {
			t.Fatalf("step %d: queue=%v index=%d state=%s err=%v", i, st.Queue, st.Index, st.State, err)
		}
	}
}

// flakyAdapter is a FakeAdapter whose next status or device poll fails
// with an I/O error, like a timed-out mpv read.
type flakyAdapter struct {
	*jukebox.FakeAdapter
	failStatus  bool
	failDevices bool
	statusCalls int
}

func (f *flakyAdapter) Status(ctx context.Context) (jukebox.State, error) {
	f.statusCalls++
	if f.failStatus {
		f.failStatus = false
		return jukebox.State{}, errors.New("read unix: i/o timeout")
	}
	return f.FakeAdapter.Status(ctx)
}

func (f *flakyAdapter) Devices(ctx context.Context) ([]jukebox.Device, error) {
	if f.failDevices {
		f.failDevices = false
		return nil, errors.New("read unix: i/o timeout")
	}
	return f.FakeAdapter.Devices(ctx)
}

// 9w4: a failed status poll keeps the last-known position and transport
// state and marks the snapshot stale instead of reporting an idle player.
func TestEngine_FailedPollKeepsLastKnownState(t *testing.T) {
	root := t.TempDir()
	fake := &flakyAdapter{FakeAdapter: jukebox.NewFake()}
	e := jukebox.New(jukebox.Options{
		Enabled: true, Adapter: fake, MediaRoot: root,
		Resolve: func(context.Context, int64, int64) (string, float64, error) {
			return filepath.Join(root, "a.mp3"), 30, nil
		},
	})
	ctx := context.Background()
	if _, err := e.Control(ctx, jukebox.Command{
		UserID: 1, IsAdmin: true, SessionID: "0123456789abcdef0123456789abcdef",
		Revision: 1, Action: "load", MediaID: 7, Position: 12,
	}); err != nil {
		t.Fatalf("load: %v", err)
	}
	for _, fail := range []string{"status", "devices"} {
		fake.failStatus = fail == "status"
		fake.failDevices = fail == "devices"
		before := fake.statusCalls
		st, err := e.Snapshot(ctx, true)
		if err != nil {
			t.Fatalf("%s failure: snapshot error %v", fail, err)
		}
		if !st.Stale || st.State != "PLAYING" || st.Position != 12 {
			t.Fatalf("%s failure: snapshot %+v, want stale PLAYING at 12", fail, st)
		}
		if fail == "devices" && fake.statusCalls != before {
			t.Fatal("status polled after the device poll already failed")
		}
		st, err = e.Snapshot(ctx, true)
		if err != nil || st.Stale || st.State != "PLAYING" || st.Position != 12 {
			t.Fatalf("after %s failure: snapshot %+v %v", fail, st, err)
		}
	}
}

// ow4: a failed poll keeps the last device list a successful poll returned
// instead of answering "devices": null, so the output picker stays usable.
func TestEngine_FailedPollKeepsLastKnownDevices(t *testing.T) {
	fake := &flakyAdapter{FakeAdapter: jukebox.NewFake()}
	e := jukebox.New(jukebox.Options{Enabled: true, Adapter: fake})
	ctx := context.Background()
	fake.failDevices = true
	st, err := e.Snapshot(ctx, true)
	if err != nil || !st.Stale || st.Devices == nil || len(st.Devices) != 0 {
		t.Fatalf("failure before any device poll: devices %#v stale=%v err=%v, want empty list", st.Devices, st.Stale, err)
	}
	if st, err = e.Snapshot(ctx, true); err != nil || len(st.Devices) != 2 {
		t.Fatalf("healthy poll: %+v %v", st, err)
	}
	for _, fail := range []string{"status", "devices"} {
		fake.failStatus = fail == "status"
		fake.failDevices = fail == "devices"
		st, err := e.Snapshot(ctx, true)
		if err != nil || !st.Stale {
			t.Fatalf("%s failure: %+v %v", fail, st, err)
		}
		if len(st.Devices) != 2 || st.Devices[1].ID != "hdmi" {
			t.Fatalf("%s failure: devices %#v, want the last known list", fail, st.Devices)
		}
	}
}

func TestEngine_NilEngine(t *testing.T) {
	var e *jukebox.Engine
	if e.Enabled() {
		t.Fatal("nil enabled")
	}
	if err := e.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}
