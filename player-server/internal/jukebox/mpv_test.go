package jukebox

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestFakeMPVHelper is not a test: run as a child process it plays mpv's
// IPC side, answering every request with success. With
// PLAYER_FAKE_MPV_STALL set to a duration, the reply to the first request
// of each connection arrives that late, like an mpv that is busy for a
// moment (the reply still comes, so a later read must skip it).
func TestFakeMPVHelper(t *testing.T) {
	socket := os.Getenv("PLAYER_FAKE_MPV_SOCKET")
	if socket == "" {
		t.Skip("helper process only")
	}
	stall, _ := time.ParseDuration(os.Getenv("PLAYER_FAKE_MPV_STALL"))
	ln, err := net.Listen("unix", socket)
	if err != nil {
		os.Exit(2)
	}
	for {
		conn, err := ln.Accept()
		if err != nil {
			os.Exit(0)
		}
		go func(c net.Conn) {
			r := bufio.NewReader(c)
			first := true
			for {
				line, err := r.ReadBytes('\n')
				if err != nil {
					return
				}
				if first && stall > 0 {
					time.Sleep(stall)
				}
				first = false
				var req struct {
					RequestID int `json:"request_id"`
				}
				_ = json.Unmarshal(line, &req)
				// An unsolicited event in the same write as the reply must
				// not be lost for the next request.
				resp, _ := json.Marshal(map[string]any{"request_id": req.RequestID, "error": "success", "data": false})
				_, _ = c.Write(append(append([]byte(`{"event":"idle"}`+"\n"), resp...), '\n'))
			}
		}(conn)
	}
}

func fakeMPV(t *testing.T) (*MPV, *[]int) {
	t.Helper()
	return fakeMPVStalling(t, 0)
}

// fakeMPVStalling is fakeMPV whose first reply per connection is delayed
// by stall (0 = never).
func fakeMPVStalling(t *testing.T, stall time.Duration) (*MPV, *[]int) {
	t.Helper()
	dir, err := os.MkdirTemp("", "mpv")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	var pids []int
	m := &MPV{bin: os.Args[0], sock: filepath.Join(dir, "s")}
	m.launch = func(socket string) (*exec.Cmd, error) {
		cmd := exec.Command(os.Args[0], "-test.run=^TestFakeMPVHelper$")
		cmd.Env = append(os.Environ(), "PLAYER_FAKE_MPV_SOCKET="+socket, "PLAYER_FAKE_MPV_STALL="+stall.String())
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		pids = append(pids, cmd.Process.Pid)
		return cmd, nil
	}
	t.Cleanup(func() { _ = m.Close(context.Background()) })
	return m, &pids
}

// zombie reports whether pid is an unreaped child.
func zombie(pid int) bool {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	fields := strings.Fields(string(data[strings.LastIndexByte(string(data), ')')+1:]))
	return len(fields) > 0 && fields[0] == "Z"
}

// B3: after mpv dies the adapter starts a new one instead of failing
// forever, and the dead process is reaped.
func TestMPV_RestartsAfterProcessDies(t *testing.T) {
	m, pids := fakeMPV(t)
	ctx := context.Background()
	if err := m.Play(ctx); err != nil {
		t.Fatal(err)
	}
	if err := m.Pause(ctx); err != nil {
		t.Fatalf("second request on the same connection: %v", err)
	}
	first := (*pids)[0]
	if err := syscall.Kill(first, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	var err error
	for i := 0; i < 3; i++ {
		if err = m.Play(ctx); err == nil {
			break
		}
	}
	if err != nil {
		t.Fatalf("play after mpv died: %v", err)
	}
	if len(*pids) != 2 {
		t.Fatalf("mpv started %d times, want 2", len(*pids))
	}
	if zombie(first) {
		t.Fatalf("dead mpv %d left as zombie", first)
	}
}

func TestParseDevices(t *testing.T) {
	def := []Device{{ID: "auto", Name: "Default"}}
	cases := []struct {
		name string
		raw  any
		want []Device
	}{
		{"not a list", false, def},
		{"empty list", []any{}, def},
		{"only malformed rows", []any{"x", map[string]any{"description": "no name"}}, def},
		{"named rows", []any{
			map[string]any{"name": "auto", "description": "Autoselect"},
			map[string]any{"name": "alsa/hdmi"},
		}, []Device{{ID: "auto", Name: "Autoselect"}, {ID: "alsa/hdmi", Name: "alsa/hdmi"}}},
	}
	for _, c := range cases {
		got := parseDevices(c.raw)
		if len(got) != len(c.want) {
			t.Fatalf("%s: got %v, want %v", c.name, got, c.want)
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Fatalf("%s: got %v, want %v", c.name, got, c.want)
			}
		}
	}
}

// 9w4: mpv refusing a property is a reply, not an I/O failure: Status and
// Devices read it as empty instead of failing.
func TestIsReplyError(t *testing.T) {
	if !isReplyError(fmt.Errorf("wrapped: %w", &replyError{msg: "property unavailable"})) {
		t.Fatal("wrapped reply error not recognised")
	}
	if isReplyError(os.ErrDeadlineExceeded) {
		t.Fatal("timeout taken for an mpv reply")
	}
	if got := (&replyError{msg: "x"}).Error(); got != "mpv: x" {
		t.Fatalf("Error() = %q", got)
	}
}

// alive reports whether pid is a running, unreaped process.
func alive(pid int) bool {
	return syscall.Kill(pid, 0) == nil && !zombie(pid)
}

// 9w4: one timed-out status read is an I/O blip, not a dead mpv. Status
// must report the error (not a zeroed idle state) and must not kill the
// live process; the next poll skips the late reply and reads the truth.
// Timing: the first read times out at 500ms, the late reply comes at
// 700ms, inside the second request's deadline (1000ms).
func TestMPV_StatusTimeoutKeepsProcess(t *testing.T) {
	m, pids := fakeMPVStalling(t, 700*time.Millisecond)
	m.ipcTimeout = 500 * time.Millisecond
	ctx := context.Background()
	if _, err := m.Status(ctx); err == nil {
		t.Fatal("status with a timed-out read: want an error, got nil")
	}
	if len(*pids) != 1 || !alive((*pids)[0]) {
		t.Fatalf("status poll killed or restarted mpv: pids=%v", *pids)
	}
	st, err := m.Status(ctx)
	if err != nil {
		t.Fatalf("status after the blip: %v", err)
	}
	if !st.Playing { // the fake answers pause=false
		t.Fatalf("status after the blip: %+v", st)
	}
	if err := m.Play(ctx); err != nil {
		t.Fatalf("play after the blip: %v", err)
	}
	if len(*pids) != 1 {
		t.Fatalf("mpv started %d times, want 1", len(*pids))
	}
}

// 9w4: the device poll follows the same rule as Status.
func TestMPV_DevicesTimeoutKeepsProcess(t *testing.T) {
	m, pids := fakeMPVStalling(t, 700*time.Millisecond)
	m.ipcTimeout = 500 * time.Millisecond
	ctx := context.Background()
	if _, err := m.Devices(ctx); err == nil {
		t.Fatal("devices with a timed-out read: want an error, got nil")
	}
	if len(*pids) != 1 || !alive((*pids)[0]) {
		t.Fatalf("device poll killed or restarted mpv: pids=%v", *pids)
	}
	if _, err := m.Devices(ctx); err != nil {
		t.Fatalf("devices after the blip: %v", err)
	}
	if len(*pids) != 1 {
		t.Fatalf("mpv started %d times, want 1", len(*pids))
	}
}

// ow4: an idle jukebox recovers without a control command. Fewer than
// mpvMaxPollFailures failed polls in a row leave the process alone; the
// last of them drops it, so the next poll starts a fresh mpv.
func TestMPV_RepeatedPollFailuresRestartProcess(t *testing.T) {
	m, pids := fakeMPV(t)
	ctx := context.Background()
	if err := m.Play(ctx); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill((*pids)[0], syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	for i := 1; i <= mpvMaxPollFailures; i++ {
		if _, err := m.Status(ctx); err == nil {
			t.Fatalf("poll %d of a dead mpv: want an error, got nil", i)
		}
		if len(*pids) != 1 {
			t.Fatalf("poll %d restarted mpv early: pids=%v", i, *pids)
		}
	}
	if _, err := m.Status(ctx); err != nil {
		t.Fatalf("poll after %d failures: %v", mpvMaxPollFailures, err)
	}
	if len(*pids) != 2 {
		t.Fatalf("mpv started %d times, want 2", len(*pids))
	}
}

// ow4: only failures in a row count; a poll that gets an answer clears the
// tally, so scattered blips never add up to a restart.
func TestMPV_SuccessfulPollClearsFailureCount(t *testing.T) {
	m, _ := fakeMPV(t)
	ctx := context.Background()
	if err := m.Play(ctx); err != nil {
		t.Fatal(err)
	}
	m.pollFailures = mpvMaxPollFailures - 1
	if _, err := m.Status(ctx); err != nil {
		t.Fatal(err)
	}
	if m.pollFailures != 0 {
		t.Fatalf("pollFailures = %d after a good poll, want 0", m.pollFailures)
	}
}

// 9w4 negative: a poll of a really dead mpv fails without restarting it,
// and the next control command still restarts it (v44).
func TestMPV_PollOfDeadProcessLeavesRestartToControl(t *testing.T) {
	m, pids := fakeMPV(t)
	ctx := context.Background()
	if err := m.Play(ctx); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill((*pids)[0], syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if _, err := m.Status(ctx); err == nil {
		t.Fatal("status of a dead mpv: want an error, got nil")
	}
	if len(*pids) != 1 {
		t.Fatalf("status poll restarted mpv: pids=%v", *pids)
	}
	var err error
	for i := 0; i < 3; i++ {
		if err = m.Play(ctx); err == nil {
			break
		}
	}
	if err != nil {
		t.Fatalf("play after mpv died: %v", err)
	}
	if len(*pids) != 2 {
		t.Fatalf("mpv started %d times, want 2", len(*pids))
	}
}
