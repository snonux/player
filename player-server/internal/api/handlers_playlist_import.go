package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"git.buetow.org/player/player-server/internal/service"
)

func (s *Server) handlePlaylistImport(w http.ResponseWriter, r *http.Request) {
	if !requireService(w, s.media.Playlists) {
		return
	}
	var body service.PlaylistImportRequest
	r.Body = http.MaxBytesReader(w, r.Body, 16384)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		writeError(w, 400, "Invalid import request.")
		return
	}
	result, err := s.media.Playlists.ImportM3U(r.Context(), userIDFromContext(r), body)
	var conflict *service.ImportLibraryConflict
	if errors.As(err, &conflict) {
		// The 409 also lists the libraries holding the file, so clients can
		// let the user choose one and retry with library_id.
		writeJSON(w, http.StatusConflict, map[string]any{"error": conflict.Error(), "libraries": conflict.Libraries})
		return
	}
	if err != nil {
		handleError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handlePlaylistSource(w http.ResponseWriter, r *http.Request) {
	if !requireService(w, s.media.Playlists) {
		return
	}
	result, err := s.media.Playlists.SyncPlaylist(r.Context(), userIDFromContext(r), r.PathValue("playlist_id"), r.Method == http.MethodDelete)
	if err != nil {
		handleError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}
