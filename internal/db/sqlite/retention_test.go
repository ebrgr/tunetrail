package sqlite

import (
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/testfixtures"
	"github.com/stretchr/testify/require"
)

// TestDeleteExpiredSessions checks the expiry boundary, persistence and renewal between batches.
func TestDeleteExpiredSessions(t *testing.T) {
	s, _, _ := migrationDB(t, currentSchemaVersion)
	ctx := t.Context()
	now := time.Unix(2_000_000_000, 0)
	execSQL(t, s, `INSERT INTO users(id,username,password) VALUES(1,'test',X'01')`)

	expired, err := s.SaveSession(ctx, 1, now.Add(-2*time.Second), false)
	require.NoError(t, err)
	renewed, err := s.SaveSession(ctx, 1, now.Add(-time.Second), true)
	require.NoError(t, err)
	boundary, err := s.SaveSession(ctx, 1, now, true)
	require.NoError(t, err)
	valid, err := s.SaveSession(ctx, 1, now.Add(time.Second), false)
	require.NoError(t, err)
	persistent, err := s.SaveSession(ctx, 1, now.Add(time.Second), true)
	require.NoError(t, err)

	purge := func(limit int, want int64) {
		t.Helper()
		n, err := s.DeleteExpiredSessions(ctx, now, limit)
		require.NoError(t, err)
		require.Equal(t, want, n)
	}

	purge(1, 1)
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM sessions WHERE id=?`, expired.ID.String()))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM sessions WHERE id=?`, renewed.ID.String()))
	require.NoError(t, s.RefreshSession(ctx, renewed.ID, now.Add(time.Hour)))
	purge(500, 1)
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM sessions WHERE id=?`, boundary.ID.String()))
	require.Equal(t, 3, scalar(t, s, `SELECT count(*) FROM sessions WHERE id IN (?,?,?)`,
		valid.ID.String(), persistent.ID.String(), renewed.ID.String()))
	purge(500, 0)
	for _, limit := range []int{0, 501} {
		_, err := s.DeleteExpiredSessions(ctx, now, limit)
		require.Error(t, err)
	}
}

// TestRetentionQueryPlans checks the production statements against indexed, generated data.
func TestRetentionQueryPlans(t *testing.T) {
	s, _, _ := migrationDB(t, currentSchemaVersion)
	testfixtures.Profile(t, s, 1, "one", "One", 0)
	execSQL(t, s, `INSERT INTO integrations(id,profile_id,source_type,created_at) VALUES('source',1,'test',0)`)
	execSQL(t, s, `WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<100000)
		INSERT INTO sessions (id,user_id,created_at,expires_at,persistent)
		SELECT 'session-'||n,1,0,n,0 FROM seq`)
	execSQL(t, s, `WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<20000)
		INSERT INTO ingest_events (receipt_id,profile_id,source_instance_id,schema_version,source_type,
			adapter_version,batch_id,item_ordinal,operation,received_at,time_precision,time_semantics,
			original_snapshot,snapshot_digest,digest_version)
		SELECT 'receipt-'||n,1,'source',1,'test','1','batch',n,'submit',n,'second','start','{}','digest','1' FROM seq`)
	execSQL(t, s, `UPDATE ingest_events SET state='invalid',identity_status='invalid',
		stored_reason_codes='["invalid"]',stored_rule_version='1',resolved_at=1 WHERE item_ordinal%10=0`)
	execSQL(t, s, `WITH variants(n) AS (VALUES(1),(2),(3),(4),(5))
		INSERT INTO ingest_observations (id,profile_id,receipt_id,schema_version,snapshot_digest,
			digest_version,original_snapshot,received_at,closed_at,protected)
		SELECT receipt_id||'-'||n,profile_id,receipt_id,1,'variant-'||n,'1','{}',received_at,
			CASE WHEN state='invalid' THEN received_at END,n=1 FROM ingest_events CROSS JOIN variants`)
	execSQL(t, s, `ANALYZE`)

	for _, tc := range []struct {
		name, query, index string
		args               []any
	}{
		{"sessions", deleteExpiredSessionsSQL, "idx_sessions_expires_at", []any{1000, 100}},
		{"variants", purgeClosedIngestDetailsSQL, "idx_ingest_observations_purge", []any{1000, 8000000, 100}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, rows := textRows(t, s.db, "EXPLAIN QUERY PLAN "+tc.query, tc.args...)
			var plan string
			for _, row := range rows {
				plan += row[3] + "\n"
			}
			t.Log(plan)
			require.Contains(t, plan, tc.index)
			require.NotContains(t, plan, "USE TEMP B-TREE")
			if tc.name == "variants" {
				require.Contains(t, plan, "SEARCH p USING INDEX")
			}
		})
	}
}
