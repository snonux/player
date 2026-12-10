package jukebox

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

const (
	mpvIPCTimeout = 3 * time.Second
	mpvStartWait  = 5 * time.Second
	// mpvMaxPollFailures is how many status/device polls in a row may fail
	// with an I/O error before mpv is taken for dead and dropped, so the
	// next poll starts a fresh one. One failure is a blip (a busy mpv) and
	// must not stop playback (9w4); three in a row, with clients polling
	// every 1.5-2 s and each read bounded by mpvIPCTimeout, means mpv has
	// not answered for several seconds. Without this an idle jukebox whose
	// mpv died would stay stale until someone sent a control command.
	mpvMaxPollFailures = 3
)

// MPV is a bounded Adapter that talks to one idle mpv process over a UNIX
// IPC socket. Media paths must already be confined by Engine.
type MPV struct {
	mu     sync.Mutex
	bin    string
	sock   string
	cmd    *exec.Cmd
	conn   net.Conn
	reader *bufio.Reader // the one reader of conn
	reqID  int
	closed bool
	// pollFailures counts poll requests in a row that failed with an I/O
	// error; any answered request clears it (see notePollLocked).
	pollFailures int
	// launch replaces startProcess in tests (a fake mpv).
	launch func(socket string) (*exec.Cmd, error)
	// ipcTimeout bounds one request; zero means mpvIPCTimeout. Tests
	// shorten it to provoke a timed-out read quickly.
	ipcTimeout time.Duration
}

// NewMPV prepares an MPV adapter. The process starts lazily on first use.
// bin defaults to "mpv" when empty.
func NewMPV(bin string) (*MPV, error) {
	if bin == "" {
		bin = "mpv"
	}
	path, err := exec.LookPath(bin)
	if err != nil {
		return nil, fmt.Errorf("jukebox: mpv not found: %w", err)
	}
	dir, err := os.MkdirTemp("", "player-jukebox-*")
	if err != nil {
		return nil, err
	}
	return &MPV{bin: path, sock: filepath.Join(dir, "mpv.sock")}, nil
}

// Devices implements Adapter via audio-device-list. An I/O error (timeout,
// broken socket) is returned as is: the caller keeps what it knew instead
// of showing a made-up default list. mpv refusing the property still falls
// back to the default device.
func (m *MPV) Devices(ctx context.Context) ([]Device, error) {
	raw, err := m.getProperty(ctx, "audio-device-list")
	if err != nil && !isReplyError(err) {
		return nil, err
	}
	return parseDevices(raw), nil
}

// parseDevices turns mpv's audio-device-list value into Devices, skipping
// malformed rows. Anything unusable yields the single default device.
func parseDevices(raw any) []Device {
	list, ok := raw.([]any)
	if !ok {
		return []Device{{ID: "auto", Name: "Default"}}
	}
	out := make([]Device, 0, len(list))
	for _, item := range list {
		row, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name, _ := row["name"].(string)
		desc, _ := row["description"].(string)
		if name == "" {
			continue
		}
		if desc == "" {
			desc = name
		}
		out = append(out, Device{ID: name, Name: desc})
	}
	if len(out) == 0 {
		out = []Device{{ID: "auto", Name: "Default"}}
	}
	return out
}

// Load implements Adapter.
func (m *MPV) Load(ctx context.Context, path string, positionSec float64) error {
	if err := m.command(ctx, "loadfile", path, "replace"); err != nil {
		return err
	}
	if positionSec > 0 {
		if err := m.command(ctx, "seek", positionSec, "absolute"); err != nil {
			return err
		}
	}
	return m.command(ctx, "set_property", "pause", false)
}

// Play implements Adapter.
func (m *MPV) Play(ctx context.Context) error {
	return m.command(ctx, "set_property", "pause", false)
}

// Pause implements Adapter.
func (m *MPV) Pause(ctx context.Context) error {
	return m.command(ctx, "set_property", "pause", true)
}

// Seek implements Adapter.
func (m *MPV) Seek(ctx context.Context, positionSec float64) error {
	return m.command(ctx, "seek", positionSec, "absolute")
}

// SetVolume implements Adapter.
func (m *MPV) SetVolume(ctx context.Context, volume int) error {
	return m.command(ctx, "set_property", "volume", volume)
}

// SetDevice implements Adapter.
func (m *MPV) SetDevice(ctx context.Context, deviceID string) error {
	if deviceID == "" {
		deviceID = "auto"
	}
	return m.command(ctx, "set_property", "audio-device", deviceID)
}

// Status implements Adapter. An idle mpv (no file loaded, idle-active true)
// is stopped and reported as State{Idle: true}: it still answers
// pause=false, so without this check a freshly (re)started mpv read as
// playing (rw4); the Engine uses Idle to reload the queue track on Play
// (vw4). idle-active is read first because
// it is the one property that means "nothing loaded"; core-idle is also
// true while paused, and path being unavailable needs a refusal to be told
// apart from a property mpv does not know. An mpv too old to know
// idle-active refuses it, which reads as not idle (the previous behaviour).
// Other refusals ("property unavailable" for time-pos/duration) read as
// zero. An I/O error ends the poll at once and is returned, without issuing
// the remaining reads: a zeroed State would be taken for an idle player,
// and each further read could wait out another mpvIPCTimeout while Engine
// holds its lock.
func (m *MPV) Status(ctx context.Context) (State, error) {
	idle, err := m.getProperty(ctx, "idle-active")
	if err != nil && !isReplyError(err) {
		return State{}, err
	}
	if b, ok := idle.(bool); ok && b {
		return State{Idle: true}, nil
	}
	var vals [3]any
	for i, name := range []string{"pause", "time-pos", "duration"} {
		v, err := m.getProperty(ctx, name)
		if err != nil && !isReplyError(err) {
			return State{}, err
		}
		vals[i] = v
	}
	st := State{}
	if b, ok := vals[0].(bool); ok {
		st.Playing = !b
	}
	st.Position = asFloat(vals[1])
	st.Duration = asFloat(vals[2])
	return st, nil
}

// Stop implements Adapter.
func (m *MPV) Stop(ctx context.Context) error {
	return m.command(ctx, "stop")
}

// Close implements Adapter.
func (m *MPV) Close(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	m.resetLocked()
	if m.sock != "" {
		dir := filepath.Dir(m.sock)
		_ = os.Remove(m.sock)
		_ = os.Remove(dir)
	}
	return nil
}

// replyError is an error mpv itself answered (e.g. "property unavailable"),
// as opposed to an I/O failure talking to it.
type replyError struct{ msg string }

func (e *replyError) Error() string { return "mpv: " + e.msg }

func isReplyError(err error) bool {
	var re *replyError
	return errors.As(err, &re)
}

// command issues a control command. Its I/O errors reset mpv (see request).
func (m *MPV) command(ctx context.Context, name string, args ...any) error {
	_, err := m.request(ctx, append([]any{name}, args...), true)
	return err
}

// getProperty is the poll path (Status, Devices). A single I/O error never
// resets mpv: a status poll must not kill a live process over one blip.
// Only mpvMaxPollFailures failures in a row do (see notePollLocked).
func (m *MPV) getProperty(ctx context.Context, name string) (any, error) {
	return m.request(ctx, []any{"get_property", name}, false)
}

// request sends one IPC command and waits for its reply.
//
// With resetOnIOError (control commands), a failed write or read is taken
// to mean mpv died or the socket broke: the connection and process are
// dropped (and the process reaped) so the next call starts a fresh mpv
// instead of failing forever (v44). Without it (polls), the error is only
// returned: a timed-out read is more likely a busy mpv than a dead one, and
// restarting would stop playback and lose the position. The connection
// stays usable because replies are matched by request_id, so a late reply
// is skipped by the next request. A really dead mpv is restarted by the
// next control command, or once mpvMaxPollFailures polls in a row have
// failed (see notePollLocked), so an idle jukebox recovers on its own.
func (m *MPV) request(ctx context.Context, command []any, resetOnIOError bool) (any, error) {
	if err := m.ensure(ctx); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || m.conn == nil {
		return nil, ErrUnavailable
	}
	m.reqID++
	id := m.reqID
	body, err := json.Marshal(map[string]any{"command": command, "request_id": id})
	if err != nil {
		return nil, err
	}
	body = append(body, '\n')
	timeout := m.ipcTimeout
	if timeout <= 0 {
		timeout = mpvIPCTimeout
	}
	_ = m.conn.SetDeadline(time.Now().Add(timeout))
	if _, err := m.conn.Write(body); err != nil {
		if resetOnIOError {
			m.resetLocked()
		} else {
			m.notePollLocked(err)
		}
		return nil, err
	}
	data, err := m.readReplyLocked(id, resetOnIOError)
	if !resetOnIOError || isAnswer(err) {
		// A poll is tallied; an answered control command also proves mpv
		// alive and clears the tally (rw4), so poll-fail, poll-fail, a good
		// Play, then one more blip does not restart mpv. A control command's
		// I/O error has already reset mpv, which clears the tally itself.
		m.notePollLocked(err)
	}
	return data, err
}

// isAnswer reports whether err (nil or a replyError) means mpv replied.
func isAnswer(err error) bool {
	return err == nil || isReplyError(err)
}

// notePollLocked tracks consecutive poll I/O failures. An answer from mpv,
// even a refusal (replyError), clears the tally. The mpvMaxPollFailures-th
// I/O failure in a row drops connection and process like a failed control
// command does, so the next request starts a fresh mpv. The caller holds
// m.mu.
func (m *MPV) notePollLocked(err error) {
	if isAnswer(err) {
		m.pollFailures = 0
		return
	}
	m.pollFailures++
	if m.pollFailures >= mpvMaxPollFailures {
		m.resetLocked()
	}
}

// readReplyLocked reads until the reply to request id arrives, skipping
// events and replies to other (earlier, timed-out) requests. I/O errors
// follow request's resetOnIOError rule. The caller holds m.mu.
func (m *MPV) readReplyLocked(id int, resetOnIOError bool) (any, error) {
	for {
		// One reader per connection: bytes buffered past this reply (events,
		// other replies) belong to the next read, not to a discarded reader.
		// A line cut short by a timed-out read leaves its rest for the next
		// read, which then fails to parse and is skipped.
		line, err := m.reader.ReadBytes('\n')
		if err != nil {
			if resetOnIOError {
				m.resetLocked()
			}
			return nil, err
		}
		var resp struct {
			RequestID int    `json:"request_id"`
			Error     string `json:"error"`
			Data      any    `json:"data"`
		}
		if err := json.Unmarshal(line, &resp); err != nil {
			continue
		}
		if resp.RequestID != id {
			continue
		}
		if resp.Error != "" && resp.Error != "success" {
			return nil, &replyError{msg: resp.Error}
		}
		return resp.Data, nil
	}
}

// resetLocked closes the connection and kills and reaps the process, and
// clears the poll failure tally: the next mpv starts with a clean slate.
// The caller holds m.mu.
func (m *MPV) resetLocked() {
	m.pollFailures = 0
	if m.conn != nil {
		_ = m.conn.Close()
		m.conn = nil
		m.reader = nil
	}
	m.reapLocked()
}

// reapLocked kills mpv and waits for it so no zombie is left behind.
func (m *MPV) reapLocked() {
	if m.cmd != nil && m.cmd.Process != nil {
		_ = m.cmd.Process.Kill()
		_ = m.cmd.Wait()
	}
	m.cmd = nil
}

func (m *MPV) ensure(ctx context.Context) error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return ErrUnavailable
	}
	if m.conn != nil {
		m.mu.Unlock()
		return nil
	}
	m.mu.Unlock()
	return m.start(ctx)
}

// startProcess launches idle mpv. Named for the ffsafe command allowlist.
func (m *MPV) startProcess(socket string) (*exec.Cmd, error) {
	if m.launch != nil {
		return m.launch(socket)
	}
	cmd := exec.Command(m.bin,
		"--idle=yes",
		"--no-video",
		"--no-terminal",
		"--really-quiet",
		"--audio-display=no",
		"--input-ipc-server="+socket,
	)
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return cmd, nil
}

func (m *MPV) start(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return ErrUnavailable
	}
	if m.conn != nil {
		return nil
	}
	// A previous mpv may have died without removing its socket.
	m.reapLocked()
	_ = os.Remove(m.sock)
	cmd, err := m.startProcess(m.sock)
	if err != nil {
		return err
	}
	m.cmd = cmd
	deadline := time.Now().Add(mpvStartWait)
	var conn net.Conn
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			m.reapLocked()
			return ctx.Err()
		}
		conn, err = net.DialTimeout("unix", m.sock, 200*time.Millisecond)
		if err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if conn == nil {
		m.reapLocked()
		return errors.New("jukebox: mpv ipc socket did not become ready")
	}
	m.conn = conn
	m.reader = bufio.NewReader(conn)
	return nil
}

func asFloat(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case json.Number:
		f, _ := n.Float64()
		return f
	case string:
		f, _ := strconv.ParseFloat(n, 64)
		return f
	default:
		return 0
	}
}
