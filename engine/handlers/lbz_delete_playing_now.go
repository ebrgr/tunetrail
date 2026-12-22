package handlers

import (
	"encoding/json"
	"io"
	"net/http"

	"github.com/ebrgr/tunetrail/engine/middleware"
	"github.com/ebrgr/tunetrail/internal/listenbrainz"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/utils"
)

// maxDeletePlayingNowBytes bounds a body that carries at most one client name.
const maxDeletePlayingNowBytes = 4096

// LbzDeletePlayingNowHandler implements the upstream POST /1/playing-now/delete
// contract for the authenticated profile (ISSUE-394). Unlike upstream, the body is
// validated even when nothing is playing, so a broken client always gets 400.
func LbzDeletePlayingNowHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		profile := middleware.ProfileFromContext(r.Context())
		if profile == nil {
			listenbrainz.WriteError(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxDeletePlayingNowBytes))
		if err != nil {
			listenbrainz.WriteError(w, "Cannot read the request body.", http.StatusBadRequest)
			return
		}
		client := ""
		if len(raw) > 0 {
			var body map[string]any
			// A JSON null decodes without error but leaves the map nil.
			if err := json.Unmarshal(raw, &body); err != nil || body == nil {
				listenbrainz.WriteError(w, "Invalid JSON document submitted. Top level of JSON document should be a json object.", http.StatusBadRequest)
				return
			}
			// Upstream treats a null or empty client like an absent one.
			if value := body["client"]; value != nil {
				var ok bool
				if client, ok = value.(string); !ok {
					listenbrainz.WriteError(w, "The 'client' field must be a string.", http.StatusBadRequest)
					return
				}
			}
		}
		if !listening.ClearNowPlaying(profile.ID, client) {
			listenbrainz.WriteError(w, "No playing now listen found for the specified client.", http.StatusNotFound)
			return
		}
		utils.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	}
}
