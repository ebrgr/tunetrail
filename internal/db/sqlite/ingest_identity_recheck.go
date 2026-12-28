package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"reflect"
	"strings"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"modernc.org/sqlite"
	sqlitecodes "modernc.org/sqlite/lib"
)

// Keep the selection and the writer's eligibility check identical.
const ambiguousIdentityReceipt = `state='pending_identity' AND next_attempt_at IS NULL AND lease_owner IS NULL
	AND json_extract(stored_reason_codes,'$[0]')='ambiguous_occurrence'`

const identityRecheckBatchSize = 32
const identityRecheckInterval = 100 * time.Millisecond

type identityRecheckItem struct {
	receipt         claimedReceipt
	received, rowID int64
	snapshot        string
	instant         sql.NullInt64
}

// RecheckPendingIdentity makes one bounded pass over receipts that were present when it started.
// New work is checked between pages and each decision takes its own writer reservation.
func (s *Sqlite) RecheckPendingIdentity(ctx context.Context, mbzc mbz.MusicBrainzCaller) error {
	if err := s.settleWork(ctx, identityRecheckTopic); err != nil {
		return err
	}
	var lastRow int64
	if err := s.db.QueryRowContext(ctx, `SELECT coalesce(max(rowid),0) FROM ingest_events`).Scan(&lastRow); err != nil {
		return fmt.Errorf("bound pending identity scan: %w", err)
	}
	cursor := identityRecheckItem{received: math.MinInt64, rowID: math.MinInt64}
	tick := time.NewTicker(identityRecheckInterval)
	defer tick.Stop()
	var firstErr error
	for ctx.Err() == nil {
		now := s.ingestNow().Unix()
		var due bool
		if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(`+nextIngestReceipt+`)`, now, now).Scan(&due); err != nil {
			return fmt.Errorf("check new ingest work: %w", err)
		}
		if !due {
			batch, err := s.pendingIdentityBatch(ctx, cursor, lastRow)
			if err != nil {
				return err
			}
			for _, item := range batch {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if err := s.resolveIngestClaim(ctx, item.receipt, item.snapshot, item.instant, mbzc); err != nil && firstErr == nil {
					// One failed receipt must not prevent the rest of the pass.
					firstErr = fmt.Errorf("recheck pending identity: %w", err)
				}
				cursor = item
			}
			if len(batch) < identityRecheckBatchSize {
				return firstErr
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
	return ctx.Err()
}

// pendingIdentityBatch pages the existing active-queue index without reading accepted history.
func (s *Sqlite) pendingIdentityBatch(ctx context.Context, cursor identityRecheckItem, lastRow int64) ([]identityRecheckItem, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT receipt_id,profile_id,resolution_version,work_version,
		received_at,rowid,original_snapshot,source_type,coalesce(file_format,''),listened_at
		FROM ingest_events INDEXED BY idx_ingest_active_queue
		WHERE state NOT IN ('invalid','accepted','duplicate') AND `+ambiguousIdentityReceipt+`
		AND (received_at,rowid)>(?,?) AND rowid<=? ORDER BY received_at,rowid LIMIT ?`,
		cursor.received, cursor.rowID, lastRow, identityRecheckBatchSize)
	if err != nil {
		return nil, fmt.Errorf("read pending identity page: %w", err)
	}
	defer rows.Close()
	var batch []identityRecheckItem
	for rows.Next() {
		item := identityRecheckItem{receipt: claimedReceipt{recheck: true}}
		r := &item.receipt
		if err := rows.Scan(&r.id, &r.profile, &r.version, &r.work, &item.received, &item.rowID,
			&item.snapshot, &r.source, &r.format, &item.instant); err != nil {
			return nil, fmt.Errorf("read pending identity receipt: %w", err)
		}
		batch = append(batch, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("scan pending identity page: %w", err)
	}
	return batch, nil
}

// PendingIdentityWake is raised by catalog edits that can remove an ambiguity.
func (s *Sqlite) PendingIdentityWake() <-chan struct{} {
	if s.changes == nil {
		return nil
	}
	return s.changes.identityRecheck.wakes[0]
}

// affectsPendingIdentity filters routine catalog additions and image/length writes out of the
// recheck signal. Column positions are the stable SQLite catalog schema order.
func affectsPendingIdentity(c sqlite.SQLitePreUpdateData) bool {
	switch c.TableName {
	case "release_aliases", "track_aliases", "artist_aliases":
		if c.Op != sqlitecodes.SQLITE_INSERT {
			return true
		}
		var values [3]any // Entity ID, alias, source.
		if c.New(values[:]...) != nil {
			return true
		}
		source, _ := values[2].(string)
		return source != "Canonical" && !strings.HasPrefix(source, db.ImportedAliasPrefix)
	case "artist_tracks", "artist_releases", "occurrence_credits":
		return c.Op != sqlitecodes.SQLITE_INSERT
	case "releases", "artists", "recordings", "occurrences":
		if c.Op == sqlitecodes.SQLITE_DELETE {
			return true
		}
	default:
		return false
	}
	var old, next [8]any
	fields := 2 // ID and MusicBrainz ID on releases and artists.
	switch c.TableName {
	case "recordings":
		fields = 3 // Also compare the declaration status.
	case "occurrences":
		fields = 8 // Identity, release, position and the presented title.
	}
	if c.New(next[:fields]...) != nil {
		return true
	}
	if c.Op == sqlitecodes.SQLITE_INSERT {
		// A new recording or occurrence can carry identity evidence, but an ordinary
		// bridge insertion has no edition-track MBID yet.
		if c.TableName == "occurrences" {
			return next[4] != nil
		}
		return next[1] != nil
	}
	if c.Old(old[:fields]...) != nil {
		return true
	}
	if c.TableName == "occurrences" && old[5] == nil && old[6] == nil {
		// Filling in a new bridge's position alone is a routine ingestion write.
		old[5], old[6] = next[5], next[6]
	}
	return !reflect.DeepEqual(old[:fields], next[:fields])
}
