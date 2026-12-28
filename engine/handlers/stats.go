package handlers

import (
	"net/http"

	"github.com/ebrgr/tunetrail/internal/listenbrainz"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/utils"
)

type StatsResponse = listening.Stats
type statsStore = listening.StatsStore

// StatsHandler preserves the legacy response for profile-scoped UI reads.
func StatsHandler(store statsStore) http.HandlerFunc {
	return statsHandler(store, utils.WriteError)
}

// DashboardStatsHandler adds protocol errors without changing the statistics body or status.
func DashboardStatsHandler(store statsStore) http.HandlerFunc {
	return statsHandler(store, listenbrainz.WriteError)
}

// statsHandler uses the same reader for both transports.
func statsHandler(store statsStore, writeError func(http.ResponseWriter, string, int)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		v, err := listening.ReadStats(r.Context(), store, TimeframeFromRequest(r))
		if err != nil {
			logger.FromContext(r.Context()).Err(err).Msg("statistics read failed")
			writeError(w, "failed to get statistics", 500)
			return
		}
		utils.WriteJSON(w, 200, v)
	}
}
