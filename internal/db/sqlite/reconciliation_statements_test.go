package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/stretchr/testify/require"
)

// generatedSnapshot161 draws from a small vocabulary, so that names, spellings and identifiers collide often.
func generatedSnapshot161(r *rand.Rand) ingest.Snapshot {
	pick := func(values ...string) string { return values[r.IntN(len(values))] }
	s := ingest.Snapshot{
		Artist:  pick("Fictional North", "Fictional North", "Fictional South", "FICTIONAL north", "Fictional South; Fictional North"),
		Title:   pick("First song", "First song", "Second song", "first SONG", "Third song"),
		Release: pick("", "First album", "First album", "Second album", "first ALBUM"),
	}
	if r.IntN(5) == 0 {
		s.Artist, s.ArtistNames = "Fictional North / Fictional South", []string{"Fictional North", "Fictional South"}
	}
	if r.IntN(6) == 0 {
		s.Recording = pick("11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222")
	}
	if r.IntN(6) == 0 {
		s.ReleaseMBID = pick("33333333-3333-4333-8333-333333333333", "44444444-4444-4444-8444-444444444444")
	}
	if r.IntN(8) == 0 {
		s.TrackMBID = pick("55555555-5555-4555-8555-555555555555", "66666666-6666-4666-8666-666666666666")
	}
	return s
}

// generatedHistory161 stores a random history and returns the entries to reconcile with it. Stored listens
// keep or lose their receipt, or belong to another profile; some receipts are never resolved.
func generatedHistory161(t *testing.T, s *Sqlite, r *rand.Rand, snapshot func(*rand.Rand) ingest.Snapshot) []ingest.Item {
	t.Helper()
	ctx := t.Context()
	const stored = 60
	var items []ingest.Item
	for n := range stored {
		item := ingest.Item{ListenedAt: time.Unix(10000+int64(n)*6+r.Int64N(3), 0), Snapshot: snapshot(r)}
		profile := int32(1)
		if r.IntN(8) == 0 {
			profile = 2
		}
		got, err := s.AdmitOccurrence(ctx, ingest.Batch{ProfileID: profile, Source: "listenbrainz", Operation: "single", ReceivedAt: time.Now(), Items: []ingest.Item{item}})
		require.NoError(t, err)
		fate := r.IntN(8)
		switch fate {
		case 0: // parking keeps the later resolutions away from this receipt
			execSQL(t, s, `UPDATE ingest_events SET state='retryable',parked_at=1,park_reason='fixture' WHERE receipt_id=?`, got[0].ReceiptID)
		case 2:
			execSQL(t, s, `UPDATE ingest_events SET state='invalid',identity_status='invalid',stored_reason_codes='["invalid"]',stored_rule_version='fixture',resolved_at=1 WHERE receipt_id=?`, got[0].ReceiptID)
		default:
			resolveOccurrenceFixture(t, s, nil)
		}
		if fate == 3 || fate == 4 {
			// A file brings the same listen again, at the same second or beside it.
			again := item
			again.ListenedAt = again.ListenedAt.Add(time.Duration(fate-3) * time.Second)
			_, err := s.AdmitOccurrence(ctx, ingest.Batch{ProfileID: profile, Source: "file", Operation: "import", FileFormat: "lastfm",
				FileDigest: ingest.Digest([]byte(got[0].ReceiptID)), ReceivedAt: time.Now(), Items: []ingest.Item{again}})
			require.NoError(t, err)
			resolveOccurrenceFixture(t, s, nil)
		}
		if fate == 1 {
			execSQL(t, s, `DELETE FROM ingest_events WHERE receipt_id=?`, got[0].ReceiptID)
		}
		// The same listen comes back exactly, near the limits of the tolerance, twice, or as something else.
		for range 1 + r.IntN(3) {
			entry := item
			switch r.IntN(8) {
			case 0, 1, 2, 3:
			case 4, 5:
				entry.ListenedAt = entry.ListenedAt.Add(time.Duration(r.IntN(7)-3) * time.Second)
			case 6:
				entry.Snapshot = snapshot(r)
			default:
				entry.Snapshot.Title = fmt.Sprintf("Unheard song %d", r.IntN(20))
				entry.ListenedAt = entry.ListenedAt.Add(time.Hour)
			}
			items = append(items, entry)
		}
	}
	for n := range 8 {
		entry := items[r.IntN(len(items))]
		switch n % 4 {
		case 0:
			entry.Snapshot.Artist, entry.Snapshot.ArtistNames = " ", nil
		case 1:
			entry.Snapshot.Title = ""
		case 2:
			entry.ListenedAt = time.Unix(-int64(n), 0)
		default:
			entry.ListenedAt = time.Now().Add(48 * time.Hour)
		}
		items = append(items, entry)
	}
	r.Shuffle(len(items), func(i, j int) { items[i], items[j] = items[j], items[i] })
	for n := range items {
		items[n].Ordinal = n
	}
	return items
}

// TestReconciliationStatementsKeepDecisions161 compares the preview with the same decisions taken by direct
// queries, which is how it worked before #161 and how the confirmation still works.
func TestReconciliationStatementsKeepDecisions161(t *testing.T) {
	total, states := map[string]int{}, map[string]int{}
	for seed := range uint64(6) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			s := convertedOccurrenceFixture(t)
			ctx := t.Context()
			items := generatedHistory161(t, s, rand.New(rand.NewPCG(161, seed)), generatedSnapshot161)
			for _, state := range []string{"accepted", "duplicate", "pending_duplicate", "retryable", "invalid"} {
				states[state] += scalar(t, s, `SELECT count(*) FROM ingest_events WHERE state=?`, state)
			}
			conn, err := s.db.Conn(ctx)
			require.NoError(t, err)
			used := map[string]bool{}
			want := make([]string, len(items))
			for n, item := range items {
				want[n], err = reconciliationDecision(ctx, conn, 1, item, "", used, nil)
				require.NoError(t, err)
				total[want[n]]++
			}
			require.NoError(t, conn.Close())
			got, err := s.PreviewReconciliation(ctx, 1, items)
			require.NoError(t, err)
			for n := range items {
				require.Equal(t, want[n], got[n], "entry %d: %+v", n, items[n])
			}

			// The confirmation must accept and refuse the same valid entries inside its write transaction.
			var valid []ingest.Item
			var expected []string
			for n, item := range items {
				if want[n] != "invalid" {
					valid, expected = append(valid, item), append(expected, want[n])
				}
			}
			results, err := s.AdmitOccurrence(ctx, ingest.Batch{ProfileID: 1, Source: "file", Operation: "import", FileFormat: "listenbrainz",
				FileDigest: ingest.Digest([]byte(t.Name())), Reconcile: true, ReceivedAt: time.Now(), Items: valid})
			require.NoError(t, err)
			require.Len(t, results, len(expected))
			for n, result := range results {
				if expected[n] == "new" {
					require.NotEmpty(t, result.ReceiptID, "entry %d: %+v", n, valid[n])
				} else {
					require.Equal(t, expected[n], result.Decision, "entry %d: %+v", n, valid[n])
				}
			}
		})
	}
	t.Logf("decisions: %v; stored receipts: %v", total, states)
	for _, decision := range []string{"new", "existing", "ambiguous", "invalid"} {
		require.Greater(t, total[decision], 30, "the generated histories must exercise %q", decision)
	}
}

// statementProbe161 counts the statements of one connection and calls onQuery before each execution of a query.
type statementProbe161 struct {
	driver           driver.Driver
	dsn              string
	prepared, closed atomic.Int64
	queries          int
	onQuery          func(query int) error
}

func (p *statementProbe161) Driver() driver.Driver { return p.driver }

// Connect hides the direct query interfaces, so database/sql prepares and closes every statement.
func (p *statementProbe161) Connect(context.Context) (driver.Conn, error) {
	conn, err := p.driver.Open(p.dsn)
	return probedConn161{conn, p}, err
}

type probedConn161 struct {
	driver.Conn
	probe *statementProbe161
}

func (c probedConn161) Prepare(query string) (driver.Stmt, error) {
	stmt, err := c.Conn.Prepare(query)
	if err != nil {
		return nil, err
	}
	c.probe.prepared.Add(1)
	return probedStmt161{stmt.(diagnosticStmtInterfaces), c.probe}, nil
}

type probedStmt161 struct {
	diagnosticStmtInterfaces
	probe *statementProbe161
}

func (s probedStmt161) Close() error {
	s.probe.closed.Add(1)
	return s.diagnosticStmtInterfaces.Close()
}

func (s probedStmt161) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	s.probe.queries++
	if s.probe.onQuery != nil {
		if err := s.probe.onQuery(s.probe.queries); err != nil {
			return nil, err
		}
	}
	return s.diagnosticStmtInterfaces.QueryContext(ctx, args)
}

// TestReconciliationPreviewStatements161 checks that the number of statements does not follow the number of
// listens, that none stays open after success, failure or cancellation, and that writers are not blocked.
func TestReconciliationPreviewStatements161(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	items := generatedHistory161(t, s, rand.New(rand.NewPCG(161, 99)), generatedSnapshot161)
	pool := s.db
	probe := &statementProbe161{driver: pool.Driver(), dsn: sqliteURI(databaseFile(t, s)) + "?mode=rw&_pragma=busy_timeout(0)"}
	counted := sql.OpenDB(probe)
	counted.SetMaxOpenConns(1)
	defer counted.Close()
	preview := func(ctx context.Context, items []ingest.Item, onQuery func(int) error) (int64, error) {
		t.Helper()
		s.db = counted
		defer func() { s.db = pool }()
		probe.prepared.Store(0)
		probe.closed.Store(0)
		probe.queries, probe.onQuery = 0, onQuery
		_, err := s.PreviewReconciliation(ctx, 1, items)
		prepared := probe.prepared.Load()
		require.Equal(t, prepared, probe.closed.Load(), "every statement must be closed")
		probe.onQuery = nil
		// The only connection must come back usable and outside a transaction.
		var one int
		require.NoError(t, counted.QueryRow(`SELECT 1`).Scan(&one))
		_, beginErr := counted.Exec(`BEGIN; ROLLBACK`)
		require.NoError(t, beginErr)
		return prepared, err
	}

	wrote := false
	once, err := preview(t.Context(), items, func(query int) error {
		if query != 50 {
			return nil
		}
		wrote = true
		_, err := pool.Exec(`UPDATE listening_profiles SET display_name='Renamed' WHERE id=2`)
		return err
	})
	require.NoError(t, err)
	require.True(t, wrote, "another connection writes while the preview reads")
	queries := probe.queries
	twice, err := preview(t.Context(), slices.Concat(items, items), nil)
	require.NoError(t, err)
	require.Greater(t, probe.queries, queries*3/2)
	require.Equal(t, once, twice)

	failure := errors.New("fictional read failure")
	_, err = preview(t.Context(), items, func(query int) error {
		if query == 50 {
			return failure
		}
		return nil
	})
	require.ErrorIs(t, err, failure)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, err = preview(ctx, items, func(query int) error {
		if query == 50 {
			cancel()
		}
		return nil
	})
	require.ErrorIs(t, err, context.Canceled)
	require.Less(t, probe.queries, queries)
}
