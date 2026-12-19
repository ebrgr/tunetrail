package sqlite

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/stretchr/testify/require"
)

// TestCaseFoldKey pins the casefold-v1 rule (ISSUE-136): case only, Unicode-aware, accents kept.
func TestCaseFoldKey(t *testing.T) {
	for _, pair := range [][2]string{
		{"Faixa", "FAIXA"},
		{"Até o fim", "ATÉ O FIM"},
		{"straße", "STRASSE"},
		{"MØ", "mø"},
		{"Até", "ATÉ"}, // NFD and NFC
		{"İstanbul", "i̇stanbul"},
	} {
		require.Equal(t, caseFoldKey(pair[0]), caseFoldKey(pair[1]), pair)
	}
	require.Equal(t, "夜に駆ける", caseFoldKey("夜に駆ける"))
	require.NotEqual(t, caseFoldKey("Ate"), caseFoldKey("Até"))
	var folded string
	s := convertedOccurrenceFixture(t)
	require.NoError(t, s.db.QueryRow(`SELECT tt_fold('ATÉ')`).Scan(&folded))
	require.Equal(t, "até", folded)
}

// requireCaseFolded checks the receipt record of a case-folded association and that the received
// spelling stays only in the receipt.
func requireCaseFolded(t *testing.T, s *Sqlite, id string, folded bool) {
	t.Helper()
	want := 0
	if folded {
		want = 1
	}
	require.Equal(t, want, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE receipt_id=?
		AND rule_version='casefold-v1' AND json_extract(reason_codes,'$[1]')='case_fold_match'`, id))
}

// TestCaseFoldStandalone joins a release-less listen and its artist to the existing spellings.
func TestCaseFoldStandalone(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	first := admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "Faixa Nova", Artist: "Banda Fictícia"}, 3000, "")
	resolveOccurrenceFixture(t, s, nil)
	requireCaseFolded(t, s, first, false)
	id := admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "FAIXA NOVA", Artist: "BANDA FICTÍCIA"}, 3010, "")
	resolveOccurrenceFixture(t, s, nil)
	requireCaseFolded(t, s, id, true)
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM occurrences WHERE tt_fold(presented_title)='faixa nova'`))
	require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM listens l JOIN occurrences o ON o.id=l.track_id WHERE o.presented_title='Faixa Nova'`))
	require.Equal(t, 1, scalar(t, s, `SELECT count(DISTINCT artist_id) FROM artist_aliases WHERE tt_fold(alias)='banda fictícia'`))
	// The catalog keeps its first spelling and gains no alias; the receipt keeps what arrived.
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM artist_aliases WHERE alias='BANDA FICTÍCIA'`))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM occurrence_credits WHERE name='BANDA FICTÍCIA'`))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE receipt_id=?
		AND json_extract(original_snapshot,'$.title')='FAIXA NOVA'`, id))
	// A new title by the folded artist still joins the artist.
	id = admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "Outra", Artist: "banda fictícia"}, 3020, "")
	resolveOccurrenceFixture(t, s, nil)
	requireCaseFolded(t, s, id, true)
	require.Equal(t, 1, scalar(t, s, `SELECT count(DISTINCT artist_id) FROM artist_aliases WHERE tt_fold(alias)='banda fictícia'`))
}

// TestCaseFoldRelease joins track, release and artist when the listen has a release.
func TestCaseFoldRelease(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "Canção", Artist: "Grupo Teste", Release: "Disco Ao Vivo"}, 4000, "")
	resolveOccurrenceFixture(t, s, nil)
	id := admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "CANÇÃO", Artist: "GRUPO TESTE", Release: "DISCO AO VIVO"}, 4010, "")
	resolveOccurrenceFixture(t, s, nil)
	requireCaseFolded(t, s, id, true)
	require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM listens l JOIN track_aliases t ON t.track_id=l.track_id AND t.alias='Canção'`))
	id = admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "Segunda", Artist: "grupo teste", Release: "disco ao vivo"}, 4020, "")
	resolveOccurrenceFixture(t, s, nil)
	requireCaseFolded(t, s, id, true)
	require.Equal(t, 1, scalar(t, s, `SELECT count(DISTINCT release_id) FROM release_aliases WHERE tt_fold(alias)='disco ao vivo'`))
	require.Equal(t, 1, scalar(t, s, `SELECT count(DISTINCT artist_id) FROM artist_aliases WHERE tt_fold(alias)='grupo teste'`))
	require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM occurrences o JOIN release_aliases r ON r.release_id=o.release_id AND r.alias='Disco Ao Vivo'`))
}

// TestCaseFoldAmbiguity sends two case candidates to review, keeps the exact spelling first, and with
// review off keeps today's result: a new entity.
func TestCaseFoldAmbiguity(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "Faixa", Artist: "Dupla"}, 5000, "")
	resolveOccurrenceFixture(t, s, nil)
	admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "Placeholder", Artist: "Dupla"}, 5010, "")
	resolveOccurrenceFixture(t, s, nil)
	// A second stored spelling, as left by an older version, separated from the first (ISSUE-243).
	execSQL(t, s, `UPDATE occurrences SET presented_title='FAIXA' WHERE presented_title='Placeholder'`)

	// The exact spelling wins and is not a case-folded association.
	id := admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "FAIXA", Artist: "Dupla"}, 5020, "")
	resolveOccurrenceFixture(t, s, nil)
	requireReceiptState(t, s, id, "accepted")
	requireCaseFolded(t, s, id, false)

	// Review off (fixture profile 1): ambiguity keeps the exact result and creates a new occurrence.
	id = admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "faixa", Artist: "Dupla"}, 5030, "")
	resolveOccurrenceFixture(t, s, nil)
	requireReceiptState(t, s, id, "accepted")
	requireCaseFolded(t, s, id, false)
	require.Equal(t, 3, scalar(t, s, `SELECT count(*) FROM occurrences WHERE tt_fold(presented_title)='faixa'`))

	// Review on: a further spelling goes to identity review with the candidates.
	require.NoError(t, s.SetIngestReview(t.Context(), 1, true))
	id = admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "FaIxA", Artist: "Dupla"}, 5040, "")
	resolveOccurrenceFixture(t, s, nil)
	requireReceiptState(t, s, id, "pending_identity")
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE receipt_id=?
		AND reason_codes='["ambiguous_case_fold"]' AND json_array_length(evidence,'$.candidates')=3`, id))
}

// TestCaseFoldRecordingMBID keeps ISSUE-243: a declared recording MBID unknown to the catalog creates
// its own recording rather than joining a case-equal title of another recording.
func TestCaseFoldRecordingMBID(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "Versão", Artist: "Solista", Recording: fixtureRecording}, 6000, "")
	resolveOccurrenceFixture(t, s, nil)
	id := admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "VERSÃO", Artist: "Solista", Recording: "fa000000-0000-4000-8000-000000000002"}, 6010, "")
	resolveOccurrenceFixture(t, s, nil)
	requireReceiptState(t, s, id, "accepted")
	requireCaseFolded(t, s, id, false)
	require.Equal(t, 2, scalar(t, s, `SELECT count(DISTINCT recording_id) FROM occurrences WHERE tt_fold(presented_title)='versão'`))
}

// TestCaseFoldProfileImportFence ignores another profile's imported identity, like the exact pass.
func TestCaseFoldProfileImportFence(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	execSQL(t, s, `INSERT INTO artists(id) VALUES(900); INSERT INTO artist_aliases VALUES(900,'Importado','ProfileImport:2',1)`)
	id := admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "Qualquer", Artist: "IMPORTADO"}, 7000, "")
	resolveOccurrenceFixture(t, s, nil)
	requireReceiptState(t, s, id, "accepted")
	requireCaseFolded(t, s, id, false)
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM occurrence_credits WHERE artist_id=900`))
}

// TestCaseFoldSecondPassBudget measures the second pass for a new listen against 10^5 aliases of each
// kind; the ISSUE-136 budget, set by the user, is 150 ms. Timing depends on the machine, so it runs
// only on request (TUNETRAIL_CASEFOLD_BUDGET=1) and never under -race.
func TestCaseFoldSecondPassBudget(t *testing.T) {
	if raceEnabled || os.Getenv("TUNETRAIL_CASEFOLD_BUDGET") != "1" {
		t.Skip("timing test: set TUNETRAIL_CASEFOLD_BUDGET=1 without -race")
	}
	s := convertedOccurrenceFixture(t)
	execSQL(t, s, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<100000)
		INSERT INTO artists(id) SELECT 100000+i FROM n;
		WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<100000)
		INSERT INTO artist_aliases SELECT 100000+i,'Artista '||i,'Canonical',1 FROM n;
		WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<100000)
		INSERT INTO recordings(id) SELECT 100000+i FROM n;
		WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<100000)
		INSERT INTO occurrences(recording_id,presented_title) SELECT 100000+i,'Título '||i FROM n;
		WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<100000)
		INSERT INTO releases(id) SELECT 100000+i FROM n;
		WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<100000)
		INSERT INTO release_aliases SELECT 100000+i,'Álbum '||i,'Canonical',1 FROM n`)
	conn, err := s.db.Conn(t.Context())
	require.NoError(t, err)
	defer conn.Close()
	const runs = 5
	var worst time.Duration
	for i := range runs {
		for _, snapshot := range []ingest.Snapshot{
			{Title: fmt.Sprintf("NOVO %d", i), Artist: fmt.Sprintf("NINGUÉM %d", i)},
			{Title: fmt.Sprintf("NOVO %d", i), Artist: fmt.Sprintf("NINGUÉM %d", i), Release: fmt.Sprintf("INÉDITO %d", i)},
		} {
			exact, err := identifyExactOccurrence(t.Context(), conn, snapshot, occurrenceProof{profile: 1})
			require.NoError(t, err)
			start := time.Now()
			_, err = foldOccurrence(t.Context(), conn, snapshot, occurrenceProof{profile: 1}, exact)
			require.NoError(t, err)
			worst = max(worst, time.Since(start))
		}
	}
	t.Logf("casefold-v1 second pass, worst of %d: %v", runs*2, worst)
	require.Less(t, worst, 150*time.Millisecond)
}

// occurrenceIDByTitle returns the release-less occurrence presenting the title.
func occurrenceIDByTitle(t *testing.T, s *Sqlite, title string) int64 {
	t.Helper()
	var id int64
	require.NoError(t, s.db.QueryRow(`SELECT id FROM occurrences WHERE presented_title=? COLLATE BINARY`, title).Scan(&id))
	return id
}

// TestCaseFoldSeparatedOccurrence keeps a manual ISSUE-243 separation: once two case spellings are
// separated, a further case variant joins neither of them automatically.
func TestCaseFoldSeparatedOccurrence(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "Faixa", Artist: "Dupla"}, 8000, "")
	resolveOccurrenceFixture(t, s, nil)
	admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "Placeholder", Artist: "Dupla"}, 8010, "")
	resolveOccurrenceFixture(t, s, nil)
	execSQL(t, s, `UPDATE occurrences SET presented_title='FAIXA' WHERE presented_title='Placeholder'`)
	a, b := occurrenceIDByTitle(t, s, "Faixa"), occurrenceIDByTitle(t, s, "FAIXA")
	conn, err := s.db.Conn(t.Context())
	require.NoError(t, err)
	// Join both spellings in one recording, then separate the second as an administrator would.
	var ra, rb int64
	require.NoError(t, conn.QueryRowContext(t.Context(), `SELECT recording_id FROM occurrences WHERE id=?`, a).Scan(&ra))
	require.NoError(t, conn.QueryRowContext(t.Context(), `SELECT recording_id FROM occurrences WHERE id=?`, b).Scan(&rb))
	require.NoError(t, moveOccurrenceRecording(t.Context(), conn, b, rb, ra))
	require.NoError(t, splitOccurrenceIn(t.Context(), conn, b))
	require.NoError(t, conn.Close())
	require.Equal(t, 2, scalar(t, s, `SELECT count(DISTINCT recording_id) FROM occurrences WHERE id IN (?,?)`, a, b))

	require.NoError(t, s.SetIngestReview(t.Context(), 1, true))
	id := admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "faixa", Artist: "Dupla"}, 8020, "")
	resolveOccurrenceFixture(t, s, nil)
	requireReceiptState(t, s, id, "pending_identity")
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE receipt_id=? AND reason_codes='["ambiguous_case_fold"]'`, id))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM listens WHERE track_id=?`, a))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM listens WHERE track_id=?`, b))
	require.Equal(t, 2, scalar(t, s, `SELECT count(DISTINCT recording_id) FROM occurrences WHERE id IN (?,?)`, a, b))
}

// TestCaseFoldCorrectedByMergeAndSeparation stores a case-folded listen, then corrects the catalog with
// the existing tools: merge into the album occurrence and separate again, checking the ranking each time.
func TestCaseFoldCorrectedByMergeAndSeparation(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	ctx := db.WithProfile(t.Context(), 1)
	// rows counts ranking entries per title, so a merge (one entry) and a separation (two) are visible.
	var rows map[string]int
	topTracks := func() map[string]int64 {
		page, err := s.GetTopTracksPaginated(ctx, db.GetItemsOpts{Page: 1, Limit: 50, Timeframe: db.Timeframe{Period: db.PeriodAllTime}})
		require.NoError(t, err)
		counts := map[string]int64{}
		rows = map[string]int{}
		for _, row := range page.Items {
			counts[row.Item.Title] += row.Item.ListenCount
			rows[row.Item.Title]++
		}
		return counts
	}
	admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "Canção Única", Artist: "Grupo Mescla"}, 9000, "")
	resolveOccurrenceFixture(t, s, nil)
	id := admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "CANÇÃO ÚNICA", Artist: "GRUPO MESCLA"}, 9010, "")
	resolveOccurrenceFixture(t, s, nil)
	requireCaseFolded(t, s, id, true)
	standalone := occurrenceIDByTitle(t, s, "Canção Única")
	require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM listens WHERE track_id=?`, standalone))

	// The album version arrives with the first spelling and becomes its own occurrence.
	admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "Canção Única", Artist: "Grupo Mescla", Release: "Disco Mescla"}, 9020, "")
	resolveOccurrenceFixture(t, s, nil)
	var album int64
	require.NoError(t, s.db.QueryRow(`SELECT id FROM occurrences WHERE release_id IS NOT NULL AND id<>? ORDER BY id DESC LIMIT 1`, standalone).Scan(&album))
	require.Equal(t, int64(3), topTracks()["Canção Única"])
	require.Equal(t, 2, rows["Canção Única"])
	require.Equal(t, 1, scalar(t, s, `SELECT count(DISTINCT artist_id) FROM artist_aliases WHERE tt_fold(alias)='grupo mescla'`))

	// Correction 1: merge the release-less occurrence, case-folded listen included, into the album one.
	require.NoError(t, s.MergeTracks(t.Context(), int32(standalone), int32(album)))
	require.Equal(t, 1, scalar(t, s, `SELECT count(DISTINCT recording_id) FROM occurrences WHERE id IN (?,?)`, standalone, album))
	require.Equal(t, 3, scalar(t, s, `SELECT count(*) FROM listens WHERE profile_id=1 AND track_id IN (?,?)`, standalone, album))
	require.Equal(t, map[string]int64{"Canção Única": 3}, onlyTitle(topTracks(), "Canção Única"))
	require.Equal(t, 1, rows["Canção Única"])

	// Correction 2: separate it again (ISSUE-243); listens stay on their occurrence.
	conn, err := s.db.Conn(t.Context())
	require.NoError(t, err)
	require.NoError(t, splitOccurrenceIn(t.Context(), conn, standalone))
	require.NoError(t, conn.Close())
	require.Equal(t, 2, scalar(t, s, `SELECT count(DISTINCT recording_id) FROM occurrences WHERE id IN (?,?)`, standalone, album))
	require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM listens WHERE track_id=?`, standalone))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM listens WHERE track_id=?`, album))
	require.Equal(t, int64(3), topTracks()["Canção Única"])
	require.Equal(t, 2, rows["Canção Única"])
}

// onlyTitle keeps one ranking entry, so unrelated fixture tracks do not matter.
func onlyTitle(counts map[string]int64, title string) map[string]int64 {
	return map[string]int64{title: counts[title]}
}
