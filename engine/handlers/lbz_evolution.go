package handlers

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ebrgr/tunetrail/engine/middleware"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/listenbrainz"
	"github.com/ebrgr/tunetrail/internal/utils"
)

// lbzEvolutionWeekdays and lbzEvolutionMonths name the upstream time units;
// SQLite strftime buckets are zero-based numbers ("0".."6", "01".."12").
var (
	lbzEvolutionWeekdays = []string{"Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"}
	lbzEvolutionMonths   = []string{"January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"}
)

// lbzEvolutionUnit maps a stats range to the artist evolution time unit:
// weeks count weekdays, months count month days, and longer ranges count months.
func lbzEvolutionUnit(value string) string {
	switch value {
	case "week", "this_week":
		return "weekday"
	case "month", "this_month":
		return "monthday"
	case "year", "this_year", "half_yearly", "quarter":
		return "month"
	default: // all_time
		return "year"
	}
}

// lbzEvolutionLabel converts the SQLite bucket into the upstream display
// token; unknown buckets pass through instead of failing the whole series.
func lbzEvolutionLabel(unit, bucket string) string {
	switch unit {
	case "weekday":
		if n, err := strconv.Atoi(bucket); err == nil && n >= 0 && n < len(lbzEvolutionWeekdays) {
			return lbzEvolutionWeekdays[n]
		}
	case "monthday":
		return strings.TrimLeft(bucket, "0")
	case "month":
		if n, err := strconv.Atoi(bucket); err == nil && n >= 1 && n <= len(lbzEvolutionMonths) {
			return lbzEvolutionMonths[n-1]
		}
	}
	return bucket
}

// LbzArtistEvolutionHandler follows the upstream artist-evolution-activity
// envelope: raw per-unit rows without count/offset pagination. The timeframe
// reuses the generic stats selector periods (lbzTimeframe, the same calendar
// windows as the rankings — upstream dates_for_stats_range), not the
// listening-activity comparison windows; a unit only appears when some artist
// has listens in it, so empty history stays a bare 204.
func LbzArtistEvolutionHandler(store db.ListenBrainzArtistEvolutionStore) http.HandlerFunc {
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
		unit := lbzEvolutionUnit(value)
		snapshot, err := store.ListenBrainzArtistEvolution(r.Context(), tf, unit)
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
				"time_unit":    lbzEvolutionLabel(unit, item["bucket"].(string)),
				"artist_mbid":  item["artist_mbid"],
				"artist_name":  item["artist_name"],
				"listen_count": item["listen_count"],
			})
		}
		to := tf.To.Unix() + 1
		if value == "all_time" {
			to = tf.To.Unix()
		}
		utils.WriteJSON(w, 200, map[string]any{"payload": map[string]any{
			"artist_evolution_activity": items,
			"from_ts":                   tf.From.Unix(),
			"to_ts":                     to,
			"range":                     value,
			"source":                    "sqlite",
			"last_updated":              snapshot.LastUpdated,
			"user_id":                   middleware.ProfileFromContext(r.Context()).Slug,
		}})
	}
}
