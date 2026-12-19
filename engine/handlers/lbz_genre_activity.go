package handlers

import (
	"net/http"
	"time"

	"github.com/ebrgr/tunetrail/engine/middleware"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/listenbrainz"
	"github.com/ebrgr/tunetrail/internal/utils"
)

// LbzGenreActivityHandler follows the upstream genre-activity envelope: raw
// genre/hour rows from the profile's enriched catalog, without zero-fill and
// without a source field (the upstream route has none). Only range is
// validated; count/offset are ignored.
func LbzGenreActivityHandler(store db.ListenBrainzGenreActivityStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		value := "all_time"
		if v, ok := r.URL.Query()["range"]; ok {
			value = v[0]
		}
		tf, err := lbzTimeframe(value, time.Now().UTC())
		if err != nil {
			listenbrainz.WriteError(w, "Invalid range: "+value, 400)
			return
		}
		snapshot, err := store.ListenBrainzGenreActivity(r.Context(), tf)
		if err != nil {
			listenbrainz.WriteError(w, "failed to read statistics", 503)
			return
		}
		if snapshot.Total == 0 {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		items := make([]map[string]any, 0, len(snapshot.Items))
		for _, item := range snapshot.Items {
			items = append(items, map[string]any{
				"genre":        item["genre"].(string),
				"hour":         item["hour"].(float64),
				"listen_count": item["listen_count"].(float64),
			})
		}
		to := tf.To.Unix() + 1
		if value == "all_time" {
			to = tf.To.Unix()
		}
		utils.WriteJSON(w, 200, map[string]any{"payload": map[string]any{
			"genre_activity": items,
			"from_ts":        tf.From.Unix(),
			"to_ts":          to,
			"range":          value,
			"last_updated":   snapshot.LastUpdated,
			"user_id":        middleware.ProfileFromContext(r.Context()).Slug,
		}})
	}
}
