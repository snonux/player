package api

import (
	"fmt"
	"net/http"
	"time"

	"git.buetow.org/player/player-server/internal/service"
)

// fileETag formats the legacy size/mtime cover validator. Media byte validators
// use fileversion checkpoints captured from opened descriptors instead.
func fileETag(size int64, modTime time.Time) string {
	return fmt.Sprintf("%d-%d", size, modTime.UnixNano())
}

// serveFileResult opens a stream for the given FileResult and writes it to the
// response. If the file requires remuxing (e.g. format conversion), it
// delegates to serveRemuxed; otherwise it uses http.ServeContent for efficient
// range-request support and ETag-based revalidation.
//
// s.streamer is required at construction time (see NewServerWithLogger), so it
// is guaranteed non-nil here. We previously fell back to a default streamer
// when nil, which silently hid wiring mistakes and violated the Dependency
// Inversion Principle by letting the handler decide its own dependency.
func (s *Server) serveFileResult(w http.ResponseWriter, r *http.Request, res *service.FileResult, attachment bool) {
	streamer := s.streamer

	stream, err := streamer.Open(r.Context(), res, attachment)
	if err != nil {
		s.logger.Warn("api stream open failed", "file", res.FileName, "err", err)
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	defer stream.File.Close()

	if stream.Remuxed {
		s.serveRemuxed(w, r, streamer, stream)
		return
	}

	if attachment {
		// A browser download of a large file cannot resume like a media
		// player does with Range requests, so it must not be cut by the
		// server's write deadline (same as the zip and podcast downloads).
		_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
		disp := fmt.Sprintf("attachment; filename=%q", res.FileName)
		w.Header().Set("Content-Disposition", disp)
	}
	w.Header().Set("Content-Type", stream.ContentType)
	w.Header().Set("Accept-Ranges", "bytes")
	// Production revisions come from the opened descriptor and include change
	// time/inode, so restored mtime cannot reuse an old validator. ServeContent
	// reads If-None-Match / If-Match from the request once ETag is set, so
	// clients (iOS audio player, podcast clients) can revalidate cached
	// downloads without re-fetching the full body.
	if stream.Revision != "" {
		w.Header().Set("ETag", fmt.Sprintf("%q", stream.Revision))
	} else {
		w.Header().Set("Cache-Control", "no-store")
	}
	s.logger.Info("api stream file", "file", stream.FileName, "size", stream.Size, "range", r.Header.Get("Range"))
	// A date-only conditional cannot detect a replacement preserving mtime.
	http.ServeContent(w, r, stream.FileName, time.Time{}, stream.File)
}

// serveRemuxed writes a remuxed (format-converted) media stream directly to
// the response writer. It sets appropriate headers (Content-Type,
// Cache-Control, and optionally X-Duration) and streams the output of the
// remux operation. Errors during remuxing are logged but cannot be propagated
// as headers may already have been written.
func (s *Server) serveRemuxed(w http.ResponseWriter, r *http.Request, streamer service.MediaStreamer, stream *service.StreamResult) {
	w.Header().Set("Content-Type", stream.ContentType)
	w.Header().Set("Cache-Control", "no-store")
	if stream.Duration > 0 {
		w.Header().Set("X-Duration", fmt.Sprintf("%f", stream.Duration))
	}
	s.logger.Info("api remux stream file", "file", stream.FileName, "size", stream.Size, "range", r.Header.Get("Range"))
	if err := streamer.Remux(r.Context(), stream, w); err != nil {
		s.logger.Error("remux media", "file", stream.FileName, "err", err)
	}
}
