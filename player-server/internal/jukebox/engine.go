package jukebox

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Sentinel errors for HTTP mapping.
var (
	ErrDisabled    = errors.New("server audio is not enabled")
	ErrForbidden   = errors.New("you do not have permission to control server audio")
	ErrConflict    = errors.New("server audio is controlled by another session")
	ErrBadSession  = errors.New("invalid server audio session")
	ErrBadPath     = errors.New("media path is outside the library")
	ErrEmptyQueue  = errors.New("server audio queue is empty")
	ErrBadIndex    = errors.New("queue index out of range")
	ErrUnavailable = errors.New("server audio output is unavailable")
)

const (
	// MaxQueue bounds remote queue mutations (DoS / IPC pressure).
	MaxQueue = 500
	// claimIdle is how long an abandoned claim can be reclaimed.
	claimIdle = 2 * time.Minute
	// DeviceID is the stable Play-on target id for this server's speakers.
	DeviceID = "server-speakers"
	// loadGrace is how long after a successful load an idle answer from the
	// output is taken for "still loading": mpv opens a file asynchronously
	// and can report idle-active for a moment after loadfile. Past it, idle
	// means the track ended or mpv restarted (vw4).
	loadGrace = 2 * time.Second
	// endSlack is how close to the end (seconds) the last known position
	// must be for an output that went idle to count as having finished the
	// track. It matches the clients (web renderer.js, Android
	// renderer_session.dart), which advance the queue on STOPPED only
	// within 3 s of the end and treat any other STOPPED as an error.
	endSlack = 3.0
)

// PathResolver maps a permitted media id to an absolute library path and
// duration. The service layer supplies permission checks before calling.
type PathResolver func(ctx context.Context, mediaID, userID int64) (path string, duration float64, err error)

// Engine owns one optional server-audio session: queue, claim, volume and
// device selection. Client streaming stays independent; this never mutates
// browser or Android local players.
type Engine struct {
	mu        sync.Mutex
	adapter   Adapter
	mediaRoot string
	resolve   PathResolver
	enabled   bool
	adminOnly bool

	queue     []int64
	index     int
	volume    int
	deviceID  string
	devices   []Device // last list a device poll returned
	playing   bool
	position  float64 // last known; kept while the output is idle
	duration  float64
	owner     int64
	session   string
	revision  int64
	lastTouch time.Time

	// idle is true when the output has nothing loaded, so Play must load
	// the queue track again (vw4). ended tells why: the track finished or
	// the engine stopped it (STOPPED, reload from 0), or else mpv restarted
	// mid-track (PAUSED at the last known position, reload resumes there).
	idle     bool
	ended    bool
	loadedAt time.Time        // last successful load, for loadGrace
	now      func() time.Time // clock; tests replace it
}

// Options configures a new Engine.
type Options struct {
	Adapter   Adapter
	MediaRoot string
	Resolve   PathResolver
	Enabled   bool
	// AdminOnly gates mutating controls; status remains readable when false
	// only for users who may control (admin) in the service layer.
	AdminOnly bool
}

// New builds an Engine. A nil adapter with Enabled still reports the feature
// but control actions fail with ErrUnavailable until an adapter is set.
func New(opts Options) *Engine {
	root := opts.MediaRoot
	if root != "" {
		if abs, err := filepath.Abs(root); err == nil {
			root = abs
		}
	}
	return &Engine{
		adapter:   opts.Adapter,
		mediaRoot: root,
		resolve:   opts.Resolve,
		enabled:   opts.Enabled,
		adminOnly: opts.AdminOnly,
		volume:    80,
		index:     -1,
		now:       time.Now,
	}
}

// Enabled reports whether the optional engine is turned on.
func (e *Engine) Enabled() bool {
	if e == nil {
		return false
	}
	return e.enabled
}

// Close releases the adapter.
func (e *Engine) Close(ctx context.Context) error {
	if e == nil || e.adapter == nil {
		return nil
	}
	return e.adapter.Close(ctx)
}

// Status is the JSON-facing snapshot.
type Status struct {
	Enabled    bool     `json:"enabled"`
	CanControl bool     `json:"can_control"`
	Name       string   `json:"name"`
	DeviceID   string   `json:"device_id"`
	State      string   `json:"state"`
	Position   float64  `json:"position"`
	Duration   float64  `json:"duration"`
	Volume     int      `json:"volume"`
	OutputID   string   `json:"output_id"`
	Queue      []int64  `json:"queue"`
	Index      int      `json:"index"`
	Devices    []Device `json:"devices"`
	Revision   int64    `json:"revision"`
	// Stale is true when the live poll of the output failed (e.g. an mpv
	// read timed out). State, position and duration are then the last known
	// values and Devices is the last list a device poll returned (empty,
	// never null, before the first one); the request itself still succeeds,
	// so a client keeps showing what it knew and polls again.
	Stale bool `json:"stale,omitempty"`
}

// Snapshot returns status for a caller. canControl is decided by the caller.
// It polls the output like every control command does (snapshotLocked).
func (e *Engine) Snapshot(ctx context.Context, canControl bool) (Status, error) {
	if e == nil || !e.enabled {
		return Status{}, ErrDisabled
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.snapshotLocked(ctx, canControl), nil
}

// snapshotLocked polls the output, stores what it answered (applyLiveLocked)
// and builds the status from the stored state. Clients poll through the
// "status" control command, so this path must store live values too, or an
// output that went idle would read PLAYING forever. A failed poll returns
// the stored state marked Stale. The caller holds e.mu.
func (e *Engine) snapshotLocked(ctx context.Context, canControl bool) Status {
	st := e.baseStatusLocked(canControl)
	live, ok := e.pollLocked(ctx, &st)
	if !ok {
		return st
	}
	e.applyLiveLocked(live)
	devices := st.Devices
	st = e.baseStatusLocked(canControl)
	st.Devices = devices
	return st
}

// applyLiveLocked stores a successful status poll. A loaded output gives
// position, duration and playing. An idle one (nothing loaded) is ignored
// within loadGrace of a load (mpv still opening the file); otherwise it
// stops playback and marks the engine idle, keeping the last known
// position: ended when that position was within endSlack of the end (a
// natural end), else not (mpv restarted mid-track). The caller holds e.mu.
func (e *Engine) applyLiveLocked(live State) {
	if !live.Idle {
		e.position = live.Position
		if live.Duration > 0 {
			e.duration = live.Duration
		}
		e.playing, e.idle, e.ended = live.Playing, false, false
		return
	}
	if e.idle || (e.playing && e.now().Sub(e.loadedAt) < loadGrace) {
		return
	}
	e.playing = false
	e.idle = true
	e.ended = e.duration > 0 && e.duration-e.position <= endSlack
}

// transportStateLocked names the stored transport state: PLAYING; STOPPED
// without a queue or when the queue track ended (or was stopped) and the
// output went idle, so clients advance; otherwise PAUSED, which includes an
// output that restarted idle mid-track: Play reloads it there (vw4).
// The caller holds e.mu.
func (e *Engine) transportStateLocked() string {
	switch {
	case e.playing:
		return "PLAYING"
	case e.index < 0 || len(e.queue) == 0, e.idle && e.ended:
		return "STOPPED"
	}
	return "PAUSED"
}

// baseStatusLocked builds a Status from the stored state alone. The caller
// holds e.mu.
func (e *Engine) baseStatusLocked(canControl bool) Status {
	return Status{
		Enabled:    true,
		CanControl: canControl,
		Name:       "This server's speakers",
		DeviceID:   DeviceID,
		State:      e.transportStateLocked(),
		Position:   e.position,
		Duration:   e.duration,
		Volume:     e.volume,
		OutputID:   e.deviceID,
		Queue:      append([]int64(nil), e.queue...),
		Index:      e.index,
		Revision:   e.revision,
	}
}

// pollLocked asks the adapter for devices and transport state, filling
// st.Devices. It reports false when there is no adapter or a poll failed;
// a failure also sets st.Stale and fills st.Devices with the last known
// list (stored on each successful device poll), so the output picker does
// not empty out over one blip. A failed device poll skips the status poll:
// the output is not answering, and a second timeout would hold e.mu twice
// as long. The caller holds e.mu.
func (e *Engine) pollLocked(ctx context.Context, st *Status) (State, bool) {
	if e.adapter == nil {
		return State{}, false
	}
	st.Devices = append([]Device{}, e.devices...)
	devices, err := e.adapter.Devices(ctx)
	if err != nil {
		st.Stale = true
		return State{}, false
	}
	e.devices = devices
	st.Devices = append([]Device(nil), devices...)
	live, err := e.adapter.Status(ctx)
	if err != nil {
		st.Stale = true
		return State{}, false
	}
	return live, true
}

// Command is one remote control request.
type Command struct {
	UserID    int64
	IsAdmin   bool
	SessionID string
	Revision  int64
	Action    string
	MediaID   int64
	MediaIDs  []int64
	Index     int
	Position  float64
	Volume    int
	OutputID  string
}

// Control applies a permissioned remote command.
func (e *Engine) Control(ctx context.Context, cmd Command) (Status, error) {
	if e == nil || !e.enabled {
		return Status{}, ErrDisabled
	}
	if e.adminOnly && !cmd.IsAdmin {
		return Status{}, ErrForbidden
	}
	if raw, err := hex.DecodeString(cmd.SessionID); err != nil || len(raw) != 16 || cmd.Revision < 1 || cmd.Revision > 9007199254740991 {
		return Status{}, ErrBadSession
	}
	if cmd.Position < 0 || cmd.Position > 7*24*3600 {
		return Status{}, fmt.Errorf("%w: position", ErrBadSession)
	}
	if cmd.Volume < 0 || cmd.Volume > 100 {
		return Status{}, fmt.Errorf("%w: volume", ErrBadSession)
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.claimLocked(cmd); err != nil {
		return Status{}, err
	}

	var err error
	switch cmd.Action {
	case "set_queue":
		err = e.setQueueLocked(cmd.MediaIDs)
	case "append":
		err = e.appendLocked(cmd.MediaIDs)
	case "clear":
		e.queue = nil
		e.index = -1
		e.markStoppedLocked()
		e.duration = 0
		if e.adapter != nil {
			err = e.adapter.Stop(ctx)
		}
	case "load":
		err = e.loadLocked(ctx, cmd)
	case "play":
		err = e.playLocked(ctx, cmd)
	case "pause":
		if e.adapter == nil {
			err = ErrUnavailable
		} else {
			err = e.adapter.Pause(ctx)
			e.playing = false
		}
	case "seek":
		if e.adapter == nil {
			err = ErrUnavailable
		} else {
			err = e.adapter.Seek(ctx, cmd.Position)
			e.position = cmd.Position
		}
	case "stop":
		// The queue stays, but the output is unloaded: STOPPED, and Play
		// loads the current track again from the start.
		e.markStoppedLocked()
		if e.adapter != nil {
			err = e.adapter.Stop(ctx)
		}
		e.releaseLocked()
	case "volume":
		err = e.setVolumeLocked(ctx, cmd.Volume)
	case "set_device":
		err = e.setDeviceLocked(ctx, cmd.OutputID)
	case "status":
		// refresh via Snapshot path below
	default:
		return Status{}, fmt.Errorf("%w: unknown action", ErrBadSession)
	}
	if err != nil {
		return Status{}, err
	}
	e.lastTouch = time.Now()
	return e.snapshotLocked(ctx, true), nil
}

// markStoppedLocked records that the engine unloaded the output (stop,
// clear): nothing playing, idle and ended, so the state reads STOPPED and
// Play reloads from the start. The caller holds e.mu.
func (e *Engine) markStoppedLocked() {
	e.playing = false
	e.idle, e.ended = true, true
	e.position = 0
}

// setVolumeLocked changes the output volume and stores it only once the
// adapter accepted it. The stored value is what the status reports and what
// every load applies again, and no poll reads it back from the output, so a
// refused value stored here would never be corrected (wj5). The caller holds
// e.mu.
func (e *Engine) setVolumeLocked(ctx context.Context, volume int) error {
	if e.adapter == nil {
		return ErrUnavailable
	}
	if err := e.adapter.SetVolume(ctx, volume); err != nil {
		return err
	}
	e.volume = volume
	return nil
}

// setDeviceLocked selects the output device. Like the volume, the choice is
// stored only once the adapter accepted it (see setVolumeLocked). The caller
// holds e.mu.
func (e *Engine) setDeviceLocked(ctx context.Context, deviceID string) error {
	if e.adapter == nil {
		return ErrUnavailable
	}
	if err := e.adapter.SetDevice(ctx, deviceID); err != nil {
		return err
	}
	e.deviceID = deviceID
	return nil
}

func (e *Engine) claimLocked(cmd Command) error {
	now := time.Now()
	if e.owner == 0 || e.session == "" {
		e.owner = cmd.UserID
		e.session = cmd.SessionID
		e.revision = cmd.Revision
		e.lastTouch = now
		return nil
	}
	if e.session == cmd.SessionID && e.owner == cmd.UserID {
		if cmd.Action == "load" || cmd.Action == "stop" || cmd.Action == "set_queue" || cmd.Action == "clear" {
			if cmd.Revision < e.revision {
				return ErrConflict
			}
			e.revision = cmd.Revision
		} else if cmd.Revision != e.revision {
			return ErrConflict
		}
		e.lastTouch = now
		return nil
	}
	if now.Sub(e.lastTouch) > claimIdle {
		e.owner = cmd.UserID
		e.session = cmd.SessionID
		e.revision = cmd.Revision
		e.lastTouch = now
		return nil
	}
	return ErrConflict
}

func (e *Engine) releaseLocked() {
	e.owner = 0
	e.session = ""
	e.revision = 0
}

func (e *Engine) setQueueLocked(ids []int64) error {
	if len(ids) > MaxQueue {
		return fmt.Errorf("%w: queue too long", ErrBadSession)
	}
	e.queue = append([]int64(nil), ids...)
	if len(e.queue) == 0 {
		e.index = -1
	} else if e.index < 0 || e.index >= len(e.queue) {
		e.index = 0
	}
	return nil
}

func (e *Engine) appendLocked(ids []int64) error {
	if len(e.queue)+len(ids) > MaxQueue {
		return fmt.Errorf("%w: queue too long", ErrBadSession)
	}
	e.queue = append(e.queue, ids...)
	if e.index < 0 && len(e.queue) > 0 {
		e.index = 0
	}
	return nil
}

// loadTargetLocked works out which queue and index a load command asks for,
// without changing the engine: loadLocked commits the result only after the
// track has been resolved, confined and accepted by the adapter, so a
// rejected load leaves the previous queue (and what Play resumes) intact.
//
//   - media_ids without media_id: that list becomes the queue, starting at
//     index (0 when out of range).
//   - media_id alone: a one-track queue.
//   - media_id with media_ids: that list, positioned on media_id, which is
//     put in front when the list does not hold it.
//   - neither: the current queue, at index when given (out of range is
//     ErrBadIndex), else at the current position.
func (e *Engine) loadTargetLocked(cmd Command) (queue []int64, index int, err error) {
	if cmd.MediaID == 0 && len(cmd.MediaIDs) > 0 {
		if len(cmd.MediaIDs) > MaxQueue {
			return nil, 0, fmt.Errorf("%w: queue too long", ErrBadSession)
		}
		queue = append([]int64(nil), cmd.MediaIDs...)
		if cmd.Index >= 0 && cmd.Index < len(queue) {
			return queue, cmd.Index, nil
		}
		return queue, 0, nil
	}
	if cmd.MediaID != 0 {
		return loadTargetForID(cmd.MediaID, cmd.MediaIDs)
	}
	switch {
	case len(e.queue) == 0:
		return nil, 0, ErrEmptyQueue
	case cmd.Index >= len(e.queue):
		return nil, 0, ErrBadIndex
	case cmd.Index >= 0:
		return e.queue, cmd.Index, nil
	case e.index >= 0 && e.index < len(e.queue):
		return e.queue, e.index, nil
	}
	return nil, 0, ErrEmptyQueue
}

// loadTargetForID builds the queue for a load naming one media id, optionally
// together with the list it belongs to (see loadTargetLocked).
func loadTargetForID(mediaID int64, ids []int64) ([]int64, int, error) {
	if len(ids) == 0 {
		return []int64{mediaID}, 0, nil
	}
	if len(ids) > MaxQueue {
		return nil, 0, fmt.Errorf("%w: queue too long", ErrBadSession)
	}
	if i := indexOf(ids, mediaID); i >= 0 {
		return append([]int64(nil), ids...), i, nil
	}
	return append([]int64{mediaID}, ids...), 0, nil
}

// loadLocked loads the track a load command names into the adapter and only
// then makes its queue and index current. Any failure before that (unknown
// media, a path outside the media root, the adapter refusing the file)
// returns the error and keeps the previous queue, index and playing state.
func (e *Engine) loadLocked(ctx context.Context, cmd Command) error {
	if e.adapter == nil || e.resolve == nil {
		return ErrUnavailable
	}
	queue, index, err := e.loadTargetLocked(cmd)
	if err != nil {
		return err
	}
	path, duration, err := e.resolve(ctx, queue[index], cmd.UserID)
	if err != nil {
		return err
	}
	path, err = confinePath(e.mediaRoot, path)
	if err != nil {
		return err
	}
	if err := e.adapter.Load(ctx, path, cmd.Position); err != nil {
		return err
	}
	// The adapter now plays the new track, so the queue must describe it
	// even if restoring volume or device below fails.
	e.queue, e.index = queue, index
	e.idle, e.ended = false, false
	e.loadedAt = e.now()
	if err := e.adapter.SetVolume(ctx, e.volume); err != nil {
		return err
	}
	if e.deviceID != "" {
		_ = e.adapter.SetDevice(ctx, e.deviceID)
	}
	e.playing = true
	e.position = cmd.Position
	e.duration = duration
	return nil
}

// playLocked resumes the current queue track. When the output has nothing
// loaded (the engine stopped it, the track ended, or mpv restarted and came
// back idle), unpausing would play nothing, so the track is loaded again
// through loadLocked, which changes the engine only once the adapter
// accepted it (8w4). After a mid-track restart the reload resumes at the
// last known position; after an end or stop it starts at 0 (vw4).
func (e *Engine) playLocked(ctx context.Context, cmd Command) error {
	if e.adapter == nil {
		return ErrUnavailable
	}
	if e.index < 0 || len(e.queue) == 0 {
		return ErrEmptyQueue
	}
	if e.outputIdleLocked(ctx) {
		resume := e.position
		if e.ended {
			resume = 0
		}
		return e.loadLocked(ctx, Command{UserID: cmd.UserID, Index: e.index, Position: resume})
	}
	if err := e.adapter.Play(ctx); err != nil {
		return err
	}
	e.playing = true
	return nil
}

// outputIdleLocked reports whether the output has nothing loaded: known
// from the engine's own stop or the last poll, else asked live (and stored
// through applyLiveLocked), because mpv can restart idle between polls
// (after failed polls or a failed command). A failed read counts as not
// idle, which keeps the plain unpause of before. The caller holds e.mu.
func (e *Engine) outputIdleLocked(ctx context.Context) bool {
	if e.idle {
		return true
	}
	if live, err := e.adapter.Status(ctx); err == nil {
		e.applyLiveLocked(live)
	}
	return e.idle
}

func confinePath(root, path string) (string, error) {
	if root == "" {
		return "", ErrBadPath
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", ErrBadPath
	}
	abs = filepath.Clean(abs)
	root = filepath.Clean(root)
	sep := string(filepath.Separator)
	if abs != root && !strings.HasPrefix(abs, root+sep) {
		return "", ErrBadPath
	}
	return abs, nil
}

func indexOf(ids []int64, id int64) int {
	for i, v := range ids {
		if v == id {
			return i
		}
	}
	return -1
}
