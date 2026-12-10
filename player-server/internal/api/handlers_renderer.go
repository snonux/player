package api

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"git.buetow.org/player/player-server/internal/renderer"
)

type rendererCommand struct {
	SessionID string  `json:"session_id"`
	Revision  int64   `json:"revision"`
	DeviceID  string  `json:"device_id"`
	Action    string  `json:"action"`
	MediaID   int64   `json:"media_id"`
	Position  float64 `json:"position"`
}

// rendererController is the part of *renderer.Manager the handlers use.
// It is an interface so tests can record the SOAP actions sent to a speaker
// without SSDP discovery or a real device on the network.
type rendererController interface {
	Discover(ctx context.Context) ([]renderer.Device, error)
	Command(id string, user int64, session string, revision int64, action string) error
	Release(id string, user int64)
	Action(ctx context.Context, id string, user int64, action string, args map[string]string) (map[string]string, error)
}

// routesRenderer keeps LAN discovery and control behind normal authentication.
func (s *Server) routesRenderer() {
	s.renderers = renderer.New()
	// Serialize the revision check with the complete SetURI/Seek/Play SOAP
	// sequence and Stop; a newer Stop cannot be overtaken by an older Play.
	var control sync.Mutex
	s.handleBoth(http.MethodGet, "/api/renderers", s.requireSession(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		devices, err := s.renderers.Discover(r.Context())
		if err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Cannot search the server network for speakers"})
			return
		}
		writeJSON(w, http.StatusOK, devices)
	}))
	s.handleBoth(http.MethodPost, "/api/renderers/control", s.requireSession(func(w http.ResponseWriter, r *http.Request) {
		control.Lock()
		defer control.Unlock()
		s.handleRendererControl(s.renderers, w, r)
	}))
}

// handleRendererControl validates a renderer command and dispatches it:
// "load" starts a track on the speaker, everything else is a transport
// action on the speaker the account already controls.
func (s *Server) handleRendererControl(manager rendererController, w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	command, ok := decodeRendererCommand(w, r)
	if !ok {
		return
	}
	user := userIDFromContext(r)
	if command.Action == "load" {
		s.handleRendererLoad(manager, w, r, user, command)
		return
	}
	if err := manager.Command(command.DeviceID, user, command.SessionID, command.Revision, command.Action); err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	handleRendererTransport(manager, w, r, user, command)
}

// decodeRendererCommand reads and bounds-checks the JSON command, writing a
// 400 and returning false when it is malformed.
func decodeRendererCommand(w http.ResponseWriter, r *http.Request) (rendererCommand, bool) {
	var command rendererCommand
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&command); err != nil {
		badRequest(w, "invalid renderer command")
		return command, false
	}
	if raw, err := hex.DecodeString(command.SessionID); err != nil || len(raw) != 16 || command.Revision < 1 || command.Revision > 9007199254740991 {
		badRequest(w, "invalid renderer session")
		return command, false
	}
	if command.Position < 0 || command.Position > 7*24*3600 {
		badRequest(w, "invalid position")
		return command, false
	}
	return command, true
}

// handleRendererLoad claims the speaker and makes it fetch the track from a
// ticket-scoped /cast/ URL. The URL is built from the operator's PUBLIC_URL
// only: the speaker, not the browser, fetches it, so a Host header chosen by
// a signed-in client would aim the speaker at any host:port on its network.
// Without PUBLIC_URL the load fails before the speaker is claimed.
func (s *Server) handleRendererLoad(manager rendererController, w http.ResponseWriter, r *http.Request, user int64, command rendererCommand) {
	if s.cfg.PublicURL == "" {
		writeError(w, http.StatusServiceUnavailable, "Speaker playback is not set up: the server administrator must set PUBLIC_URL to the address speakers use to reach this server.")
		return
	}
	if !requireService(w, s.media.Browse) {
		return
	}
	media, err := s.media.Browse.StreamMedia(r.Context(), command.MediaID, user)
	if err != nil || media == nil {
		writeFileError(w, err)
		return
	}
	stream, err := s.streamer.Open(r.Context(), media, false)
	if err != nil {
		writeFileError(w, err)
		return
	}
	contentType := stream.ContentType
	_ = stream.File.Close()
	if !strings.HasPrefix(contentType, "audio/") {
		badRequest(w, "Choose an audio track for this speaker")
		return
	}
	if err = manager.Command(command.DeviceID, user, command.SessionID, command.Revision, "load"); err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	ticket, _ := s.castTickets.Issue(user, command.MediaID, castTicketTTL)
	// Ticket-scoped media URLs are the only URLs sent to LAN devices. In
	// particular no cookie, bearer token, client URL, Host or proxy header
	// is forwarded.
	uri := s.cfg.PublicURL + "/cast/" + ticket + "/stream"
	metadata := `<DIDL-Lite xmlns="urn:schemas-upnp-org:metadata-1-0/DIDL-Lite/" xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:upnp="urn:schemas-upnp-org:metadata-1-0/upnp/"><item id="0" parentID="0" restricted="1"><dc:title>` + rendererXML(media.FileName) + `</dc:title><upnp:class>object.item.audioItem.musicTrack</upnp:class><res protocolInfo="http-get:*:` + rendererXML(contentType) + `:*">` + rendererXML(uri) + `</res></item></DIDL-Lite>`
	if err = startRendererPlayback(r.Context(), manager, user, command, uri, metadata); err != nil {
		rendererError(w)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"state": "PLAYING", "duration": media.Duration})
}

// startRendererPlayback sends SetAVTransportURI, an optional Seek and Play.
// On any failure it stops and releases the speaker so it is free again.
func startRendererPlayback(ctx context.Context, manager rendererController, user int64, command rendererCommand, uri, metadata string) error {
	_, err := manager.Action(ctx, command.DeviceID, user, "SetAVTransportURI", map[string]string{"CurrentURI": uri, "CurrentURIMetaData": metadata})
	if err == nil && command.Position > 0 {
		_, err = manager.Action(ctx, command.DeviceID, user, "Seek", map[string]string{"Unit": "REL_TIME", "Target": rendererTime(command.Position)})
	}
	if err == nil {
		_, err = manager.Action(ctx, command.DeviceID, user, "Play", map[string]string{"Speed": "1"})
	}
	if err != nil {
		_, _ = manager.Action(ctx, command.DeviceID, user, "Stop", nil)
		manager.Release(command.DeviceID, user)
	}
	return err
}

// handleRendererTransport runs play/pause/stop/seek/status on a speaker the
// account has already claimed (manager.Command succeeded).
func handleRendererTransport(manager rendererController, w http.ResponseWriter, r *http.Request, user int64, command rendererCommand) {
	var action string
	var args map[string]string
	switch command.Action {
	case "play":
		action = "Play"
		args = map[string]string{"Speed": "1"}
	case "pause":
		action = "Pause"
	case "stop":
		action = "Stop"
	case "seek":
		action = "Seek"
		args = map[string]string{"Unit": "REL_TIME", "Target": rendererTime(command.Position)}
	case "status":
		writeRendererStatus(manager, w, r, user, command.DeviceID)
		return
	default:
		badRequest(w, "unknown renderer action")
		return
	}
	_, err := manager.Action(r.Context(), command.DeviceID, user, action, args)
	if command.Action == "stop" {
		manager.Release(command.DeviceID, user)
	}
	if err != nil {
		rendererError(w)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// writeRendererStatus reports the speaker's transport state and position.
func writeRendererStatus(manager rendererController, w http.ResponseWriter, r *http.Request, user int64, device string) {
	position, err := manager.Action(r.Context(), device, user, "GetPositionInfo", nil)
	if err != nil {
		rendererError(w)
		return
	}
	state, err := manager.Action(r.Context(), device, user, "GetTransportInfo", nil)
	if err != nil {
		rendererError(w)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"state": state["CurrentTransportState"], "position": rendererSeconds(position["RelTime"]), "duration": rendererSeconds(position["TrackDuration"])})
}

func rendererError(w http.ResponseWriter) {
	writeJSON(w, http.StatusBadGateway, map[string]string{"error": "Speaker unavailable or refused playback. Check its network and format, then reconnect or return to this device."})
}
func rendererTime(seconds float64) string {
	d := int64(seconds)
	return fmt.Sprintf("%02d:%02d:%02d", d/3600, (d/60)%60, d%60)
}
func rendererSeconds(value string) float64 {
	parts := strings.Split(value, ":")
	if len(parts) != 3 {
		return 0
	}
	d, err := time.ParseDuration(parts[0] + "h" + parts[1] + "m" + parts[2] + "s")
	if err != nil || d < 0 {
		return 0
	}
	return d.Seconds()
}

func rendererXML(value string) string {
	var out bytes.Buffer
	_ = xml.EscapeText(&out, []byte(value))
	return out.String()
}
