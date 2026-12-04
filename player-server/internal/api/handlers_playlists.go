package api

import (
	"encoding/json"
	"git.buetow.org/player/player-server/internal/service"
	"net/http"
)

func (s *Server) handlePlaylists(w http.ResponseWriter, r *http.Request) {
	svc := s.media.Playlists
	if !requireService(w, svc) {
		return
	}
	user, id := userIDFromContext(r), r.PathValue("playlist_id")
	var result any
	var err error
	switch r.Method {
	case http.MethodGet:
		if id == "" {
			result, err = svc.List(r.Context(), user)
		} else {
			result, err = svc.Get(r.Context(), user, id)
		}
	case http.MethodDelete:
		err = svc.Delete(r.Context(), user, id)
	default:
		var body struct {
			MediaIDs   []int64 `json:"media_ids"`
			Visibility *string `json:"visibility"`
			OwnerID    *int64  `json:"owner_id"`
			Name       string  `json:"name"`
			Comment    string  `json:"comment"`
			AlbumKey   string  `json:"album_key"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 262144)
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&body); err != nil {
			writeError(w, 400, "Invalid playlist request.")
			return
		}
		if body.MediaIDs != nil && (r.Method != http.MethodPost || id != "") {
			writeError(w, 400, "Queue songs can only be supplied when creating a playlist.")
			return
		}
		if r.Method == http.MethodPost && id != "" {
			result, err = svc.AddAlbum(r.Context(), user, id, body.AlbumKey)
		} else if r.Method == http.MethodPost {
			if body.OwnerID != nil {
				writeError(w, 400, "Ownership can be changed after creating a playlist.")
				return
			}
			if body.MediaIDs != nil {
				result, err = svc.CreateFromQueue(r.Context(), user, body.Name, body.Comment, body.Visibility, body.MediaIDs)
			} else {
				result, err = svc.CreateDetails(r.Context(), user, body.Name, body.Comment, body.Visibility)
			}
		} else {
			result, err = svc.UpdateDetails(r.Context(), user, id, body.Name, body.Comment, body.Visibility, body.OwnerID)
		}
	}
	if err != nil {
		handleError(w, err)
		return
	}
	if r.Method == http.MethodDelete {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	favorites, err := s.musicFavorites(r.Context(), user, "playlist")
	if err != nil {
		handleError(w, err)
		return
	}
	switch value := result.(type) {
	case []service.PlaylistView:
		filtered := make([]service.PlaylistView, 0, len(value))
		for _, p := range value {
			p.IsFavorite = favorites[p.ID]
			if r.URL.Query().Get("favorite") != "true" || p.IsFavorite {
				filtered = append(filtered, p)
			}
		}
		result = filtered
	case *service.PlaylistView:
		value.IsFavorite = favorites[value.ID]
	}
	status := http.StatusOK
	if r.Method == http.MethodPost && id == "" {
		status = http.StatusCreated
	}
	writeJSON(w, status, result)
}

func (s *Server) handlePlaylistSongs(w http.ResponseWriter, r *http.Request) {
	if !requireService(w, s.media.Playlists) {
		return
	}
	var body struct {
		Action   string  `json:"action"`
		EntryID  string  `json:"entry_id"`
		BeforeID string  `json:"before_entry_id"`
		MediaIDs []int64 `json:"media_ids"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 32768)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		writeError(w, 400, "Invalid playlist song request.")
		return
	}
	result, err := s.media.Playlists.EditSongs(r.Context(), userIDFromContext(r), r.PathValue("playlist_id"), body.Action, body.EntryID, body.BeforeID, body.MediaIDs)
	if err != nil {
		handleError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handlePlaylistMembership(w http.ResponseWriter, r *http.Request) {
	if !requireService(w, s.media.Playlists) {
		return
	}
	result, err := s.media.Playlists.Membership(r.Context(), userIDFromContext(r))
	if err != nil {
		handleError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}
func (s *Server) handleAddToPlaylists(w http.ResponseWriter, r *http.Request) {
	if !requireService(w, s.media.Playlists) {
		return
	}
	var body struct {
		PlaylistIDs []string `json:"playlist_ids"`
		MediaIDs    []int64  `json:"media_ids"`
		Policy      string   `json:"duplicate_policy"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 32768)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		writeError(w, 400, "Invalid playlist song request.")
		return
	}
	if err := s.media.Playlists.AddToPlaylists(r.Context(), userIDFromContext(r), body.PlaylistIDs, body.MediaIDs, body.Policy); err != nil {
		handleError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
