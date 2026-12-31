package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"sync/atomic"
	"time"
)

// ISSUE-400: background workers used to poll their queues several times per second. The commit hook
// of the change tracker now wakes them, so every path that queues work is covered, including the
// SQL triggers that create enrichment jobs, cascades and future callers.

// workTopic identifies which background scan a commit can make ready.
type workTopic uint8

const (
	relayTopic workTopic = 1 << iota
	enrichmentTopic
	historyTopic
	identityRecheckTopic
	ingestTopic
)

// workTables maps each table that can make background work due to the topic that must look again.
var workTables = map[string]workTopic{
	"outbox": relayTopic, "relay_destinations": relayTopic,
	"enrichment_jobs": enrichmentTopic, "enrichment_providers": enrichmentTopic,
	"ingest_events": ingestTopic,
}

// workSignal counts the commits of one topic and wakes its waiting workers.
type workSignal struct {
	commits, settled atomic.Int64
	// Each consumer has its own channel, so one loop never takes the wake of another.
	wakes []chan struct{}
}

// newWorkSignal creates one buffered channel per consumer: a wake raised while it works is kept.
func newWorkSignal(consumers int) *workSignal {
	w := &workSignal{}
	for range consumers {
		w.wakes = append(w.wakes, make(chan struct{}, 1))
	}
	return w
}

// raise never blocks: a full channel already guarantees another look at the queue.
func (w *workSignal) raise() {
	w.commits.Add(1)
	for _, wake := range w.wakes {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
}

var errSettled = errors.New("commits settled")

// settleWork makes the commits that raised a wake visible to the next read. The commit hook runs just
// before its commit is visible, so a worker could otherwise look too early and sleep past the new
// work. Being granted the writer lock proves those commits ended. An idle look skips the lock, and so
// does a store opened without a change tracker, which raises no wakes.
func (s *Sqlite) settleWork(ctx context.Context, topic workTopic) error {
	if s.changes == nil {
		return nil
	}
	w := s.changes.relay
	if topic == enrichmentTopic {
		w = s.changes.enrichment
	} else if topic == historyTopic {
		w = s.changes.history.signal
	} else if topic == identityRecheckTopic {
		w = s.changes.identityRecheck
	} else if topic == ingestTopic {
		// A consumed receipt wake still needs its commit to become visible.
		w = s.changes.ingest
	}
	commits := w.commits.Load()
	if commits == w.settled.Load() {
		return nil
	}
	// The sentinel rolls the empty transaction back, so it raises no commit of its own.
	if err := s.withIngestWriter(ctx, func(*sql.Conn) error { return errSettled }); !errors.Is(err, errSettled) {
		return err
	}
	w.settled.Store(commits)
	return nil
}

// RelayWake receives after a commit that may have made relay work due. The workers share it: a claim
// is itself such a commit, so each busy worker wakes the next one for the remaining destinations.
func (s *Sqlite) RelayWake() <-chan struct{} {
	if s.changes == nil {
		return nil // Without a tracker the workers rely on their timers.
	}
	return s.changes.relay.wakes[0]
}

// IngestWake receives when a receipt transaction commits. An untracked store uses timers.
func (s *Sqlite) IngestWake() <-chan struct{} {
	if s.changes == nil {
		return nil
	}
	return s.changes.ingest.wakes[0]
}

// EnrichmentWake receives after a commit that may have made enrichment work due. New listens and the
// listening history are separate workers and each has its own channel.
func (s *Sqlite) EnrichmentWake(historical bool) <-chan struct{} {
	if s.changes == nil {
		return nil
	}
	if historical {
		return s.changes.history.signal.wakes[0]
	}
	return s.changes.enrichment.wakes[0]
}

// NextRelayWork returns when the earliest relay item can be claimed, or zero when nothing is waiting
// for a time. It mirrors relayCandidate and reads the outbox only for destinations that may send.
func (s *Sqlite) NextRelayWork(ctx context.Context) (time.Time, error) {
	if err := s.settleWork(ctx, relayTopic); err != nil {
		return time.Time{}, err
	}
	// A pause without a deadline waits for the user, whose change raises a wake.
	rows, err := s.db.QueryContext(ctx, `SELECT profile_id,generation,open_count<100000,
		max(coalesce(lease_until,0),iif(pause_class IS NULL,0,paused_until)) FROM relay_destinations
		WHERE url<>'' AND token<>'' AND (pause_class IS NULL OR paused_until IS NOT NULL)`)
	if err != nil {
		return time.Time{}, err
	}
	defer rows.Close()
	type destination struct {
		profile              int32
		generation, sendable int64
		room                 bool
	}
	var destinations []destination
	for rows.Next() {
		var d destination
		if err := rows.Scan(&d.profile, &d.generation, &d.room, &d.sendable); err != nil {
			return time.Time{}, err
		}
		destinations = append(destinations, d)
	}
	if err := rows.Err(); err != nil {
		return time.Time{}, err
	}
	var next time.Time
	for _, d := range destinations {
		var due sql.NullInt64
		if err := s.db.QueryRowContext(ctx, `SELECT min(next_attempt_at) FROM outbox WHERE profile_id=? AND destination_id='relay:'||?
			AND relay_generation=? AND `+relayDue, d.profile, d.profile, d.generation).Scan(&due); err != nil {
			return time.Time{}, err
		}
		if d.room {
			// Items refused by a full queue return as soon as the destination can send.
			var refused bool
			if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM outbox WHERE profile_id=? AND destination_id='relay:'||?
				AND relay_generation=? AND `+relayCapacity+`)`, d.profile, d.profile, d.generation).Scan(&refused); err != nil {
				return time.Time{}, err
			}
			if refused {
				due = sql.NullInt64{Valid: true}
			}
		}
		if !due.Valid {
			continue
		}
		if at := time.Unix(max(due.Int64, d.sendable), 0); next.IsZero() || at.Before(next) {
			next = at
		}
	}
	return next, nil
}

// NextEnrichmentWork returns the earliest lease expiry or retry due after the given time, or zero.
// Callers pass the start of a claim that found nothing: work due before it belongs to the other
// worker or cannot be claimed. The retry rules mirror claimEnrichment.
func (s *Sqlite) NextEnrichmentWork(ctx context.Context, after time.Time) (time.Time, error) {
	// ISSUE-402: during a pause no retry can be claimed, and new work raises its own wake.
	if pause := s.retryPause(); pause.After(time.Now()) {
		return pause, nil
	}
	var due sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT min(due) FROM (
		SELECT min(lease_until) AS due FROM enrichment_jobs WHERE state='working' AND lease_until>?1
		UNION ALL SELECT min(lease_until) FROM enrichment_jobs WHERE state='found' AND lease='metadata-retry' AND attempts<6 AND lease_until>?1
		UNION ALL SELECT min(at) FROM (SELECT max(r.finished_at+`+enrichmentRetryDelay+`,coalesce(j.lease_until,0)) AS at
			FROM enrichment_provider_runs r JOIN enrichment_jobs j USING(receipt_id)
			WHERE r.state='failed' AND j.state IN ('failed','found') AND j.attempts<6) WHERE at>?1)`, after.Unix()).Scan(&due)
	if err != nil || !due.Valid {
		return time.Time{}, err
	}
	return time.Unix(due.Int64, 0), nil
}
