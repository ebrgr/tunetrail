package handlers

import (
	"net/http"
	"time"

	"github.com/ebrgr/tunetrail/engine/middleware"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/listenbrainz"
	"github.com/ebrgr/tunetrail/internal/utils"
)

// lbzActivityBounds mirrors get_time_range_bounds at upstream f332f815.
// Local snapshots use the calculation clock instead of Spark's latest ingested timestamp.
func lbzActivityBounds(value string, now time.Time) (db.Timeframe, string, string, error) {
	tf, err := lbzTimeframe(value, now)
	if err != nil {
		return tf, "", "", err
	}
	day := now.UTC().Truncate(24 * time.Hour)
	month := time.Date(day.Year(), day.Month(), 1, 0, 0, 0, 0, time.UTC)
	year := time.Date(day.Year(), 1, 1, 0, 0, 0, 0, time.UTC)
	from, to := tf.From, tf.To.Add(time.Second)
	entity, layout := "activity_day", "02 January 2006"
	switch value {
	case "all_time":
		return tf, "activity_year", "2006", nil
	case "this_week":
		yesterday := day.AddDate(0, 0, -1)
		from = yesterday.AddDate(0, 0, -(int(yesterday.Weekday())+6)%7-7)
		to = day
		layout = "Monday 02 January 2006"
	case "week":
		monday := day.AddDate(0, 0, -(int(day.Weekday())+6)%7)
		from, to = monday.AddDate(0, 0, -14), monday
		layout = "Monday 02 January 2006"
	case "this_month":
		from, to = month.AddDate(0, -1, 0), day
		if day.Day() == 1 {
			from = month.AddDate(0, -2, 0)
		}
	case "month":
		from, to = month.AddDate(0, -2, 0), month
	case "quarter":
		to = tf.To.Add(time.Second)
		from = to.AddDate(0, -6, 0)
	case "half_yearly":
		to = tf.To.Add(time.Second)
		from = to.AddDate(-1, 0, 0)
		entity, layout = "activity_month", "January 2006"
	case "this_year":
		from, to = year.AddDate(-1, 0, 0), day
		if day.Equal(year) {
			from = year.AddDate(-2, 0, 0)
		}
		entity, layout = "activity_month", "January 2006"
	case "year":
		from, to = year.AddDate(-2, 0, 0), year
		entity, layout = "activity_month", "January 2006"
	}
	return db.Timeframe{From: from, To: to.Add(-time.Second), Resolved: true}, entity, layout, nil
}

// LbzActivityHandler follows the activity envelope, which has no count/offset pagination.
func LbzActivityHandler(store db.ListenBrainzStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		value := "all_time"
		if v, ok := r.URL.Query()["range"]; ok {
			value = v[0]
		}
		tf, entity, layout, err := lbzActivityBounds(value, time.Now().UTC())
		if err != nil {
			listenbrainz.WriteError(w, "Invalid range: "+value, 400)
			return
		}
		snapshot, err := store.ListenBrainzStatistics(r.Context(), entity, tf, 1000, 0)
		if err != nil {
			listenbrainz.WriteError(w, "failed to read statistics", 503)
			return
		}
		if snapshot.Total == 0 {
			w.WriteHeader(204)
			return
		}
		counts := map[string]any{}
		for _, item := range snapshot.Items {
			counts[item["bucket"].(string)] = item["listen_count"]
		}
		keyLayout := "2006-01-02"
		if entity == "activity_month" {
			keyLayout = "2006-01"
		}
		if entity == "activity_year" {
			keyLayout = "2006"
		}
		items := make([]map[string]any, 0)
		end := tf.To.Add(time.Second)
		for start := tf.From; start.Before(end); {
			next := start.AddDate(0, 0, 1)
			if entity == "activity_month" {
				next = start.AddDate(0, 1, 0)
			}
			if entity == "activity_year" {
				next = start.AddDate(1, 0, 0)
			}
			n, exists := counts[start.Format(keyLayout)]
			if !exists {
				n = int64(0)
			}
			if value != "all_time" || exists {
				items = append(items, map[string]any{"from_ts": start.Unix(), "to_ts": next.Unix() - 1, "time_range": start.Format(layout), "listen_count": n})
			}
			start = next
		}
		to := end.Unix()
		if value == "all_time" {
			to = tf.To.Unix()
		}
		utils.WriteJSON(w, 200, map[string]any{"payload": map[string]any{
			"listening_activity": items, "from_ts": tf.From.Unix(), "to_ts": to,
			"range": value, "source": "sqlite", "last_updated": snapshot.LastUpdated,
			"user_id": middleware.ProfileFromContext(r.Context()).Slug,
		}})
	}
}
