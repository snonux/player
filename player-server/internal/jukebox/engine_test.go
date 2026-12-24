package jukebox_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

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

// refusingAdapter is a FakeAdapter that answers volume and device changes
// with err while it is set, standing in for mpv refusing the property.
type refusingAdapter struct {
	*jukebox.FakeAdapter
	err error
}

func (a *refusingAdapter) SetVolume(ctx context.Context, volume int) error {
	if a.err != nil {
		return a.err
	}
	return a.FakeAdapter.SetVolume(ctx, volume)
}

func (a *refusingAdapter) SetDevice(ctx context.Context, deviceID string) error {
	if a.err != nil {
		return a.err
	}
	return a.FakeAdapter.SetDevice(ctx, deviceID)
}

// wj5: the status reports the volume and output the adapter last accepted. A
// refused change fails the command and leaves both as they were, because no
// poll reads them back from the output to correct a wrong value.
func TestEngine_RefusedVolumeAndDeviceKeepStatus(t *testing.T) {
	fake := &refusingAdapter{FakeAdapter: jukebox.NewFake()}
	e := jukebox.New(jukebox.Options{Enabled: true, Adapter: fake})
	ctx := context.Background()
	refused := errors.New("mpv: error running command")
	steps := []struct {
		name       string
		err        error
		volume     int
		output     string
		wantVolume int
		wantOutput string
	}{
		{"refused on a new engine", refused, 33, "rejected", 80, ""},
		{"accepted", nil, 40, "hdmi", 40, "hdmi"},
		{"refused after an accepted change", refused, 33, "rejected", 40, "hdmi"},
	}
	for _, s := range steps {
		fake.err = s.err
		for _, cmd := range []jukebox.Command{
			{Action: "volume", Volume: s.volume},
			{Action: "set_device", OutputID: s.output},
		} {
			cmd.UserID, cmd.IsAdmin, cmd.SessionID, cmd.Revision = 1, true, "0123456789abcdef0123456789abcdef", 1
			if _, err := e.Control(ctx, cmd); !errors.Is(err, s.err) {
				t.Fatalf("%s: %s: got %v, want %v", s.name, cmd.Action, err, s.err)
			}
		}
		st, err := e.Snapshot(ctx, true)
		if err != nil || st.Stale || st.Volume != s.wantVolume || st.OutputID != s.wantOutput {
			t.Fatalf("%s: volume=%d output=%q stale=%v err=%v, want volume=%d output=%q",
				s.name, st.Volume, st.OutputID, st.Stale, err, s.wantVolume, s.wantOutput)
		}
	}
}

// idleRig is an engine whose fake adapter plays track 2 (index 1) of the
// queue [1 2 3], 180 s long, with a clock the test steps by hand.
type idleRig struct {
	e    *jukebox.Engine
	fake *jukebox.FakeAdapter
	base jukebox.Command
	now  time.Time
}

// newIdleRig loads the queue track at position and returns the rig.
func newIdleRig(t *testing.T, position float64) *idleRig {
	t.Helper()
	root := t.TempDir()
	r := &idleRig{fake: jukebox.NewFake(), now: time.Unix(1_000_000, 0)}
	r.e = jukebox.New(jukebox.Options{
		Enabled: true, Adapter: r.fake, MediaRoot: root,
		Resolve: func(_ context.Context, mediaID, _ int64) (string, float64, error) {
			return filepath.Join(root, fmt.Sprintf("%d.mp3", mediaID)), 180, nil
		},
	})
	r.e.SetClock(func() time.Time { return r.now })
	r.base = jukebox.Command{UserID: 1, IsAdmin: true, SessionID: "0123456789abcdef0123456789abcdef", Revision: 1}
	load := r.base
	load.Action, load.MediaIDs, load.Index, load.Position = "load", []int64{1, 2, 3}, 1, position
	if _, err := r.e.Control(context.Background(), load); err != nil {
		t.Fatalf("load: %v", err)
	}
	return r
}

// control runs one action through Control, as clients do (they poll with
// action "status"), and fails the test on an error.
func (r *idleRig) control(t *testing.T, action string, revision int64) jukebox.Status {
	t.Helper()
	cmd := r.base
	cmd.Action, cmd.Revision = action, revision
	st, err := r.e.Control(context.Background(), cmd)
	if err != nil {
		t.Fatalf("%s: %v", action, err)
	}
	return st
}

// vw4: right after a load mpv may still answer idle; within loadGrace the
// status stays PLAYING. Past it, an idle mpv whose last position was
// mid-track (a restart) reads PAUSED at that position, on every poll, and
// Play reloads the track there instead of unpausing an empty mpv.
func TestEngine_IdleRestartMidTrack(t *testing.T) {
	r := newIdleRig(t, 40)
	r.fake.Unload()
	if st := r.control(t, "status", 1); st.State != "PLAYING" {
		t.Fatalf("idle within the load grace: %+v, want PLAYING", st)
	}
	r.now = r.now.Add(3 * time.Second)
	for i := range 2 {
		st := r.control(t, "status", 1)
		if st.State != "PAUSED" || st.Position != 40 || st.Duration != 180 || st.Index != 1 {
			t.Fatalf("poll %d after a mid-track restart: %+v, want PAUSED at 40", i, st)
		}
	}
	st := r.control(t, "play", 1)
	if len(r.fake.Loads) != 2 || !strings.HasSuffix(r.fake.Loads[1], "2.mp3") {
		t.Fatalf("play after a restart: loads %v, want track 2 reloaded", r.fake.Loads)
	}
	if st.State != "PLAYING" || st.Position != 40 || !slices.Equal(st.Queue, []int64{1, 2, 3}) {
		t.Fatalf("status after the reload: %+v, want PLAYING at 40", st)
	}
}

// vw4: a track that plays to its end leaves mpv idle. With the last known
// position within 3 s of the end the status is STOPPED (clients advance the
// queue then), stays so on every poll, and Play starts the track over.
func TestEngine_IdleNaturalEnd(t *testing.T) {
	r := newIdleRig(t, 178)
	r.now = r.now.Add(3 * time.Second)
	if st := r.control(t, "status", 1); st.State != "PLAYING" || st.Position != 178 {
		t.Fatalf("near the end: %+v, want PLAYING at 178", st)
	}
	r.fake.Unload()
	for i := range 2 {
		st := r.control(t, "status", 1)
		if st.State != "STOPPED" || st.Position != 178 || st.Duration != 180 {
			t.Fatalf("poll %d after the end: %+v, want STOPPED at 178 of 180", i, st)
		}
	}
	st := r.control(t, "play", 1)
	if st.State != "PLAYING" || st.Position != 0 || len(r.fake.Loads) != 2 {
		t.Fatalf("play after the end: %+v loads=%v, want the track reloaded at 0", st, r.fake.Loads)
	}
}

// vw4: mpv can restart idle between polls (after a failed command); Play
// asks the output and reloads even when no poll has seen it idle yet.
func TestEngine_PlayReloadsIdleOutputWithoutPoll(t *testing.T) {
	r := newIdleRig(t, 40)
	r.now = r.now.Add(3 * time.Second)
	r.fake.Unload()
	st := r.control(t, "play", 1)
	if st.State != "PLAYING" || st.Position != 40 || len(r.fake.Loads) != 2 {
		t.Fatalf("play on an unpolled idle output: %+v loads=%v, want a reload at 40", st, r.fake.Loads)
	}
}

// vw4: the "stop" action leaves the queue but unloads mpv: STOPPED, and
// Play afterwards starts the current track again from the beginning.
func TestEngine_PlayAfterStopReloads(t *testing.T) {
	r := newIdleRig(t, 40)
	if st := r.control(t, "stop", 2); st.State != "STOPPED" {
		t.Fatalf("after stop: %+v, want STOPPED", st)
	}
	if st, err := r.e.Snapshot(context.Background(), true); err != nil || st.State != "STOPPED" {
		t.Fatalf("snapshot after stop: %+v %v, want STOPPED", st, err)
	}
	st := r.control(t, "play", 3)
	if st.State != "PLAYING" || st.Position != 0 || len(r.fake.Loads) != 2 {
		t.Fatalf("play after stop: %+v loads=%v, want track reloaded at 0", st, r.fake.Loads)
	}
}

// vw4 negative: pause and play of a loaded file only pause and unpause it;
// nothing is loaded again and the paused state still reads PAUSED.
func TestEngine_PauseResumeLoadedFile(t *testing.T) {
	r := newIdleRig(t, 40)
	r.now = r.now.Add(3 * time.Second)
	r.control(t, "pause", 1)
	if st := r.control(t, "status", 1); st.State != "PAUSED" || st.Position != 40 {
		t.Fatalf("status while paused: %+v, want PAUSED at 40", st)
	}
	st := r.control(t, "play", 1)
	if st.State != "PLAYING" || st.Position != 40 {
		t.Fatalf("resume: %+v, want PLAYING at 40", st)
	}
	if len(r.fake.Loads) != 1 || r.fake.Commands[len(r.fake.Commands)-1] != "play" {
		t.Fatalf("resume of a loaded file: loads %v commands %v, want a plain play", r.fake.Loads, r.fake.Commands)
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
