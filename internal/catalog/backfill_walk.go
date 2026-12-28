package catalog

import "context"

// startupBackfill visits at most startupBackfillLimit pending items, beginning at the pending item
// start and wrapping to the beginning of the list. Without a record of failed attempts, a fixed
// starting point would let permanent failures keep later items from ever being tried (ISSUE-307).
// cut reports that pending items were left out. A cancelled context ends the walk with its error, so
// a shutdown does not fail the remaining items one by one (#86).
func startupBackfill[T any](
	ctx context.Context,
	start int32,
	page func(from int32) ([]T, error),
	id func(T) int32,
	visit func(T),
) (attempted int, cut bool, err error) {
	// Pages hold IDs above from, so begin just before the chosen one.
	after := max(start-1, 0)
	from, wrapped := after, false
	for {
		items, err := page(from)
		if err != nil {
			return attempted, false, err
		}
		if len(items) == 0 {
			if wrapped || after == 0 {
				return attempted, false, nil
			}
			from, wrapped = 0, true
			continue
		}
		for _, item := range items {
			from = id(item)
			// The wrapped pass ends where the first one began.
			if wrapped && from > after {
				return attempted, false, nil
			}
			// Checked before the next item, so the cut is reported only when something is left out.
			if attempted >= startupBackfillLimit {
				return attempted, true, nil
			}
			if err := ctx.Err(); err != nil {
				return attempted, false, err
			}
			attempted++
			visit(item)
		}
	}
}
