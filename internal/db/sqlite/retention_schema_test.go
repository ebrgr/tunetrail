package sqlite

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/stretchr/testify/require"
)

// The two schema changes of decision-015 (ISSUE-208): the content of a decided receipt may be cleared
// once, and the inbox classification of cleared content is the one stored in it. Nothing clears content
// yet; the cleanup is ISSUE-225.

const immutableReceipt = "Receipt identity and observed snapshot are immutable"

// retentionFixture returns a store with an accepted receipt, a duplicate of it and the receipt IDs.
func retentionFixture(t *testing.T) (s *Sqlite, accepted, duplicate string) {
	t.Helper()
	s = convertedOccurrenceFixture(t)
	item := ingest.Snapshot{Title: "Retained", Artist: "Artist", Release: "Album", Client: "player"}
	accepted = admitOccurrenceFixture(t, s, item, 1700000000, "accepted")
	resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	duplicate = admitOccurrenceFixture(t, s, item, 1700000000, "duplicate")
	resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	requireReceiptState(t, s, accepted, "accepted")
	requireReceiptState(t, s, duplicate, "duplicate")
	return s, accepted, duplicate
}

// receiptRow reads every stored column of one receipt.
func receiptRow(t *testing.T, s *Sqlite, id string) []string {
	t.Helper()
	return joinedRows(t, s.db, `SELECT * FROM ingest_events WHERE receipt_id=?`, id)
}

func setContent(s *Sqlite, id, content string) error {
	_, err := s.db.Exec(`UPDATE ingest_events SET original_snapshot=? WHERE receipt_id=?`, content, id)
	return err
}

// TestReceiptContentClearsOnce allows a single transition from received content to cleared content, on
// accepted and duplicate receipts only, and leaves every other column alone.
func TestReceiptContentClearsOnce(t *testing.T) {
	s, accepted, duplicate := retentionFixture(t)
	for _, id := range []string{accepted, duplicate} {
		// Content without the integer mark is an ordinary change, which stays refused.
		for _, content := range []string{`{}`, `{"title":"Rewritten"}`, `{"cleared":null}`, `{"cleared":true}`,
			`{"cleared":"1"}`, `{"cleared":1.5}`, `{"cleared":{}}`, `{"nested":{"cleared":1}}`} {
			require.ErrorContains(t, setContent(s, id, content), immutableReceipt, content)
		}
		// The identity and the digests cannot change, not even together with the clearing.
		for _, change := range []string{`receipt_id=receipt_id||'x'`, `source_instance_id='source'`,
			`schema_version=schema_version+1`, `snapshot_digest='other'`, `digest_version='other'`} {
			_, err := s.db.Exec(`UPDATE ingest_events SET `+change+`,original_snapshot='{"cleared":2}' WHERE receipt_id=?`, id)
			require.ErrorContains(t, err, immutableReceipt, change)
			_, err = s.db.Exec(`UPDATE ingest_events SET `+change+` WHERE receipt_id=?`, id)
			require.ErrorContains(t, err, immutableReceipt, change)
		}
		// The link guards also watch the profile, so either refusal is enough for it.
		_, err := s.db.Exec(`UPDATE ingest_events SET profile_id=2,original_snapshot='{"cleared":2}' WHERE receipt_id=?`, id)
		require.Error(t, err)
	}
	// An undecided receipt has no listen, so the same statement can only be judged by the immutability
	// trigger: moving it between profiles is refused there.
	open := admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "Open", Artist: "Artist"}, 1700000900, "open")
	_, err := s.db.Exec(`UPDATE ingest_events SET profile_id=2 WHERE receipt_id=?`, open)
	require.ErrorContains(t, err, immutableReceipt)
	// The state is kept by the clearing statement.
	for id, other := range map[string]string{accepted: "duplicate", duplicate: "accepted"} {
		_, err := s.db.Exec(`UPDATE ingest_events SET state=?,resolution_version=resolution_version+1,
			original_snapshot='{"cleared":2}' WHERE receipt_id=?`, other, id)
		require.ErrorContains(t, err, immutableReceipt)
	}
	for _, id := range []string{accepted, duplicate} {
		before := receiptRow(t, s, id)
		columns := tableColumns(t, s, "ingest_events")
		require.NoError(t, setContent(s, id, `{"cleared":2,"client":"player"}`))
		after := strings.Split(receiptRow(t, s, id)[0], "|")
		original := strings.Split(before[0], "|")
		for i, column := range columns {
			if column != "original_snapshot" && column != "inbox_metadata" && column != "health_client" {
				require.Equal(t, original[i], after[i], column)
			}
		}
		// Cleared content is final: no second clearing, no restoration and no removal of the mark.
		for _, content := range []string{`{"cleared":1}`, `{"cleared":2}`, `{"client":"player"}`,
			`{"title":"Retained","artist":"Artist"}`, `{"cleared":2,"client":"other"}`} {
			require.ErrorContains(t, setContent(s, id, content), immutableReceipt, content)
		}
		// Writing the stored content back is not a change, and other columns still follow their guards.
		require.NoError(t, setContent(s, id, `{"cleared":2,"client":"player"}`))
		_, err := s.db.Exec(`UPDATE ingest_events SET original_snapshot=original_snapshot,attempt_count=attempt_count WHERE receipt_id=?`, id)
		require.NoError(t, err)
	}
}

// TestOpenReceiptContentCannotClear refuses to clear a receipt that was not accepted or recorded as a
// duplicate, even when the same statement decides it.
func TestOpenReceiptContentCannotClear(t *testing.T) {
	for state, change := range map[string]string{
		"received":          `attempt_count=0`,
		"retryable":         `state='retryable'`,
		"pending_identity":  `state='pending_identity'`,
		"pending_duplicate": `state='pending_duplicate'`,
		"invalid":           `state='invalid',stored_reason_codes='["invalid"]',stored_rule_version='fixture'`,
	} {
		t.Run(state, func(t *testing.T) {
			s := convertedOccurrenceFixture(t)
			id := admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "Open", Artist: "Artist"}, 1700000000, state)
			execSQL(t, s, `UPDATE ingest_events SET `+change+` WHERE receipt_id=?`, id)
			require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE receipt_id=? AND state=?`, id, state))
			require.ErrorContains(t, setContent(s, id, `{"cleared":0}`), immutableReceipt)
			// Deciding and clearing in one statement is refused too, whichever guard answers first.
			_, err := s.db.Exec(`UPDATE ingest_events SET state='accepted',original_snapshot='{"cleared":0}' WHERE receipt_id=?`, id)
			require.Error(t, err)
		})
	}
}

// TestClearedReceiptKeepsInboxTotals reads the inbox classification from cleared content, so the daily
// totals stay when the stored class is the one the receipt had.
func TestClearedReceiptKeepsInboxTotals(t *testing.T) {
	const totals = `SELECT * FROM ingest_inbox_daily ORDER BY 1,2,3,4,5,6`
	for _, class := range []int{0, 1, 2} {
		t.Run(fmt.Sprint(class), func(t *testing.T) {
			s, accepted, _ := retentionFixture(t)
			had := scalar(t, s, `SELECT inbox_metadata FROM ingest_events WHERE receipt_id=?`, accepted)
			require.Equal(t, 2, had, "the fixture receipt has incomplete metadata")
			before := joinedRows(t, s.db, totals)
			require.NoError(t, setContent(s, accepted, fmt.Sprintf(`{"cleared":%d,"client":"player"}`, class)))
			require.Equal(t, class, scalar(t, s, `SELECT inbox_metadata FROM ingest_events WHERE receipt_id=?`, accepted))
			if class == had {
				require.Equal(t, before, joinedRows(t, s.db, totals))
			} else {
				require.NotEqual(t, before, joinedRows(t, s.db, totals))
				require.Equal(t, 1, scalar(t, s, `SELECT sum(total) FROM ingest_inbox_daily WHERE metadata=? AND state='accepted'`, class))
			}
			// The indexed value agrees with the generated column.
			require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events INDEXED BY idx_ingest_inbox_edges
				WHERE profile_id=1 AND received_at>0 AND receipt_id=? AND inbox_metadata=?`, accepted, class))
		})
	}
	// Content that is not a JSON object still fails the table check, as before the new clause.
	s := convertedOccurrenceFixture(t)
	execSQL(t, s, `INSERT INTO integrations(id,profile_id,source_type,created_at) VALUES('json',1,'test',0)`)
	_, err := s.db.Exec(`INSERT INTO ingest_events(receipt_id,profile_id,source_instance_id,schema_version,source_type,adapter_version,
		batch_id,item_ordinal,operation,received_at,time_precision,time_semantics,original_snapshot,snapshot_digest,digest_version)
		VALUES('broken',1,'json',1,'test','1','batch',0,'submit',0,'second','start','not json','digest','1')`)
	require.ErrorContains(t, err, "CHECK constraint failed")
}

// TestNothingClearsReceiptContent proves the new transition is inert: no statement of the product writes
// receipt content or the cleared mark, and the maintenance that exists today leaves old content whole.
func TestNothingClearsReceiptContent(t *testing.T) {
	statements, err := productionSQLStrings(moduleRoot(t), "")
	require.NoError(t, err)
	require.Greater(t, len(statements), 100)
	writes := regexp.MustCompile(`(?is)\bUPDATE\b[^;]*\bingest_events\b[^;]*\bSET\b[^;]*\boriginal_snapshot\s*=|\bREPLACE\s+INTO\s+ingest_events\b|\$\.cleared`)
	require.Regexp(t, writes, `UPDATE ingest_events SET state=?,original_snapshot=? WHERE receipt_id=?`)
	for _, statement := range statements {
		require.NotRegexp(t, writes, statement.text, "%s:%d", statement.file, statement.line)
	}

	s, accepted, duplicate := retentionFixture(t)
	execSQL(t, s, `INSERT INTO ingest_observations(id,profile_id,receipt_id,schema_version,snapshot_digest,digest_version,original_snapshot,received_at,closed_at)
		VALUES('old',1,?,1,'variant','1','{"title":"Variant"}',0,0)`, accepted)
	execSQL(t, s, `UPDATE ingest_events SET received_at=0,resolved_at=0,resolution_version=resolution_version+1`)
	content := `SELECT receipt_id,original_snapshot FROM ingest_events ORDER BY receipt_id`
	before := joinedRows(t, s.db, content)
	_, err = s.PurgeClosedIngestDetails(t.Context(), time.Now().AddDate(10, 0, 0), 500)
	require.NoError(t, err)
	require.NoError(t, s.ActivateRelayDelivery(t.Context()))
	found, err := s.ResolveNextIngest(t.Context(), &mbz.MbzErrorCaller{})
	require.NoError(t, err)
	require.False(t, found)
	require.Equal(t, before, joinedRows(t, s.db, content))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_observations WHERE id='old'`))
	require.NotEmpty(t, duplicate)
}
