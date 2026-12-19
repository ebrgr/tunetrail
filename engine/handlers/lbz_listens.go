package handlers

import (
	"fmt"
	"math/big"
	"net/http"
	"strings"

	"github.com/ebrgr/tunetrail/engine/middleware"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/listenbrainz"
	"github.com/ebrgr/tunetrail/internal/utils"
)

// lbzHistoryParams mirrors api_tools.py at f332f815, including first values and empty count.
func lbzHistoryParams(r *http.Request) (minTS, maxTS *int64, count int, err error) {
	q := r.URL.Query()
	for _, name := range []string{"max_ts", "min_ts"} {
		if values, ok := q[name]; ok {
			n, valid := new(big.Int).SetString(strings.TrimSpace(values[0]), 10)
			// Python datetime accepts years 1 through 9999, rather than arbitrary int64 epochs.
			if !valid || !n.IsInt64() || n.Int64() < -62135596800 || n.Int64() > 253402300799 {
				return nil, nil, 0, fmt.Errorf("Incorrect %s timestamp argument: %s", name, values[0])
			}
			v := n.Int64()
			if name == "min_ts" {
				minTS = &v
			} else {
				maxTS = &v
			}
		}
	}
	if minTS != nil && maxTS != nil && *maxTS <= *minTS {
		return nil, nil, 0, fmt.Errorf("max_ts should be greater than min_ts")
	}
	count = 25
	if raw := q.Get("count"); raw != "" {
		n, ok := new(big.Int).SetString(strings.TrimSpace(raw), 10)
		if !ok {
			return nil, nil, 0, fmt.Errorf("Invalid count argument: %s", raw)
		}
		if n.Sign() < 0 {
			return nil, nil, 0, fmt.Errorf("Number of items requested should be positive")
		}
		count = 1000
		if n.IsInt64() && n.Int64() < 1000 {
			count = int(n.Int64())
		}
	}
	return
}

// LbzListensHandler serializes stored catalog metadata using the upstream Listen.to_api envelope.
func LbzListensHandler(store db.ListenBrainzHistoryStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		minTS, maxTS, count, err := lbzHistoryParams(r)
		if err != nil {
			listenbrainz.WriteError(w, err.Error(), 400)
			return
		}
		page, err := store.ListenBrainzHistory(r.Context(), minTS, maxTS, count)
		if err != nil {
			listenbrainz.WriteError(w, "Cannot fetch user listens right now.", 503)
			return
		}
		user := middleware.ProfileFromContext(r.Context()).Slug
		for _, item := range page.Listens {
			// Use the submission adapter so optional values and duration normalization stay
			// identical; delete-listen matches through the same derivation (ISSUE-353).
			msid, err := listenbrainz.DeriveRecordingMSID(item["track_metadata"].(map[string]any))
			if err != nil {
				listenbrainz.WriteError(w, "Cannot fetch user listens right now.", 503)
				return
			}
			item["recording_msid"] = msid
			item["user_name"] = user
		}
		utils.WriteJSON(w, 200, map[string]any{"payload": map[string]any{"count": len(page.Listens), "listens": page.Listens, "user_id": user, "latest_listen_ts": page.Latest, "oldest_listen_ts": page.Oldest}})
	}
}
