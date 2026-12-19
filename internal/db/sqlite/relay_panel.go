package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	relaypolicy "github.com/ebrgr/tunetrail/internal/relay/policy"
)

// RelayStatus reads the relay state of one profile without its credential, DNS or network (ISSUE-268).
func (s *Sqlite) RelayStatus(ctx context.Context, profile int32) (relaypolicy.Status, error) {
	var status relaypolicy.Status
	var endpoint, reason string
	err := s.db.QueryRowContext(ctx, `SELECT url,coalesce(pause_class,''),awaiting_approval=0,
		awaiting_approval=0 AND pause_class IS NOT NULL AND (paused_until IS NULL OR paused_until>unixepoch())
		FROM relay_destinations WHERE profile_id=? AND url<>'' AND token<>''`, profile).
		Scan(&endpoint, &reason, &status.Enabled, &status.Paused)
	if errors.Is(err, sql.ErrNoRows) {
		return relaypolicy.Status{}, nil
	}
	if err != nil {
		return relaypolicy.Status{}, err
	}
	// A pause is stored as its class, optionally followed by the diagnostic code and address category.
	parts := strings.SplitN(reason, ":", 3)
	code, category := parts[0], ""
	if len(parts) > 1 {
		code = parts[1]
	}
	if len(parts) > 2 {
		category = parts[2]
	}
	status.Configured = true
	status.Diagnostic = relaypolicy.Describe(endpoint, code, category)
	return status, nil
}
