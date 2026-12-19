package handlers

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/ebrgr/tunetrail/engine/middleware"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/listenbrainz"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/utils"
)

// LbzPlayingNowHandler projects the ephemeral catalog entry into upstream NowPlayingListen.to_api.
// It echoes the submitted track_metadata verbatim, like upstream does, and fills
// only what the client did not send from the resolved catalog identity.
func LbzPlayingNowHandler(store db.TrackStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		now, err := listening.ReadNowPlaying(r.Context(), store)
		if err != nil {
			listenbrainz.WriteError(w, "Cannot fetch user playing now right now.", http.StatusServiceUnavailable)
			return
		}
		user := middleware.ProfileFromContext(r.Context()).Slug
		listens := []any{}
		if now.CurrentlyPlaying {
			artists := make([]string, 0, len(now.Track.Artists))
			for _, artist := range now.Track.Artists {
				artists = append(artists, artist.Name)
			}
			meta := map[string]any{}
			if len(now.Submitted.TrackMeta) > 0 {
				// The submission endpoint already bounded this object's size.
				// A failure here is impossible for stored entries, but a stale or
				// tampered cache must degrade to the catalog-only shape.
				if err := json.Unmarshal(now.Submitted.TrackMeta, &meta); err != nil {
					meta = map[string]any{}
				}
			}
			// Complete only missing fields from the resolved catalog, never
			// overwriting what the client sent.
			if _, ok := meta["artist_name"]; !ok {
				meta["artist_name"] = strings.Join(artists, ", ")
			}
			if _, ok := meta["track_name"]; !ok {
				meta["track_name"] = now.Track.Title
			}
			if _, ok := meta["release_name"]; !ok && now.Track.AlbumTitle != "" {
				meta["release_name"] = now.Track.AlbumTitle
			}
			info, _ := meta["additional_info"].(map[string]any)
			if info == nil {
				info = map[string]any{}
			}
			if _, ok := info["recording_mbid"]; !ok && now.Track.MbzID != nil {
				info["recording_mbid"] = now.Track.MbzID.String()
			}
			_, hasDuration := info["duration"]
			_, hasDurationMs := info["duration_ms"]
			if !hasDuration && !hasDurationMs && now.Track.Duration > 0 {
				info["duration_ms"] = int64(now.Track.Duration) * 1000
			}
			if _, ok := info["artist_names"]; !ok {
				info["artist_names"] = artists
			}
			if _, ok := meta["additional_info"]; !ok && len(info) > 0 {
				meta["additional_info"] = info
			}
			if _, ok := meta["mbid_mapping"]; !ok && now.Track.MbzID != nil {
				// The recents screen reads mbid_mapping first, as it does for history items.
				meta["mbid_mapping"] = map[string]any{"recording_mbid": now.Track.MbzID.String()}
			}
			listens = append(listens, map[string]any{"track_metadata": meta, "user_name": user, "playing_now": true})
		}
		utils.WriteJSON(w, http.StatusOK, map[string]any{"payload": map[string]any{"count": len(listens), "user_id": user, "playing_now": true, "listens": listens}})
	}
}
