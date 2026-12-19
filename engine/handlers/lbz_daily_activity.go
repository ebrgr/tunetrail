package handlers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"time"

	"github.com/ebrgr/tunetrail/engine/middleware"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/listenbrainz"
	"github.com/ebrgr/tunetrail/internal/utils"
)

// lbzDailyGrid renders the weekday keys in the upstream insertion order
// (Monday..Sunday); encoding/json sorts plain map keys alphabetically.
type lbzDailyGrid struct {
	days []string
	grid map[string][]map[string]any
}

func (g lbzDailyGrid) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, day := range g.days {
		if i > 0 {
			buf.WriteByte(',')
		}
		key, err := json.Marshal(day)
		if err != nil {
			return nil, err
		}
		value, err := json.Marshal(g.grid[day])
		if err != nil {
			return nil, err
		}
		buf.Write(key)
		buf.WriteByte(':')
		buf.Write(value)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// LbzDailyActivityHandler follows the upstream daily-activity envelope: the
// complete Monday..Sunday grid of 24 UTC hours, zero-filled where no listens
// landed, over the ranking calendar periods (lbzTimeframe). Only range is
// validated; count/offset are ignored like every upstream activity route.
func LbzDailyActivityHandler(store db.ListenBrainzDailyActivityStore) http.HandlerFunc {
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
		snapshot, err := store.ListenBrainzDailyActivity(r.Context(), tf)
		if err != nil {
			listenbrainz.WriteError(w, "failed to read statistics", 503)
			return
		}
		if snapshot.Total == 0 {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		// SQLite %w numbers Sunday=0..Saturday=6; the grid is Monday-first.
		days := []string{"Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday", "Sunday"}
		counts := map[int]map[int]float64{}
		for _, item := range snapshot.Items {
			weekday := int(item["weekday"].(float64))
			hour := int(item["hour"].(float64))
			if counts[weekday] == nil {
				counts[weekday] = map[int]float64{}
			}
			counts[weekday][hour] = item["listen_count"].(float64)
		}
		grid := lbzDailyGrid{days: days, grid: map[string][]map[string]any{}}
		for i, day := range days {
			weekday := (i + 1) % 7 // Monday=1..Saturday=6, Sunday=0.
			cells := make([]map[string]any, 0, 24)
			for hour := 0; hour < 24; hour++ {
				var n float64
				if bucket := counts[weekday]; bucket != nil {
					n = bucket[hour]
				}
				cells = append(cells, map[string]any{"hour": hour, "listen_count": n})
			}
			grid.grid[day] = cells
		}
		to := tf.To.Unix() + 1
		if value == "all_time" {
			to = tf.To.Unix()
		}
		utils.WriteJSON(w, 200, map[string]any{"payload": map[string]any{
			"daily_activity": grid,
			"from_ts":        tf.From.Unix(),
			"to_ts":          to,
			"range":          value,
			"source":         "sqlite",
			"last_updated":   snapshot.LastUpdated,
			"user_id":        middleware.ProfileFromContext(r.Context()).Slug,
		}})
	}
}
