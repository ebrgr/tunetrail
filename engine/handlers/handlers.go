package handlers

import (
	"net/http"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/webquery"
)

func OptsFromRequest(r *http.Request) db.GetItemsOpts   { return webquery.OptsFromRequest(r) }
func TimeframeFromRequest(r *http.Request) db.Timeframe { return webquery.TimeframeFromRequest(r) }
