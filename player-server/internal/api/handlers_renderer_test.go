package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"git.buetow.org/player/player-server/internal/renderer"
)

// fakeRenderers records the SOAP actions sent to a speaker, standing in for
// a discovered LAN speaker. replies holds canned SOAP results per action;
// failAction makes that action fail as an unreachable speaker would.
type fakeRenderers struct {
	commands   []string
	actions    []string
	args       []map[string]string
	replies    map[string]map[string]string
	failAction string
	released   bool
}

func (f *fakeRenderers) Discover(context.Context) ([]renderer.Device, error) { return nil, nil }
func (f *fakeRenderers) Command(_ string, _ int64, _ string, _ int64, action string) error {
	f.commands = append(f.commands, action)
	return nil
}
func (f *fakeRenderers) Release(string, int64) { f.released = true }
func (f *fakeRenderers) Action(_ context.Context, _ string, _ int64, action string, args map[string]string) (map[string]string, error) {
	f.actions = append(f.actions, action)
	f.args = append(f.args, args)
	if action == f.failAction {
		return nil, errors.New("renderer unreachable")
	}
	if reply, ok := f.replies[action]; ok {
		return reply, nil
	}
	return map[string]string{}, nil
}

// TestRendererTransportActions drives every non-load action through the
// route with a fake speaker: the SOAP action and arguments sent, the
// response, release on stop, and the 400/502 error paths.
func TestRendererTransportActions(t *testing.T) {
	status := map[string]map[string]string{
		"GetPositionInfo":  {"RelTime": "00:01:02", "TrackDuration": "00:03:00"},
		"GetTransportInfo": {"CurrentTransportState": "PLAYING"},
	}
	for _, tc := range []struct {
		name, action, fail string
		position           float64
		wantCode           int
		wantActions        string
		wantBody           string
		wantRelease        bool
	}{
		{name: "play", action: "play", wantCode: 200, wantActions: "Play", wantBody: `"ok":true`},
		{name: "pause", action: "pause", wantCode: 200, wantActions: "Pause", wantBody: `"ok":true`},
		{name: "stop", action: "stop", wantCode: 200, wantActions: "Stop", wantBody: `"ok":true`, wantRelease: true},
		{name: "seek", action: "seek", position: 3661, wantCode: 200, wantActions: "Seek", wantBody: `"ok":true`},
		{name: "status", action: "status", wantCode: 200, wantActions: "GetPositionInfo,GetTransportInfo", wantBody: `{"duration":180,"position":62,"state":"PLAYING"}`},
		{name: "unknown action", action: "fetch", wantCode: 400, wantBody: "unknown renderer action"},
		{name: "play fails", action: "play", fail: "Play", wantCode: 502, wantActions: "Play", wantBody: "Speaker unavailable"},
		{name: "stop fails still releases", action: "stop", fail: "Stop", wantCode: 502, wantActions: "Stop", wantRelease: true},
		{name: "status position fails", action: "status", fail: "GetPositionInfo", wantCode: 502, wantActions: "GetPositionInfo"},
		{name: "status transport fails", action: "status", fail: "GetTransportInfo", wantCode: 502, wantActions: "GetPositionInfo,GetTransportInfo"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newCastTestEnv(t)
			fake := &fakeRenderers{replies: status, failAction: tc.fail}
			env.srv.renderers = fake
			body := fmt.Sprintf(`{"session_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","revision":1,"device_id":"speaker","action":%q,"position":%v}`, tc.action, tc.position)
			req := httptest.NewRequest(http.MethodPost, "/api/renderers/control", strings.NewReader(body))
			req.AddCookie(env.cookie)
			response := httptest.NewRecorder()
			env.srv.ServeHTTP(response, req)
			if response.Code != tc.wantCode || !strings.Contains(response.Body.String(), tc.wantBody) {
				t.Fatalf("got %d %s, want %d containing %s", response.Code, response.Body.String(), tc.wantCode, tc.wantBody)
			}
			if got := strings.Join(fake.actions, ","); got != tc.wantActions {
				t.Fatalf("actions = %q, want %q", got, tc.wantActions)
			}
			if fake.released != tc.wantRelease {
				t.Fatalf("released = %v, want %v", fake.released, tc.wantRelease)
			}
			if tc.action == "seek" && fake.args[0]["Target"] != "01:01:01" {
				t.Fatalf("seek args = %v", fake.args[0])
			}
		})
	}
}

// rendererLoad posts a load of the cast test env's audio track (media 5)
// with a client-chosen Host header.
func rendererLoad(t *testing.T, env castTestEnv, host string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/renderers/control", strings.NewReader(`{"session_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","revision":1,"device_id":"speaker","action":"load","media_id":5}`))
	req.Host = host
	req.AddCookie(env.cookie)
	response := httptest.NewRecorder()
	env.srv.ServeHTTP(response, req)
	return response
}

// TestRendererLoadUsesConfiguredPublicURL: the speaker must be sent a stream
// URL on the operator's PUBLIC_URL, never on the Host the client chose.
func TestRendererLoadUsesConfiguredPublicURL(t *testing.T) {
	env := newCastTestEnv(t)
	fake := &fakeRenderers{}
	env.srv.renderers = fake
	env.srv.cfg.PublicURL = "http://192.168.1.10:8080"
	response := rendererLoad(t, env, "attacker.example:9999")
	if response.Code != http.StatusOK {
		t.Fatalf("load: %d %s", response.Code, response.Body.String())
	}
	if len(fake.actions) == 0 || fake.actions[0] != "SetAVTransportURI" {
		t.Fatalf("actions = %v", fake.actions)
	}
	uri := fake.args[0]["CurrentURI"]
	if !strings.HasPrefix(uri, "http://192.168.1.10:8080/cast/") || !strings.HasSuffix(uri, "/stream") {
		t.Fatalf("CurrentURI = %q, want it on the configured public URL", uri)
	}
	for key, value := range fake.args[0] {
		if strings.Contains(value, "attacker.example") {
			t.Fatalf("%s carries the client Host: %q", key, value)
		}
	}
}

// TestRendererLoadWithoutPublicURLFails: with PUBLIC_URL unset the load must
// fail clearly instead of falling back to the request Host, and must neither
// claim the speaker nor send it anything.
func TestRendererLoadWithoutPublicURLFails(t *testing.T) {
	env := newCastTestEnv(t)
	fake := &fakeRenderers{}
	env.srv.renderers = fake
	response := rendererLoad(t, env, "attacker.example:9999")
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("load without PUBLIC_URL: %d %s", response.Code, response.Body.String())
	}
	if !strings.Contains(response.Body.String(), "PUBLIC_URL") {
		t.Fatalf("error does not tell the admin what to set: %s", response.Body.String())
	}
	if len(fake.commands) != 0 || len(fake.actions) != 0 {
		t.Fatalf("speaker touched: commands=%v actions=%v", fake.commands, fake.actions)
	}
}

func TestRendererTime(t *testing.T) {
	for _, seconds := range []float64{0, 62, 3599, 3601, 86400} {
		if got := rendererSeconds(rendererTime(seconds)); got != seconds {
			t.Fatalf("%v roundtrip %v", seconds, got)
		}
	}
	for _, value := range []string{"NOT_IMPLEMENTED", "", "0", "-1:00:00"} {
		if rendererSeconds(value) != 0 {
			t.Fatal(value)
		}
	}
}

func TestRendererAPIAuthenticationAndInput(t *testing.T) {
	env := newCastTestEnv(t)
	handler := env.srv
	for _, path := range []string{"/api/renderers/control", "/api/v1/renderers/control"} {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"session_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","revision":1,"device_id":"arbitrary","action":"status"}`))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("%s unauthenticated: %d", path, response.Code)
		}
		for _, body := range []string{`{"session_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","revision":1,"device_id":"arbitrary","action":"fetch","url":"http://127.0.0.1"}`, `{"session_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","revision":1,"device_id":"arbitrary","action":"seek","position":-1}`, `{"session_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","revision":1,"device_id":"arbitrary","action":"load","media_id":99}`, `{"session_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","revision":1,"device_id":"arbitrary","action":"status"}`} {
			req = httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
			req.AddCookie(env.cookie)
			response = httptest.NewRecorder()
			handler.ServeHTTP(response, req)
			if response.Code == http.StatusNotFound && strings.Contains(body, "status") {
				t.Fatalf("renderer control route missing: %s", path)
			}
			if response.Code == http.StatusOK {
				t.Fatalf("accepted invalid/undiscovered command %s", body)
			}
		}
	}
}
