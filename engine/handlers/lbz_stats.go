package handlers

import (
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"strings"
	"time"

	"github.com/ebrgr/tunetrail/engine/middleware"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/listenbrainz"
	"github.com/ebrgr/tunetrail/internal/utils"
)

// lbzTimeframe uses upstream calendar periods, not the web dashboard's rolling windows.
// SQL BETWEEN is inclusive, so the exclusive next-period boundary loses one second.
func lbzTimeframe(value string, now time.Time) (db.Timeframe, error) {
	now = now.UTC()
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	year := time.Date(now.Year(), 1, 1, 0, 0, 0, 0, time.UTC)
	monday := day.AddDate(0, 0, -(int(day.Weekday())+6)%7)
	var from, to time.Time
	switch value {
	case "all_time":
		return db.Timeframe{From: time.Date(2002, 1, 1, 0, 0, 0, 0, time.UTC), To: now, Resolved: true}, nil
	case "this_week":
		from, to = monday, monday.AddDate(0, 0, 7)
	case "week":
		from, to = monday.AddDate(0, 0, -7), monday
	case "this_month":
		from, to = month, month.AddDate(0, 1, 0)
	case "month":
		from, to = month.AddDate(0, -1, 0), month
	case "this_year":
		from, to = year, year.AddDate(1, 0, 0)
	case "year":
		from, to = year.AddDate(-1, 0, 0), year
	case "quarter":
		to = time.Date(now.Year(), time.Month((int(now.Month())-1)/3*3+1), 1, 0, 0, 0, 0, time.UTC)
		from = to.AddDate(0, -3, 0)
	case "half_yearly":
		to = time.Date(now.Year(), time.Month((int(now.Month())-1)/6*6+1), 1, 0, 0, 0, 0, time.UTC)
		from = to.AddDate(0, -6, 0)
	default:
		return db.Timeframe{}, fmt.Errorf("invalid range")
	}
	return db.Timeframe{From: from, To: to.Add(-time.Second), Resolved: true}, nil
}

// lbzInteger follows Python int parsing and saturates huge positive values before SQL pagination.
// Flask takes the first repeated argument; values above the requested cap are clamped.
func lbzInteger(r *http.Request, name string, fallback int64, cap int64) (int64, error) {
	values, present := r.URL.Query()[name]
	if !present {
		return fallback, nil
	}
	n, ok := new(big.Int).SetString(strings.TrimSpace(values[0]), 10)
	if !ok || n.Sign() < 0 {
		return 0, fmt.Errorf("'%s' should be a non-negative integer", name)
	}
	if !n.IsInt64() || n.Int64() > cap {
		return cap, nil
	}
	return n.Int64(), nil
}

// LbzListenCountHandler counts dated history in the resolved profile, without touching web totals.
func LbzListenCountHandler(store db.ListenBrainzStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		n, err := store.ListenBrainzListenCount(r.Context())
		if err != nil {
			listenbrainz.WriteError(w, "Cannot fetch user listen count right now.", 503)
			return
		}
		utils.WriteJSON(w, 200, map[string]any{"payload": map[string]any{"count": n}})
	}
}

// LbzStatsHandler calculates a local snapshot before emitting upstream pagination and bounds.
func LbzStatsHandler(store db.ListenBrainzStore, entity string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		value := "all_time"
		if values, ok := r.URL.Query()["range"]; ok {
			value = values[0]
		}
		tf, err := lbzTimeframe(value, time.Now().UTC())
		if err != nil {
			listenbrainz.WriteError(w, "Invalid range: "+value, 400)
			return
		}
		count, err := lbzInteger(r, "count", 25, 1000)
		if err != nil {
			listenbrainz.WriteError(w, err.Error(), 400)
			return
		}
		// SQLite offsets are signed int64; retain the original integer in the JSON response.
		offset, err := lbzInteger(r, "offset", 0, 1<<63-1)
		if err != nil {
			listenbrainz.WriteError(w, err.Error(), 400)
			return
		}
		var reportedOffset any = offset
		if raw := r.URL.Query().Get("offset"); raw != "" {
			if n, ok := new(big.Int).SetString(strings.TrimSpace(raw), 10); ok && !n.IsInt64() {
				reportedOffset = json.Number(n.String())
			}
		}

		snapshot, err := store.ListenBrainzStatistics(r.Context(), entity, tf, int(count), offset)
		if err != nil {
			listenbrainz.WriteError(w, "failed to read statistics", 503)
			return
		}
		if snapshot.Total == 0 {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		// Release rankings use the upstream release total key.
		totalKey := "total_artist_count"
		if entity == "releases" {
			totalKey = "total_release_count"
		}
		if entity == "recordings" {
			totalKey = "total_recording_count"
		}
		// The SQL range is inclusive; upstream snapshot to_ts is the exclusive boundary.
		to := tf.To.Unix() + 1
		if value == "all_time" {
			to = tf.To.Unix()
		}
		utils.WriteJSON(w, 200, map[string]any{"payload": map[string]any{entity: snapshot.Items, "count": len(snapshot.Items), totalKey: snapshot.Total, "offset": reportedOffset, "range": value, "from_ts": tf.From.Unix(), "to_ts": to, "last_updated": snapshot.LastUpdated, "source": "sqlite", "user_id": middleware.ProfileFromContext(r.Context()).Slug}})
	}
}
