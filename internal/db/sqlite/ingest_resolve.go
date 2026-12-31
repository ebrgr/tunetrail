package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/google/uuid"
)

const (
	activeRuleVersion       = "active-v1"
	ingestLease             = 120 * time.Second
	ingestRetryWriteTimeout = 5 * time.Second
	ingestAttemptTimeout    = ingestLease - 20*time.Second
	occurrenceProofTimeout  = 20 * time.Second
)

type claimedReceipt struct {
	ignoredMBIDConflicts              int
	ignoredAliasConflicts             int
	id, lease, client, source, format string
	profile                           int32
	version, work, unix, attempts     int64
	snapshot                          ingest.Snapshot
	// received is set when a recorded normalization makes snapshot differ from what arrived (ISSUE-193).
	received *ingest.Snapshot
	// caseFolded marks a receipt joined to existing spellings by the casefold-v1 rule (ISSUE-136).
	caseFolded bool
	// recheck fences a decided receipt to an existing release.
	recheck bool
}

// ResolveNextIngest claims one open receipt independently of the admission flags.
func (s *Sqlite) ResolveNextIngest(ctx context.Context, mbzc mbz.MusicBrainzCaller) (bool, error) {
	// Keep the resolution deadline shorter than the claim lease.
	return s.resolveNextIngest(ctx, mbzc, ingestAttemptTimeout)
}

// resolveNextIngest keeps the resolution deadline separate from retry persistence.
func (s *Sqlite) resolveNextIngest(ctx context.Context, mbzc mbz.MusicBrainzCaller, timeout time.Duration) (bool, error) {
	receipt, snapshot, instant, err := s.claimNextIngest(ctx)
	if err != nil || receipt.id == "" {
		return false, err
	}
	// A parked receipt counts as progress but has no lease to resolve.
	if receipt.lease == "" {
		return true, nil
	}
	attemptCtx, cancel := context.WithTimeout(ctx, timeout)
	err = s.resolveIngestClaim(attemptCtx, receipt, snapshot, instant, mbzc)
	cancel()
	if err == nil {
		return true, nil
	}
	// A canceled worker leaves the lease for recovery without consuming a retry.
	if ctx.Err() != nil {
		return true, err
	}
	retryCtx, cancelRetry := context.WithTimeout(ctx, ingestRetryWriteTimeout)
	defer cancelRetry()
	return true, s.retryIngest(retryCtx, receipt, err)
}

// resolveIngestClaim uses the attempt context through the decision commit.
// An unknown receipt time rejects a new receipt (ISSUE-204); a recheck preserves its old decision.
func (s *Sqlite) resolveIngestClaim(ctx context.Context, receipt claimedReceipt, snapshot string, instant sql.NullInt64, mbzc mbz.MusicBrainzCaller) error {
	if !instant.Valid {
		if receipt.recheck {
			return nil
		}
		return s.rejectIngest(ctx, receipt, "invalid_listened_at")
	}
	receipt.unix = instant.Int64
	// Decode as an object so a JSON null is rejected as well as syntax and type errors.
	var decoded *ingest.Snapshot
	if err := json.Unmarshal([]byte(snapshot), &decoded); err != nil || decoded == nil {
		if receipt.recheck {
			return nil
		}
		return s.rejectIngest(ctx, receipt, "invalid_snapshot")
	}
	receipt.snapshot = *decoded
	receipt.client = receipt.snapshot.Client
	receipt.snapshot = comparableSnapshot(receipt.snapshot)
	if receipt.source == ingest.ShadowSourceFile {
		// File declarations can bind catalog IDs without promoting them to verified proof.
		release := uuidFromSnapshot(receipt.snapshot.ReleaseMBID, receipt.snapshot.MappedReleaseMBID)
		// Keep the source adapter's strict ambiguity policy after durable admission.
		proof := occurrenceProof{fileDeclared: true, strictReconciliation: receipt.snapshot.Reconciliation}
		if release != uuid.Nil {
			proof.release = release.String()
		}
		return s.finishOccurrence(ctx, receipt, proof)
	}
	// The catalog and the duplicate check read the result recorded at admission (ISSUE-193).
	correction, err := recordedNormalization(ctx, s.db, receipt.id)
	if err != nil {
		return err
	}
	if correction != nil {
		received := receipt.snapshot
		receipt.received, receipt.snapshot = &received, correction.Apply(received)
	}
	// Finish remote verification well before the 120-second claim expires.
	proofCtx, cancel := context.WithTimeout(ctx, occurrenceProofTimeout)
	proof := verifyReceipt(proofCtx, receipt, mbzc, &s.occurrenceProofCache)
	err = proofCtx.Err()
	cancel()
	if err != nil {
		return err
	}
	return s.finishOccurrence(ctx, receipt, proof)
}

// comparableSnapshot normalizes comparisons without changing the persisted observations. Receipts and
// playing-now notices share it (#152).
func comparableSnapshot(snapshot ingest.Snapshot) ingest.Snapshot {
	if strings.TrimSpace(snapshot.Release) == "" {
		snapshot.Release = ""
	}
	if track, err := uuid.Parse(snapshot.TrackMBID); err == nil && track != uuid.Nil {
		snapshot.TrackMBID = track.String()
	}
	return snapshot
}

// Both the FIFO claim and deadline lookup use the partial index over open, unparked receipts.
const ingestResolverQueue = `FROM ingest_events INDEXED BY idx_ingest_resolver_queue
	WHERE parked_at IS NULL AND state IN ('received','retryable')`

// nextIngestReceipt keeps new and retryable work ahead of pending-identity scans.
const nextIngestReceipt = `SELECT receipt_id ` + ingestResolverQueue + `
	AND coalesce(next_attempt_at,0)<=? AND coalesce(lease_until,0)<=? ORDER BY received_at,receipt_id LIMIT 1`

const nextIngestDeadline = `SELECT min(max(coalesce(next_attempt_at,0),coalesce(lease_until,0))) ` + ingestResolverQueue

// NextIngestWork returns when both the retry delay and lease have elapsed for the earliest
// eligible receipt, or zero when the queue is empty. A due receipt returns a time in the past.
func (s *Sqlite) NextIngestWork(ctx context.Context) (time.Time, error) {
	if err := s.settleWork(ctx, ingestTopic); err != nil {
		return time.Time{}, err
	}
	var due sql.NullInt64
	err := s.db.QueryRowContext(ctx, nextIngestDeadline).Scan(&due)
	if err != nil || !due.Valid {
		return time.Time{}, err
	}
	return time.Unix(due.Int64, 0), nil
}

// claimNextIngest reads a due receipt and atomically reserves its lease.
// The receipt time is returned only when stored as an integer, so damaged values are
// rejected by the resolver instead of failing the claim. Due states are open by definition (ISSUE-204).
func (s *Sqlite) claimNextIngest(ctx context.Context) (claimedReceipt, string, sql.NullInt64, error) {
	clock := s.ingestNow()
	now := clock.Unix()
	var receipt claimedReceipt
	var snapshot string
	var instant sql.NullInt64
	// Preserve FIFO among due receipts without scanning parked rows or taking an idle writer lock.
	var next string
	err := s.db.QueryRowContext(ctx, nextIngestReceipt, now, now).Scan(&next)
	if errors.Is(err, sql.ErrNoRows) {
		return claimedReceipt{}, "", sql.NullInt64{}, nil
	}
	if err != nil {
		return claimedReceipt{}, "", sql.NullInt64{}, err
	}
	// Decide under the update's writer lock. A due receipt at the cap parks without issuing another claim.
	err = s.db.QueryRowContext(ctx, `WITH candidate AS MATERIALIZED (
		SELECT receipt_id, attempt_count-claim_attempt_base>=? AS exhausted FROM ingest_events
		WHERE receipt_id=? AND parked_at IS NULL
		AND state IN ('received','retryable') AND coalesce(next_attempt_at,0)<=? AND coalesce(lease_until,0)<=?
	)
	UPDATE ingest_events SET
		lease_owner=CASE WHEN exhausted THEN NULL ELSE ? END,
		lease_until=CASE WHEN exhausted THEN NULL ELSE ? END,
		work_version=work_version+1,
		attempt_count=attempt_count+NOT exhausted,
		retry_attempt_base=retry_attempt_base+
			CASE WHEN NOT exhausted AND lease_until IS NOT NULL AND attempt_count>retry_attempt_base THEN 1 ELSE 0 END,
		state=CASE WHEN exhausted THEN 'retryable' ELSE state END,
		next_attempt_at=CASE WHEN exhausted THEN NULL ELSE next_attempt_at END,
		parked_at=CASE WHEN exhausted THEN ? END,
		park_reason=CASE WHEN exhausted THEN ? END
	FROM candidate WHERE ingest_events.receipt_id=candidate.receipt_id
	RETURNING receipt_id,profile_id,resolution_version,work_version,
		CASE WHEN typeof(listened_at)='integer' THEN listened_at END,original_snapshot,source_type,
		coalesce(file_format,''),attempt_count-retry_attempt_base,coalesce(lease_owner,'')`,
		maxIngestClaims, next, now, now, uuid.NewString(), now+int64(ingestLease/time.Second), now, ingestLeaseExhausted).
		Scan(&receipt.id, &receipt.profile, &receipt.version, &receipt.work, &instant, &snapshot, &receipt.source,
			&receipt.format, &receipt.attempts, &receipt.lease)
	if errors.Is(err, sql.ErrNoRows) {
		return claimedReceipt{}, "", sql.NullInt64{}, nil
	}
	if err != nil {
		return claimedReceipt{}, "", sql.NullInt64{}, err
	}
	if receipt.lease == "" {
		s.warnParkedIngest(ctx, ingestAlertKey{profile: receipt.profile, reason: ingestLeaseExhausted}, clock)
	}
	return receipt, snapshot, instant, nil
}

// uuidFromSnapshot uses the first valid identifier, with declared values first.
func uuidFromSnapshot(values ...string) uuid.UUID {
	for _, raw := range values {
		if id, err := uuid.Parse(raw); err == nil {
			return id
		}
	}
	return uuid.Nil
}

// withIngestWriter takes the SQLite writer lock before any transactional reads.
func (s *Sqlite) withIngestWriter(ctx context.Context, write func(*sql.Conn) error) error {
	tx, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer tx.Close()
	if _, err := tx.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			if _, err := tx.ExecContext(context.WithoutCancel(ctx), "ROLLBACK"); err != nil && !isAlreadyRolledBack(err) {
				_ = tx.Raw(func(any) error { return driver.ErrBadConn })
			}
		}
	}()
	if err := write(tx); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "COMMIT"); err != nil {
		return &ingest.ErrUnavailable{Cause: err}
	}
	committed = true
	return nil
}
