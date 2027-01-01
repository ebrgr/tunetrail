package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ebrgr/tunetrail/internal/dedup"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/google/uuid"
	sqlitedriver "modernc.org/sqlite"
	sqlitecodes "modernc.org/sqlite/lib"
)

// storedReceiptTime keeps the receipt instant in whole seconds; original_time holds the source text.
// An instant outside four-digit years stays unknown, and the resolver rejects it.
func storedReceiptTime(at time.Time) sql.NullInt64 {
	year := at.UTC().Year()
	return sql.NullInt64{Int64: at.Unix(), Valid: year >= 0 && year <= 9999}
}

// openReceiptScope selects receipts without a final decision.
const openReceiptScope = "state NOT IN ('invalid','accepted','duplicate')"

type preparedReceipt struct {
	ingest.Item
	snapshot, digest, v4Digest, v3Digest, v2Digest, legacyDigest string
}

// AdmitOccurrence stores the entire occurrence batch before returning its acknowledgement.
func (s *Sqlite) AdmitOccurrence(ctx context.Context, batch ingest.Batch) ([]ingest.Result, error) {
	source := receiptSourcePrefix(batch.Source) + fmt.Sprint(batch.ProfileID)
	batchID := uuid.NewString()
	prepared := make([]preparedReceipt, len(batch.Items))
	digests := make([]string, len(batch.Items))
	v4Digests := make([]string, len(batch.Items))
	v3Digests := make([]string, len(batch.Items))
	v2Digests := make([]string, len(batch.Items))
	legacyDigests := make([]string, len(batch.Items))
	for n, item := range batch.Items {
		// The server-owned adapter flag survives the gap between admission and resolution.
		if batch.Reconcile {
			item.Snapshot.Reconciliation = true
		}
		snapshot, digest := item.Encode()
		digestItem := item
		if batch.FileDigest != "" && item.Snapshot.MBIDSource == batch.FileFormat {
			// The admission clock is evidence, not a change to file contents.
			digestItem.Snapshot.MBIDDeclaredAt = ""
			_, digest = digestItem.Encode()
		}
		prepared[n] = preparedReceipt{Item: item, snapshot: string(snapshot), digest: digest,
			v4Digest: digestItem.DigestV4(), v3Digest: digestItem.DigestV3(), v2Digest: digestItem.DigestV2(batch.Source, batch.FileFormat), legacyDigest: item.LegacyDigest(batch.Source, batch.FileFormat)}
		digests[n] = digest
		v4Digests[n] = prepared[n].v4Digest
		v3Digests[n] = prepared[n].v3Digest
		v2Digests[n] = prepared[n].v2Digest
		legacyDigests[n] = prepared[n].legacyDigest
	}
	var batchDigest, v4BatchDigest, v3BatchDigest, v2BatchDigest, legacyBatchDigest string
	if batch.ClientKey != "" {
		data, _ := json.Marshal(digests)
		batchDigest = ingest.Digest(data)
		v4, _ := json.Marshal(v4Digests)
		v4BatchDigest = ingest.Digest(v4)
		v3, _ := json.Marshal(v3Digests)
		v3BatchDigest = ingest.Digest(v3)
		v2, _ := json.Marshal(v2Digests)
		v2BatchDigest = ingest.Digest(v2)
		legacy, _ := json.Marshal(legacyDigests)
		legacyBatchDigest = ingest.Digest(legacy)
	}
	var results []ingest.Result
	// Every receipt is eligible for durable relay delivery, so admission reads no policy (ISSUE-203).
	err := s.withIngestWriter(ctx, func(tx *sql.Conn) error {
		if len(prepared) == 0 {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO integrations (id, profile_id, source_type, created_at)
			VALUES (?, ?, ?, ?) ON CONFLICT(id) DO NOTHING`, source, batch.ProfileID, batch.Source, batch.ReceivedAt.Unix()); err != nil {
			return err
		}
		var previousBatchDigest, previousBatchVersion string
		if batch.ClientKey != "" {
			err := tx.QueryRowContext(ctx, `SELECT batch_digest,digest_version FROM ingest_events
				WHERE profile_id=? AND source_instance_id=? AND operation=? AND client_idempotency_key=?
				ORDER BY item_ordinal LIMIT 1`, batch.ProfileID, source, batch.Operation, batch.ClientKey).Scan(&previousBatchDigest, &previousBatchVersion)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		comparableBatchDigest := batchDigest
		switch previousBatchVersion {
		case ingest.LegacyDigestVersion:
			comparableBatchDigest = legacyBatchDigest
		case ingest.DigestVersionV4:
			comparableBatchDigest = v4BatchDigest
		case ingest.DigestVersionV3:
			comparableBatchDigest = v3BatchDigest
		case ingest.DigestVersionV2:
			comparableBatchDigest = v2BatchDigest
		}
		batchConflict := previousBatchDigest != "" && previousBatchDigest != comparableBatchDigest
		// Only listens sent by players are corrected, by the rules active when they arrive (ISSUE-193).
		// The rules are server-wide since ISSUE-270, so every profile reads the same list.
		var rules []ingest.Rule
		if fromPlayer(batch.Source, batch.FileFormat) {
			var err error
			rules, err = metadataRules(ctx, tx, " AND active=1")
			if err != nil {
				return err
			}
		}
		// Reconciliation never trusts a stale browser preview across concurrent admissions.
		used := map[string]bool{}
		for _, item := range prepared {
			if batch.Reconcile {
				previous, err := findKey(ctx, tx, batch, item.Item, source)
				if err != nil {
					return err
				}
				if previous == nil {
					decision, err := reconciliationDecision(ctx, tx, batch.ProfileID, item.Item, batch.FileDigest, used, nil)
					if err != nil {
						return err
					}
					if decision != "new" {
						results = append(results, ingest.Result{Decision: decision, Replay: decision == "existing", Pending: decision == "ambiguous"})
						continue
					}
				}
			}
			result, err := receiveActiveItem(ctx, tx, batch, item, rules, source, batchID, batchDigest,
				v4BatchDigest, v3BatchDigest, v2BatchDigest, legacyBatchDigest, batchConflict)
			if err != nil {
				return err
			}
			results = append(results, result)
		}
		return nil
	})
	if err != nil {
		return nil, ingestStorageError(err)
	}
	return results, nil
}

// ingestStorageError maps storage failures to a retryable HTTP acknowledgement.
func ingestStorageError(err error) error {
	if storage, ok := errors.AsType[*sqlitedriver.Error](err); ok {
		switch storage.Code() & 255 {
		case sqlitecodes.SQLITE_FULL, sqlitecodes.SQLITE_IOERR, sqlitecodes.SQLITE_READONLY, sqlitecodes.SQLITE_CANTOPEN,
			sqlitecodes.SQLITE_CORRUPT, sqlitecodes.SQLITE_NOTADB, sqlitecodes.SQLITE_BUSY, sqlitecodes.SQLITE_LOCKED:
			return &ingest.ErrUnavailable{Cause: err}
		}
	}
	return err
}

// isOccurrenceGuard recognizes controlled SQLite trigger errors without matching other SQL failures.
func isOccurrenceGuard(err error, message string) bool {
	return matchesSQLiteError(err, sqlitecodes.SQLITE_CONSTRAINT_TRIGGER, message)
}

// matchesSQLiteError recognizes the named constraint without classifying unrelated failures.
func matchesSQLiteError(err error, code int, message string) bool {
	var sqliteErr *sqlitedriver.Error
	return errors.As(err, &sqliteErr) && sqliteErr.Code() == code && strings.Contains(sqliteErr.Error(), message)
}

// isAlreadyRolledBack recognizes automatic SQLite rollback after a storage error.
func isAlreadyRolledBack(err error) bool {
	var sqliteErr *sqlitedriver.Error
	return errors.As(err, &sqliteErr) && sqliteErr.Code() == sqlitecodes.SQLITE_ERROR &&
		strings.Contains(sqliteErr.Error(), "no transaction is active")
}

const receiptColumns = `receipt_id, source_instance_id, coalesce(external_namespace,''), coalesce(external_event_id,''),
	snapshot_digest, coalesce(batch_digest,''), time_precision, listened_at, original_snapshot, state, digest_version`

// scanReceipt reads the stored receipt and its verdict. Its time has whole seconds (ISSUE-204).
func scanReceipt(row interface{ Scan(...any) error }) (r dedup.Receipt, err error) {
	var instant sql.NullInt64
	var snapshot string
	fields := []any{&r.ID, &r.Source, &r.Namespace, &r.ExternalID, &r.Digest, &r.BatchDigest, &r.Precision, &instant, &snapshot, &r.State, &r.DigestVersion, &r.Decision}
	if err = row.Scan(fields...); err != nil {
		return r, err
	}
	if instant.Valid {
		r.Time = time.Unix(instant.Int64, 0).UTC()
	}
	return r, json.Unmarshal([]byte(snapshot), &r.Snapshot)
}

var errReceiptKeyConflict = errors.New("receipt keys resolve to different items")

// findKey checks each applicable unique index under the same writer transaction.
func findKey(ctx context.Context, tx *sql.Conn, b ingest.Batch, i ingest.Item, source string) (*dedup.Receipt, error) {
	columns := receiptColumns + ",coalesce(duplicate_decision,'')"
	base := `SELECT ` + columns + ` FROM ingest_events WHERE profile_id=? AND source_instance_id=? AND `
	var found *dedup.Receipt
	find := func(predicate string, args ...any) error {
		r, err := scanReceipt(tx.QueryRowContext(ctx, base+predicate, append([]any{b.ProfileID, source}, args...)...))
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		// Keys that resolve to different receipts leave the item for review.
		if found != nil && found.ID != r.ID {
			return errReceiptKeyConflict
		}
		found = &r
		return nil
	}
	if i.ExternalID != "" {
		if err := find("external_id_trusted=1 AND external_namespace=? AND external_event_id=?", i.ExternalNamespace, i.ExternalID); err != nil {
			return nil, err
		}
	}
	if b.ClientKey != "" {
		if err := find("operation=? AND client_idempotency_key=? AND item_ordinal=?", b.Operation, b.ClientKey, i.Ordinal); err != nil {
			return nil, err
		}
	}
	if b.FileDigest != "" {
		if err := find("file_digest=? AND file_format=? AND format_version='1' AND item_ordinal=?", b.FileDigest, b.FileFormat, i.Ordinal); err != nil {
			return nil, err
		}
	}
	return found, nil
}

// receiveItem records the decision without setting any of the future identity columns.
func replayIngest(r *dedup.Receipt) ingest.Result {
	return ingest.Result{ReceiptID: r.ID, Decision: r.Decision, Replay: true,
		Pending: r.State != "accepted" && r.State != "duplicate" && r.State != "invalid"}
}

// receiveActiveItem replays existing keys or inserts a new receipt, which stores its admission
// result explicitly until it is decided (ISSUE-204). Only a new receipt runs the rules, and a replay
// keeps the result recorded the first time (ISSUE-193).
func receiveActiveItem(ctx context.Context, tx *sql.Conn, b ingest.Batch, i preparedReceipt, rules []ingest.Rule, source, batchID, batchDigest, v4BatchDigest, v3BatchDigest, v2BatchDigest, legacyBatchDigest string, batchConflict bool) (ingest.Result, error) {
	previous, err := findKey(ctx, tx, b, i.Item, source)
	if errors.Is(err, errReceiptKeyConflict) {
		return ingest.Result{Decision: "review", Pending: true}, nil
	}
	if err != nil {
		return ingest.Result{}, err
	}
	if previous != nil {
		result := replayIngest(previous)
		digest, comparableBatchDigest := i.digest, batchDigest
		// Compare each retry using its stored receipt's projection.
		switch previous.DigestVersion {
		case ingest.LegacyDigestVersion:
			digest, comparableBatchDigest = i.legacyDigest, legacyBatchDigest
		case ingest.DigestVersionV4:
			digest, comparableBatchDigest = i.v4Digest, v4BatchDigest
		case ingest.DigestVersionV3:
			digest, comparableBatchDigest = i.v3Digest, v3BatchDigest
		case ingest.DigestVersionV2:
			digest, comparableBatchDigest = i.v2Digest, v2BatchDigest
		}
		// New provenance on a historical retry is retained as immutable evidence, never a new listen.
		changedOrigin := previous.Snapshot.MusicService != i.Snapshot.MusicService ||
			previous.Snapshot.MusicServiceName != i.Snapshot.MusicServiceName ||
			previous.Snapshot.OriginalSubmissionClient != i.Snapshot.OriginalSubmissionClient ||
			previous.Snapshot.OriginURL != i.Snapshot.OriginURL
		if previous.Digest != digest || previous.BatchDigest != comparableBatchDigest || changedOrigin {
			_, err := tx.ExecContext(ctx, `INSERT INTO ingest_observations(id,profile_id,receipt_id,schema_version,snapshot_digest,digest_version,original_snapshot,received_at)
				VALUES(?,?,?,1,?,?,?,?) ON CONFLICT(profile_id,receipt_id,digest_version,snapshot_digest) DO NOTHING`,
				uuid.NewString(), b.ProfileID, previous.ID, i.digest, ingest.DigestVersion, i.snapshot, b.ReceivedAt.Unix())
			if err != nil {
				return result, err
			}
		}
		// Read the completed file outcome without changing ordinal replay semantics.
		if b.FileDigest != "" {
			err := tx.QueryRowContext(ctx, `SELECT coalesce(json_extract(evidence,'$.ignored_alias_conflicts'),0), coalesce(json_extract(evidence,'$.ignored_mbid_conflicts'),0)
				FROM ingest_events WHERE profile_id=? AND receipt_id=?`, b.ProfileID, previous.ID).Scan(&result.IgnoredAliasConflicts, &result.IgnoredMBIDConflicts)
			if err != nil {
				return result, err
			}
		}
		// A trusted external key resent with the same content replays its original receipt as a
		// silent duplicate, even with review enabled: no pending review is opened (ISSUE-229).
		return result, nil
	}
	id := uuid.NewString()
	at, precision, offset, semantics := i.Item.OccurrenceTime()
	if at.IsZero() {
		at, precision = b.ReceivedAt, "estimated"
	}
	reasons := "[]"
	if batchConflict {
		reasons = `["client_batch_conflict"]`
	}
	statement := `INSERT INTO ingest_events
		(receipt_id,profile_id,source_instance_id,schema_version,source_type,adapter_version,batch_id,item_ordinal,operation,received_at,
		external_namespace,external_event_id,external_id_trusted,client_idempotency_key,batch_digest,file_digest,file_format,format_version,
		listened_at,original_time,time_precision,time_semantics,original_offset,original_snapshot,snapshot_digest,digest_version,state,stored_reason_codes,stored_rule_version,api_key_id)
		VALUES(?,?,?,1,?,'1',?,?,?,?,nullif(?,''),nullif(?,''),?,nullif(?,''),nullif(?,''),nullif(?,''),nullif(?,''),CASE WHEN ?!='' THEN '1' END,
		?,nullif(?,''),?,?,nullif(?,''),?,?,?,'received',?,?,CASE WHEN ?>0 THEN ? END)`
	args := []any{
		id, b.ProfileID, source, b.Source, batchID, i.Ordinal, b.Operation, b.ReceivedAt.Unix(), i.ExternalNamespace, i.ExternalID, i.ExternalID != "",
		b.ClientKey, batchDigest, b.FileDigest, b.FileFormat, b.FileDigest, storedReceiptTime(at), i.OriginalTime(), precision, semantics, offset,
		i.snapshot, i.digest, ingest.DigestVersion, reasons, activeRuleVersion, b.APIKeyID, b.APIKeyID}
	if _, err := tx.ExecContext(ctx, statement, args...); err != nil {
		return ingest.Result{}, err
	}
	return ingest.Result{ReceiptID: id, Pending: true}, recordNormalization(ctx, tx, id, i.Snapshot, rules)
}

// ReadFileReceipts returns checkpoints in absolute ordinal order, independent of staging.
// Pass -1 to begin and the last returned ordinal to continue. A checkpoint time has whole
// seconds, and a receipt without a known time is an error (ISSUE-204).
func (s *Sqlite) ReadFileReceipts(ctx context.Context, profile int32, format, digest string, after int) ([]ingest.FileReceipt, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT item_ordinal,receipt_id,original_snapshot,listened_at,time_precision,state,
		coalesce(json_extract(evidence,'$.ignored_alias_conflicts'),0), coalesce(json_extract(evidence,'$.ignored_mbid_conflicts'),0)
		FROM ingest_events WHERE profile_id=? AND source_instance_id=? AND file_format=? AND format_version='1'
		  AND file_digest=? AND item_ordinal>? ORDER BY item_ordinal LIMIT 500`,
		profile, receiptSourcePrefix(ingest.ShadowSourceFile)+fmt.Sprint(profile), format, digest, after)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []ingest.FileReceipt
	for rows.Next() {
		var record ingest.FileReceipt
		var snapshot, state string
		var instant int64
		if err := rows.Scan(&record.Ordinal, &record.ReceiptID, &snapshot, &instant, &record.Precision, &state, &record.IgnoredAliasConflicts, &record.IgnoredMBIDConflicts); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(snapshot), &record.Snapshot); err != nil {
			return nil, err
		}
		record.ListenedAt = time.Unix(instant, 0).UTC()
		record.Pending = state == "pending_duplicate"
		result = append(result, record)
	}
	return result, rows.Err()
}
