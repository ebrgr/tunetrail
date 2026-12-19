package handlers

import (
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/webquery"
	"net/http"
)

func OptsFromRequest(r *http.Request) db.GetItemsOpts   { return webquery.OptsFromRequest(r) }
func TimeframeFromRequest(r *http.Request) db.Timeframe { return webquery.TimeframeFromRequest(r) }
