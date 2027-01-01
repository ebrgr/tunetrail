package handlers

import (
	"net/http"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/webquery"
)

// forced is the time zone of the server, or nil to use the zone of the request (#162).
func OptsFromRequest(r *http.Request, forced *time.Location) db.GetItemsOpts {
	return webquery.OptsFromRequest(r, forced)
}

func TimeframeFromRequest(r *http.Request, forced *time.Location) db.Timeframe {
	return webquery.TimeframeFromRequest(r, forced)
}
