package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"git.buetow.org/player/player-server/internal/renderer"
)

// fakeRenderers records the SOAP actions a load sends, standing in for a
// discovered LAN speaker.
type fakeRenderers struct {
	commands []string
	actions  []string
	args     []map[string]string
}

func (f *fakeRenderers) Discover(context.Context) ([]renderer.Device, error) { return nil, nil }
func (f *fakeRenderers) Command(_ string, _ int64, _ string, _ int64, action string) error {
	f.commands = append(f.commands, action)
	return nil
}
func (f *fakeRenderers) Release(string, int64) {}
func (f *fakeRenderers) Action(_ context.Context, _ string, _ int64, action string, args map[string]string) (map[string]string, error) {
	f.actions = append(f.actions, action)
	f.args = append(f.args, args)
	return map[string]string{}, nil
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
