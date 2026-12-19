package handlers

import (
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"strings"

	"github.com/ebrgr/tunetrail/engine/middleware"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/listenbrainz"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/utils"
	"github.com/google/uuid"
)

// LbzDeleteListenHandler implements the upstream POST /1/delete-listen contract:
// it removes the authenticated profile's listens whose derived recording MSID
// matches at the exact timestamp, with the same key and rate-limit group as
// submissions (ISSUE-353).
func LbzDeleteListenHandler(store db.ListenDeletionStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		l := logger.FromContext(r.Context())
		var body struct {
			ListenedAt    json.RawMessage `json:"listened_at"`
			RecordingMSID json.RawMessage `json:"recording_msid"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		// Upstream delete_listen rejects every other top-level key.
		decoder.DisallowUnknownFields()
		err := decoder.Decode(&body)
		var extra any
		if err != nil || decoder.Decode(&extra) != io.EOF {
			listenbrainz.WriteError(w, "Invalid JSON document submitted", 400)
			return
		}
		// An absent or null timestamp is missing; any non-integer value is invalid.
		if len(body.ListenedAt) == 0 || string(body.ListenedAt) == "null" {
			listenbrainz.WriteError(w, "Listen timestamp missing.", 400)
			return
		}
		var number json.Number
		if err = json.Unmarshal(body.ListenedAt, &number); err != nil {
			listenbrainz.WriteError(w, "Listen timestamp invalid.", 400)
			return
		}
		stamp, ok := new(big.Int).SetString(strings.TrimSpace(number.String()), 10)
		if !ok || !stamp.IsInt64() {
			listenbrainz.WriteError(w, "Listen timestamp invalid.", 400)
			return
		}
		if len(body.RecordingMSID) == 0 || string(body.RecordingMSID) == "null" {
			listenbrainz.WriteError(w, "Recording MSID missing.", 400)
			return
		}
		var raw string
		if err = json.Unmarshal(body.RecordingMSID, &raw); err != nil || raw == "" {
			listenbrainz.WriteError(w, "Recording MSID format invalid.", 400)
			return
		}
		id, err := uuid.Parse(raw)
		if err != nil || id == uuid.Nil {
			listenbrainz.WriteError(w, "Recording MSID format invalid.", 400)
			return
		}
		profile := middleware.ProfileFromContext(r.Context())
		if profile == nil {
			l.Debug().Msg("LbzDeleteListenHandler: Unauthorized request (user context is nil)")
			listenbrainz.WriteError(w, "unauthorized", 401)
			return
		}
		deleted, err := store.DeleteListensByRecordingMSID(db.WithProfile(r.Context(), profile.ID), strings.ToLower(raw), stamp.Int64(), listenbrainz.DeriveRecordingMSID)
		if err != nil {
			l.Err(err).Msg("LbzDeleteListenHandler: Failed to delete listen")
			listenbrainz.WriteError(w, "Cannot delete listen right now.", 503)
			return
		}
		if deleted == 0 {
			listenbrainz.WriteError(w, "No listen matched the submitted recording MSID and listened_at.", 404)
			return
		}
		// Log only bounded counts and identifiers; never credentials or payload text.
		l.Info().Str("recording_msid", strings.ToLower(raw)).Int64("listened_at", stamp.Int64()).Int("deleted", deleted).Msg("LbzDeleteListenHandler: Listen deleted")
		utils.WriteJSON(w, 200, map[string]string{"status": "ok"})
	}
}
