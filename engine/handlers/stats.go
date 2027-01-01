package handlers

import (
	"net/http"
	"time"

	"github.com/ebrgr/tunetrail/internal/listenbrainz"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/utils"
)

type StatsResponse = listening.Stats
type statsStore = listening.StatsStore

// StatsHandler preserves the legacy response for profile-scoped UI reads.
// forced is the time zone of the server, or nil (#162).
func StatsHandler(store statsStore, forced *time.Location) http.HandlerFunc {
	return statsHandler(store, forced, utils.WriteError)
}

// DashboardStatsHandler adds protocol errors without changing the statistics body or status.
func DashboardStatsHandler(store statsStore, forced *time.Location) http.HandlerFunc {
	return statsHandler(store, forced, listenbrainz.WriteError)
}

// statsHandler uses the same reader for both transports.
func statsHandler(store statsStore, forced *time.Location, writeError func(http.ResponseWriter, string, int)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		v, err := listening.ReadStats(r.Context(), store, TimeframeFromRequest(r, forced))
		if err != nil {
			logger.FromContext(r.Context()).Err(err).Msg("statistics read failed")
			writeError(w, "failed to get statistics", 500)
			return
		}
		utils.WriteJSON(w, 200, v)
	}
}
