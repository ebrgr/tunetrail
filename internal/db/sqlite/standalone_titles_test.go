package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/stretchr/testify/require"
)

// generatedSnapshot165 draws listens without album whose titles often differ only by letter case or by
// Unicode composition.
func generatedSnapshot165(r *rand.Rand) ingest.Snapshot {
	pick := func(values ...string) string { return values[r.IntN(len(values))] }
	s := ingest.Snapshot{
		Artist: pick("Fictional North", "Fictional North", "Fictional South", "FICTIONAL north"),
		Title: pick("First song", "first SONG", "FIRST SONG", "Second song", "second song", "Canção", "CANÇÃO", "Canc\u0327a\u0303o",
			"Cancao", "Straße", "STRASSE", "Σίσυφος", "ΣΊΣΥΦΟΣ"),
	}
	if r.IntN(5) == 0 {
		s.Artist, s.ArtistNames = "Fictional North / Fictional South", []string{"Fictional North", "Fictional South"}
	}
	if r.IntN(5) == 0 {
		s.Recording = pick("11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222", "77777777-7777-4777-8777-777777777777")
	}
	return s
}

// editCatalog165 leaves states that ingestion alone rarely creates: spellings side by side after a manual
// separation or correction, more songs and spellings than the limits of the queries, and aliases.
func editCatalog165(t *testing.T, s *Sqlite, r *rand.Rand) {
	t.Helper()
	for range 4 {
		for _, title := range []string{"first song", "SECOND SONG", "canção", "strasse"} {
			execSQL(t, s, `UPDATE occurrences SET presented_title=? WHERE id=(SELECT id FROM occurrences WHERE release_id IS NULL
				AND tt_fold(presented_title)=tt_fold(?) ORDER BY id LIMIT 1 OFFSET ?)`, title, title, 1+r.IntN(3))
		}
	}
	// Every spelling of this title is a song of its own, and one of them has 40 homonyms.
	add := func(title string) {
		execSQL(t, s, `INSERT INTO recordings DEFAULT VALUES;
			INSERT INTO occurrences(recording_id,presented_title) SELECT max(id),? FROM recordings;
			INSERT INTO occurrence_credits(occurrence_id,position,name,artist_id) SELECT max(id),0,'Fictional North',
				(SELECT artist_id FROM artist_aliases WHERE alias='Fictional North' LIMIT 1) FROM occurrences`, title)
	}
	for n := range 40 {
		title := []byte("crowded")
		for bit := range title {
			if n>>bit&1 == 1 {
				title[bit] -= 'a' - 'A'
			}
		}
		add(string(title))
		add("Homonym")
	}
	add("Lonely")
	add("Separated")
	add("SEPARATED")
	add("Heard elsewhere")
	execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at) VALUES(2,?,80000)`, occurrenceIDByTitle(t, s, "Heard elsewhere"))
	a, b := occurrenceIDByTitle(t, s, "Separated"), occurrenceIDByTitle(t, s, "SEPARATED")
	ra, rb := scalar(t, s, `SELECT recording_id FROM occurrences WHERE id=?`, a), scalar(t, s, `SELECT recording_id FROM occurrences WHERE id=?`, b)
	// A song without album has no row in tracks, so only a damaged or older catalog has these aliases.
	conn, err := s.db.Conn(t.Context())
	require.NoError(t, err)
	defer conn.Close()
	// Both spellings share a recording until an administrator separates them.
	require.NoError(t, moveOccurrenceRecording(t.Context(), conn, int64(b), int64(rb), int64(ra)))
	require.NoError(t, splitOccurrenceIn(t.Context(), conn, int64(b)))
	for _, query := range []string{`PRAGMA foreign_keys=OFF`,
		`INSERT INTO track_aliases SELECT id,'Nickname','Canonical',0 FROM occurrences WHERE presented_title='Lonely'`,
		`INSERT INTO track_aliases SELECT id,'Private nickname','ProfileImport:2',0 FROM occurrences WHERE presented_title='Lonely'`,
		`PRAGMA foreign_keys=ON`} {
		_, err := conn.ExecContext(t.Context(), query)
		require.NoError(t, err)
	}
}

// TestStandaloneTitlesKeepDecisions165 compares the preview lookup with the ordinary queries, which the
// confirmation still uses: the identity of every entry, the decisions and what the confirmation admits.
func TestStandaloneTitlesKeepDecisions165(t *testing.T) {
	cases := map[string]int{}
	for seed := range uint64(8) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			s := convertedOccurrenceFixture(t)
			s.db.SetMaxOpenConns(2) // the comparison keeps one connection
			ctx := t.Context()
			r := rand.New(rand.NewPCG(165, seed))
			items := generatedHistory161(t, s, r, generatedSnapshot165)
			editCatalog165(t, s, r)
			for n, title := range []string{"CROWDED", "crowded!", "HOMONYM", "Homonym", "lonely", "nickname", "Nickname", "private nickname", "Private nickname", "Lonely\x00tail",
				"Separated", "separated", "Heard elsewhere", "HEARD elsewhere"} {
				items = append(items, ingest.Item{Ordinal: len(items), ListenedAt: time.Unix(90000+int64(n)*5, 0),
					Snapshot: ingest.Snapshot{Artist: "Fictional North", Title: title}})
			}
			// Listens with and without album come in the same history.
			for range 10 {
				items = append(items, ingest.Item{Ordinal: len(items), ListenedAt: time.Unix(95000+r.Int64N(100), 0), Snapshot: generatedSnapshot161(r)})
			}

			conn, err := s.db.Conn(ctx)
			require.NoError(t, err)
			defer conn.Close()
			full := &standaloneTitles{items: items, maxEntries: standaloneTitleMaxEntries, maxBytes: standaloneTitleMaxBytes}
			lookups := map[string]*standaloneTitles{"full": full,
				"few entries": {items: items, maxEntries: 3, maxBytes: standaloneTitleMaxBytes},
				"few bytes":   {items: items, maxEntries: standaloneTitleMaxEntries, maxBytes: 200}}
			for n, item := range items {
				if strings.TrimSpace(item.Snapshot.Artist) == "" || item.Snapshot.Title == "" {
					continue
				}
				identify := func(titles *standaloneTitles) occurrenceIdentity {
					identity, err := identifyOccurrence(ctx, conn, item.Snapshot, occurrenceProof{strictReconciliation: true, profile: 1, fileDeclared: true, titles: titles})
					require.NoError(t, err)
					identity.proof.titles = nil
					return identity
				}
				want := identify(nil)
				for name, titles := range lookups {
					require.Equal(t, want, identify(titles), "%s, entry %d: %+v", name, n, item)
				}
				switch {
				case item.Snapshot.Release != "":
					cases["with album"]++
				case want.reason != "":
					cases[want.reason]++
				case want.match.id == 0:
					cases["unknown"]++
				case want.folded != nil && want.folded.Title != item.Snapshot.Title:
					cases["other spelling"]++
				default:
					cases["exact"]++
					if item.Snapshot.Recording != "" {
						cases["exact with MBID"]++
					}
				}
				if want.match.id != 0 && scalar(t, s, `SELECT count(DISTINCT profile_id)=1 AND min(profile_id)=2 FROM listens WHERE track_id=?`, want.match.id) == 1 {
					cases["heard only by another profile"]++
				}
				switch item.Snapshot.Title {
				case "Separated":
					require.NotZero(t, want.match.id)
				case "separated":
					require.Equal(t, "ambiguous_case_fold", want.reason)
					require.Len(t, want.conflicts, 2)
				case "Heard elsewhere", "HEARD elsewhere":
					require.NotZero(t, want.match.id)
				}
			}
			require.NotNil(t, full.byKey)
			for _, name := range []string{"few entries", "few bytes"} {
				require.True(t, lookups[name].loaded)
				require.Nil(t, lookups[name].byKey, "a lookup over its limit is dropped whole")
			}

			used, want := map[string]bool{}, make([]string, len(items))
			for n, item := range items {
				want[n], err = reconciliationDecision(ctx, conn, 1, item, "", used, nil)
				require.NoError(t, err)
				cases["decision "+want[n]]++
			}
			got, err := s.PreviewReconciliation(ctx, 1, items)
			require.NoError(t, err)
			require.Equal(t, want, got)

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
	t.Logf("cases: %v", cases)
	for _, name := range []string{"with album", "ambiguous_case_fold", "ambiguous_occurrence", "unknown", "other spelling", "exact",
		"exact with MBID", "heard only by another profile", "decision new", "decision existing", "decision ambiguous", "decision invalid"} {
		require.GreaterOrEqual(t, cases[name], 10, "the generated histories must exercise %q", name)
	}
}

// countingConn165 counts the queries and can fail the next one.
type countingConn165 struct {
	*sql.Conn
	queries int
	failure error
}

func (c *countingConn165) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	c.queries++
	if c.failure != nil {
		return nil, c.failure
	}
	return c.Conn.QueryContext(ctx, query, args...)
}

// TestStandaloneTitlesRead165 checks that the lookup reads the catalog once, keeps only the titles of the
// history, folds like tt_fold, is not kept after a failed read, and is not read for listens already stored.
func TestStandaloneTitlesRead165(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	ctx := t.Context()
	admitOccurrenceFixture(t, s, ingest.Snapshot{Artist: "Fictional North", Title: "Stored"}, 8000, "")
	resolveOccurrenceFixture(t, s, nil)
	admitOccurrenceFixture(t, s, ingest.Snapshot{Artist: "Fictional North", Title: "Not asked for"}, 8010, "")
	resolveOccurrenceFixture(t, s, nil)
	raw, err := s.db.Conn(ctx)
	require.NoError(t, err)
	defer raw.Close()
	conn := &countingConn165{Conn: raw, failure: errors.New("fictional read failure")}
	stored := ingest.Item{ListenedAt: time.Unix(8000, 0), Snapshot: ingest.Snapshot{Artist: "Fictional North", Title: "Stored"}}
	other := ingest.Item{ListenedAt: time.Unix(9000, 0), Snapshot: ingest.Snapshot{Artist: "Fictional North", Title: "STORED"}}
	titles := &standaloneTitles{items: []ingest.Item{stored, other}, maxEntries: 1, maxBytes: len("stored") + len("Stored")}

	_, _, err = titles.find(ctx, conn, "STORED")
	require.ErrorIs(t, err, conn.failure)
	require.False(t, titles.loaded)
	conn.failure = nil
	decision, err := reconciliationDecision(ctx, conn, 1, stored, "", map[string]bool{}, titles)
	require.NoError(t, err)
	require.Equal(t, "existing", decision)
	require.False(t, titles.loaded)

	conn.queries = 0
	for range 3 {
		found, ready, err := titles.find(ctx, conn, "STORED")
		require.NoError(t, err)
		require.True(t, ready, "both limits are inclusive")
		require.Len(t, found, 1)
		require.Equal(t, "Stored", found[0].spelling)
	}
	require.Equal(t, 1, conn.queries)
	require.Len(t, titles.byKey, 1)
	_, ready, err := titles.find(ctx, conn, "Not asked for")
	require.NoError(t, err)
	require.False(t, ready, "a title outside the history uses the ordinary query")

	for _, text := range []string{"ÀÉ", "STRASSE ẞ", "Canc\u0327a\u0303o", "ΣΊΣΥΦΟΣ", "İI", "Before\x00After", "\x00", "bad \xff\xc3 bytes"} {
		var key string
		require.NoError(t, raw.QueryRowContext(ctx, `SELECT tt_fold(?)`, text).Scan(&key))
		require.Equal(t, key, storedTitleKey(text), "%q", text)
	}
}
