package handlers

import (
	"net/http"
	"time"

	"github.com/ebrgr/tunetrail/internal/webquery"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/utils"
)

// GetListensHandler lists the history; forced is the time zone of the server, or nil (#162).
func GetListensHandler(store db.ListenStore, forced *time.Location) func(w http.ResponseWriter, r *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		l := logger.FromContext(ctx)

		l.Debug().Msg("GetListensHandler: Received request to retrieve listens")

		opts := OptsFromRequest(r, forced)
		opts.Timeframe = webquery.ResolveTimeframe(opts.Timeframe)
		l.Debug().Msgf("GetListensHandler: Retrieving listens with options: %+v", opts)

		listens, err := store.GetListensPaginated(ctx, opts)
		if err != nil {
			l.Err(err).Msg("GetListensHandler: Failed to retrieve listens")
			utils.WriteError(w, "failed to get listens: "+err.Error(), http.StatusBadRequest)
			return
		}

		l.Debug().Msg("GetListensHandler: Successfully retrieved listens")
		writePage(w, opts.Timeframe, listens)
	}
}
