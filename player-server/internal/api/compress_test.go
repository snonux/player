package api

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWithCompression(t *testing.T) {
	body := strings.Repeat(`{"title":"song"},`, 200)
	handler := withCompression(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/json":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Length", "3400")
			_, _ = io.WriteString(w, body)
		case "/sniffed":
			_, _ = io.WriteString(w, "<!DOCTYPE html><html>"+body)
		case "/audio":
			w.Header().Set("Content-Type", "audio/mpeg")
			_, _ = io.WriteString(w, body)
		case "/range":
			w.Header().Set("Content-Type", "text/plain")
			w.Header().Set("Content-Range", "bytes 0-9/100")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = io.WriteString(w, body[:10])
		case "/empty":
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	get := func(path, accept string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if accept != "" {
			req.Header.Set("Accept-Encoding", accept)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	for _, path := range []string{"/json", "/sniffed"} {
		rec := get(path, "br, gzip;q=0.8")
		if rec.Header().Get("Content-Encoding") != "gzip" || rec.Header().Get("Content-Length") != "" {
			t.Fatalf("%s: headers %v, want gzip without length", path, rec.Header())
		}
		if !strings.Contains(rec.Header().Get("Vary"), "Accept-Encoding") {
			t.Fatalf("%s: Vary = %q", path, rec.Header().Get("Vary"))
		}
		zr, err := gzip.NewReader(rec.Body)
		if err != nil {
			t.Fatal(err)
		}
		plain, err := io.ReadAll(zr)
		if err != nil || !strings.Contains(string(plain), body) {
			t.Fatalf("%s: decoded body %q, %v", path, plain, err)
		}
	}
	for _, tc := range []struct{ path, accept string }{
		{"/json", ""}, {"/json", "gzip;q=0"}, {"/audio", "gzip"}, {"/range", "gzip"}, {"/empty", "gzip"},
	} {
		rec := get(tc.path, tc.accept)
		if rec.Header().Get("Content-Encoding") != "" {
			t.Fatalf("%s with %q: compressed, want identity", tc.path, tc.accept)
		}
	}
	if rec := get("/audio", "gzip"); rec.Body.String() != body {
		t.Fatal("audio body changed")
	}
}
