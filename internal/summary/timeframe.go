package summary

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
)

type firstListenReader interface {
	GetFirstListenUnix(context.Context) (int64, error)
}

// resolveInterval freezes every query in one summary to identical endpoints and
// reads the first listen once for all-time queries. The day count comes from
// db.ResolveDayCount, which /stats shares so both endpoints stay in parity.
func resolveInterval(ctx context.Context, store firstListenReader, tf db.Timeframe, now time.Time) (db.Timeframe, int64, error) {
	var first int64
	hasFirst := false
	if tf.AllTime() {
		var err error
		first, err = store.GetFirstListenUnix(ctx)
		switch {
		case errors.Is(err, db.ErrNotFound):
		case err != nil:
			return tf, 0, fmt.Errorf("first listen: %w", err)
		default:
			hasFirst = true
		}
	}
	return db.ResolveDayCount(tf, now, first, hasFirst)
}
