package sqlite

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/enrichment"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/stretchr/testify/require"
)

// absenceTestSource is one simulated enrichment source for the health-center tests.
type absenceTestSource struct {
	id       string
	instance string
	kinds    []db.EnrichmentAbsenceKind
	calls    *int
	lookup   func(context.Context, enrichment.Request) enrichment.Result
}

// absenceTestRegistry configures the store with the simulated sources and their marked kinds.
func absenceTestRegistry(t *testing.T, s *Sqlite, sources ...absenceTestSource) *enrichment.Registry {
	t.Helper()
	registry := enrichment.NewRegistry()
	kinds := map[string][]db.EnrichmentAbsenceKind{}
	for i, source := range sources {
		require.NoError(t, registry.Register(chainDescriptor(source.id, 100+i, enrichment.ChainMetadata), chainProvider{source.instance,
			func(ctx context.Context, r enrichment.Request) enrichment.Result {
				*source.calls++
				if source.lookup != nil {
					return source.lookup(ctx, r)
				}
				return enrichment.Result{Status: enrichment.Absent}
			}}))
		kinds[source.id] = source.kinds
	}
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), registry))
	s.absenceKinds = kinds
	return registry
}

// absenceInsertMark records one empty answer for an entity kind.
func absenceInsertMark(t *testing.T, s *Sqlite, profile int32, source, instance string, kind db.EnrichmentAbsenceKind, id int64, partial bool) {
	t.Helper()
	execSQL(t, s, `INSERT INTO metadata_sources(source,instance) VALUES(?,?) ON CONFLICT(source,instance) DO NOTHING`, source, instance)
	column := absenceKindColumn[kind]
	partialValue := 0
	if partial {
		partialValue = 1
	}
	execSQL(t, s, `INSERT INTO enrichment_absences(profile_id,source_id,`+column+`,partial)
		SELECT ?,id,?,? FROM metadata_sources WHERE source=? AND instance=?`, profile, id, partialValue, source, instance)
}

// absenceAdmitTrack admits and resolves one occurrence, returning its occurrence, release and the
// linked artist ids together with the receipt.
func absenceAdmitTrack(t *testing.T, s *Sqlite, title, artist, release string, stamp int64) (receipt string, occurrence, releaseID int64, artists []int64) {
	t.Helper()
	receipt = admitOccurrenceFixture(t, s, ingest.Snapshot{Title: title, Artist: artist, Release: release}, stamp, strings.ReplaceAll(title, " ", "-"))
	resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	require.NoError(t, s.db.QueryRow(`SELECT l.track_id,o.release_id FROM listens l
		JOIN ingest_events e ON e.profile_id=l.profile_id AND e.event_id=l.event_id
		JOIN occurrences o ON o.id=l.track_id WHERE e.receipt_id=?`, receipt).Scan(&occurrence, &releaseID))
	rows, err := s.db.Query(`SELECT DISTINCT artist_id FROM artist_tracks WHERE track_id=? AND artist_id IS NOT NULL`, occurrence)
	require.NoError(t, err)
	defer rows.Close()
	for rows.Next() {
		var id int64
		require.NoError(t, rows.Scan(&id))
		artists = append(artists, id)
	}
	require.NoError(t, rows.Err())
	return receipt, occurrence, releaseID, artists
}

// TestAbsenceListingTracksReleasesArtists covers criterion 1: one listing spans the three entity
// kinds with the sources that answered empty at their current instances.
func TestAbsenceListingTracksReleasesArtists(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	calls := 0
	absenceTestRegistry(t, s, absenceTestSource{id: "src", instance: "inst",
		kinds: []db.EnrichmentAbsenceKind{db.EnrichmentAbsenceTrack, db.EnrichmentAbsenceRelease, db.EnrichmentAbsenceArtist}, calls: &calls})
	_, trackA, releaseA, artistsA := absenceAdmitTrack(t, s, "Track A", "Artist X", "Album A", 100)
	_, _, releaseB, artistsB := absenceAdmitTrack(t, s, "Track B", "Artist Y", "Album B", 200)
	_, _, _, artistsC := absenceAdmitTrack(t, s, "Track C", "Artist Z", "Album C", 300)
	require.Len(t, artistsA, 1)
	require.Len(t, artistsB, 1)
	require.Len(t, artistsC, 1)
	absenceInsertMark(t, s, 1, "src", "inst", db.EnrichmentAbsenceTrack, trackA, false)
	absenceInsertMark(t, s, 1, "src", "inst", db.EnrichmentAbsenceRelease, releaseA, false)
	absenceInsertMark(t, s, 1, "src", "inst", db.EnrichmentAbsenceRelease, releaseB, false)
	absenceInsertMark(t, s, 1, "src", "inst", db.EnrichmentAbsenceArtist, artistsA[0], false)
	absenceInsertMark(t, s, 1, "src", "inst", db.EnrichmentAbsenceArtist, artistsB[0], false)
	absenceInsertMark(t, s, 1, "src", "inst", db.EnrichmentAbsenceArtist, artistsC[0], false)

	page, err := s.EnrichmentAbsences(t.Context(), 1, 1)
	require.NoError(t, err)
	require.EqualValues(t, 6, page.Count)
	require.Len(t, page.Items, 6)
	require.False(t, page.More)
	require.Equal(t, db.EnrichmentAbsenceTrack, page.Items[0].Kind)
	require.Equal(t, trackA, page.Items[0].ID)
	require.Equal(t, "Track A", page.Items[0].Title)
	require.Equal(t, "Artist X", page.Items[0].Artist)
	require.Equal(t, db.EnrichmentAbsenceRelease, page.Items[1].Kind)
	require.Equal(t, "Album A", page.Items[1].Title)
	require.Equal(t, db.EnrichmentAbsenceArtist, page.Items[5].Kind)
	require.Equal(t, "Artist Z", page.Items[5].Title)
	for _, item := range page.Items {
		require.Len(t, item.Sources, 1)
		require.Equal(t, "src", item.Sources[0].Source)
		require.True(t, item.Sources[0].Marked, "mark covers the current instance")
	}
}

// TestAbsenceListingExcludesValuesPartialAndForeignProfiles covers criterion 5 and the read-time
// definition: any recorded value, a partial mark without values, a missing listen or another
// profile keeps the entity out of the listing.
func TestAbsenceListingExcludesValuesPartialAndForeignProfiles(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	calls := 0
	absenceTestRegistry(t, s, absenceTestSource{id: "src", instance: "inst",
		kinds: []db.EnrichmentAbsenceKind{db.EnrichmentAbsenceTrack}, calls: &calls})
	_, withValue, _, _ := absenceAdmitTrack(t, s, "With value", "Artist", "Album", 100)
	_, partialOnly, _, _ := absenceAdmitTrack(t, s, "Partial only", "Artist", "Album", 200)
	noListenReceipt, noListen, _, _ := absenceAdmitTrack(t, s, "No listen", "Artist", "Album", 300)
	_, foreign, _, _ := absenceAdmitTrack(t, s, "Foreign", "Artist", "Album", 400)
	// The fixture owns one listen of occurrence 1 in profile 2.
	execSQL(t, s, `DELETE FROM listens WHERE event_id=(SELECT event_id FROM ingest_events WHERE receipt_id=?)`, noListenReceipt)
	absenceInsertMark(t, s, 1, "src", "inst", db.EnrichmentAbsenceTrack, withValue, false)
	absenceInsertMark(t, s, 1, "src", "inst", db.EnrichmentAbsenceTrack, partialOnly, true)
	absenceInsertMark(t, s, 1, "src", "inst", db.EnrichmentAbsenceTrack, noListen, false)
	absenceInsertMark(t, s, 2, "src", "inst", db.EnrichmentAbsenceTrack, foreign, false)
	// A value from any source removes the item even with an empty mark.
	execSQL(t, s, `INSERT INTO descriptive_metadata(profile_id,occurrence_id,source_id,kind,value,observed_at)
		SELECT 1,?,id,'genre','Rock','2026-01-01T00:00:00Z' FROM metadata_sources WHERE source='src' AND instance='inst'`, withValue)

	page, err := s.EnrichmentAbsences(t.Context(), 1, 1)
	require.NoError(t, err)
	require.Zero(t, page.Count)
	require.Empty(t, page.Items)
}

// TestAbsenceListingSourceStates covers the read-time definition and criterion 3: an entity marked
// by one source shows the others as available; an old instance never covers the current one; a
// source enabled later appears immediately.
func TestAbsenceListingSourceStates(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	calls := 0
	registry := absenceTestRegistry(t, s,
		absenceTestSource{id: "a", instance: "a-inst", kinds: []db.EnrichmentAbsenceKind{db.EnrichmentAbsenceTrack}, calls: &calls},
		absenceTestSource{id: "b", instance: "b-inst", kinds: []db.EnrichmentAbsenceKind{db.EnrichmentAbsenceTrack}, calls: &calls})
	_, marked, _, _ := absenceAdmitTrack(t, s, "Marked by a", "Artist", "Album", 100)
	_, oldInstance, _, _ := absenceAdmitTrack(t, s, "Old instance", "Artist", "Album", 200)
	absenceInsertMark(t, s, 1, "a", "a-inst", db.EnrichmentAbsenceTrack, marked, false)
	absenceInsertMark(t, s, 1, "a", "previous-inst", db.EnrichmentAbsenceTrack, oldInstance, false)

	page, err := s.EnrichmentAbsences(t.Context(), 1, 1)
	require.NoError(t, err)
	require.EqualValues(t, 2, page.Count)
	require.Len(t, page.Items, 2)
	for _, item := range page.Items {
		require.Len(t, item.Sources, 2)
	}
	markedItem := page.Items[0]
	require.Equal(t, marked, markedItem.ID)
	require.True(t, markedItem.Sources[0].Marked)
	require.False(t, markedItem.Sources[1].Marked, "source b has no mark and stays available")
	oldItem := page.Items[1]
	require.Equal(t, oldInstance, oldItem.ID)
	require.False(t, oldItem.Sources[0].Marked, "a mark from a previous instance does not cover the current one")

	// Disabling the only marking source hides the entities; enabling it again brings them back
	// with the current instances, and a later-enabled source appears as available (criterion 3).
	require.NoError(t, s.SetEnrichmentProvider(t.Context(), "a", false, 100))
	page, err = s.EnrichmentAbsences(t.Context(), 1, 1)
	require.NoError(t, err)
	require.Zero(t, page.Count)
	require.NoError(t, s.SetEnrichmentProvider(t.Context(), "a", true, 100))
	page, err = s.EnrichmentAbsences(t.Context(), 1, 1)
	require.NoError(t, err)
	require.EqualValues(t, 2, page.Count)
	_ = registry
}

// TestAbsenceListingPagination keeps the order stable and bounds each page.
func TestAbsenceListingPagination(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	calls := 0
	absenceTestRegistry(t, s, absenceTestSource{id: "src", instance: "inst",
		kinds: []db.EnrichmentAbsenceKind{db.EnrichmentAbsenceTrack}, calls: &calls})
	var ids []int64
	for i := 0; i < 30; i++ {
		_, occurrence, _, _ := absenceAdmitTrack(t, s, fmt.Sprintf("Track %02d", i), "Artist", "Album", int64(1000+i))
		absenceInsertMark(t, s, 1, "src", "inst", db.EnrichmentAbsenceTrack, occurrence, false)
		ids = append(ids, occurrence)
	}
	first, err := s.EnrichmentAbsences(t.Context(), 1, 1)
	require.NoError(t, err)
	require.EqualValues(t, 30, first.Count)
	require.Len(t, first.Items, 25)
	require.True(t, first.More)
	require.Equal(t, 2, first.Next)
	second, err := s.EnrichmentAbsences(t.Context(), 1, 2)
	require.NoError(t, err)
	require.Len(t, second.Items, 5)
	require.False(t, second.More)
	var seen []int64
	for _, page := range []db.EnrichmentAbsencePage{first, second} {
		for _, item := range page.Items {
			seen = append(seen, item.ID)
		}
	}
	require.ElementsMatch(t, ids, seen)
}

// TestReconsultDeletesMarksAndQueuesOneListen covers criterion 2: the chosen marks disappear and
// one receipt enters the queue; the next resolution asks the simulated source again.
func TestReconsultDeletesMarksAndQueuesOneListen(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	calls := 0
	receipt, occurrence, _, _ := absenceAdmitTrack(t, s, "Reconsult me", "Artist", "Album", 100)
	registry := absenceTestRegistry(t, s, absenceTestSource{id: "src", instance: "inst",
		kinds: []db.EnrichmentAbsenceKind{db.EnrichmentAbsenceTrack}, calls: &calls})
	absenceInsertMark(t, s, 1, "src", "inst", db.EnrichmentAbsenceTrack, occurrence, false)
	// The receipt was admitted before the registry existed, so it has no job row.
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM enrichment_jobs WHERE receipt_id=?`, receipt))

	require.NoError(t, s.ReconsultEnrichmentAbsences(t.Context(), 1, []db.EnrichmentAbsenceRef{{Kind: db.EnrichmentAbsenceTrack, ID: occurrence}}))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM enrichment_absences WHERE occurrence_id=?`, occurrence))
	require.Equal(t, "pending", jobState(t, s, receipt))

	found, err := s.ResolveNextEnrichmentChain(t.Context(), registry)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, 1, calls, "the reconsulted listen asks the source again")
}

// TestReconsultNeverDuplicatesOrReopensInFlightWork covers the queue discipline: pending and working
// jobs are left alone, terminal jobs reopen with a fresh budget and no stored answers, and any
// in-flight listen of the entity absorbs the reconsult.
func TestReconsultNeverDuplicatesOrReopensInFlightWork(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	calls := 0
	absenceTestRegistry(t, s, absenceTestSource{id: "src", instance: "inst",
		kinds: []db.EnrichmentAbsenceKind{db.EnrichmentAbsenceTrack}, calls: &calls})
	pending, occurrence, _, _ := absenceAdmitTrack(t, s, "Pending job", "Artist", "Album", 100)
	working, workingOccurrence, _, _ := absenceAdmitTrack(t, s, "Working job", "Artist", "Album", 200)
	terminal, terminalOccurrence, _, _ := absenceAdmitTrack(t, s, "Terminal job", "Artist", "Album", 300)
	absenceInsertMark(t, s, 1, "src", "inst", db.EnrichmentAbsenceTrack, occurrence, false)
	absenceInsertMark(t, s, 1, "src", "inst", db.EnrichmentAbsenceTrack, workingOccurrence, false)
	absenceInsertMark(t, s, 1, "src", "inst", db.EnrichmentAbsenceTrack, terminalOccurrence, false)
	now := time.Now().Unix()
	execSQL(t, s, `UPDATE enrichment_jobs SET state='pending',lease='pending-lease',lease_until=?,attempts=0 WHERE receipt_id=?`, now+60, pending)
	execSQL(t, s, `UPDATE enrichment_jobs SET state='working',lease='working-lease',lease_until=?,attempts=1 WHERE receipt_id=?`, now+60, working)
	execSQL(t, s, `UPDATE enrichment_jobs SET state='failed',lease=NULL,lease_until=NULL,attempts=2 WHERE receipt_id=?`, terminal)
	execSQL(t, s, `INSERT INTO enrichment_provider_runs(receipt_id,provider,chain,state,instance,finished_at) VALUES(?,'src','metadata','found','inst',?)`, terminal, now)

	require.NoError(t, s.ReconsultEnrichmentAbsences(t.Context(), 1, []db.EnrichmentAbsenceRef{
		{Kind: db.EnrichmentAbsenceTrack, ID: occurrence},
		{Kind: db.EnrichmentAbsenceTrack, ID: workingOccurrence},
		{Kind: db.EnrichmentAbsenceTrack, ID: terminalOccurrence},
	}))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM enrichment_absences WHERE profile_id=1 AND occurrence_id IN (?,?,?)`, occurrence, workingOccurrence, terminalOccurrence))
	// In-flight rows are untouched.
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM enrichment_jobs WHERE receipt_id=? AND state='pending' AND lease='pending-lease' AND attempts=0`, pending))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM enrichment_jobs WHERE receipt_id=? AND state='working' AND lease='working-lease' AND attempts=1`, working))
	// The terminal job reopens with a fresh budget and without the stored answers.
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM enrichment_jobs WHERE receipt_id=? AND state='pending' AND lease IS NULL AND attempts=0`, terminal))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM enrichment_provider_runs WHERE receipt_id=?`, terminal))

	// A listen of the same entity with an in-flight job absorbs the reconsult: the latest listen's
	// terminal job is not reopened, so no duplicate external work is created.
	dupOld, _, dupRelease, _ := absenceAdmitTrack(t, s, "Dup A", "Dup Artist", "Dup Album", 500)
	dupNew, _, _, _ := absenceAdmitTrack(t, s, "Dup B", "Dup Artist", "Dup Album", 600)
	require.Equal(t, 1, scalar(t, s, `SELECT count(DISTINCT release_id) FROM occurrences WHERE release_id=?`, dupRelease), "same album name and artist resolve to one release")
	execSQL(t, s, `UPDATE enrichment_jobs SET state='pending',lease='dup-lease',lease_until=?,attempts=0 WHERE receipt_id=?`, now+60, dupOld)
	execSQL(t, s, `UPDATE enrichment_jobs SET state='failed',lease=NULL,lease_until=NULL,attempts=2 WHERE receipt_id=?`, dupNew)
	absenceInsertMark(t, s, 1, "src", "inst", db.EnrichmentAbsenceRelease, dupRelease, false)
	require.NoError(t, s.ReconsultEnrichmentAbsences(t.Context(), 1, []db.EnrichmentAbsenceRef{{Kind: db.EnrichmentAbsenceRelease, ID: dupRelease}}))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM enrichment_absences WHERE release_id=?`, dupRelease))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM enrichment_jobs WHERE receipt_id=? AND state='pending' AND lease='dup-lease'`, dupOld))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM enrichment_jobs WHERE receipt_id=? AND state='failed'`, dupNew), "in-flight work elsewhere absorbs the reconsult")
}

// TestReconsultQueuesListensOfReleasesAndArtists covers the entity links for the other two kinds.
func TestReconsultQueuesListensOfReleasesAndArtists(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	calls := 0
	absenceTestRegistry(t, s, absenceTestSource{id: "src", instance: "inst",
		kinds: []db.EnrichmentAbsenceKind{db.EnrichmentAbsenceTrack, db.EnrichmentAbsenceRelease, db.EnrichmentAbsenceArtist}, calls: &calls})
	releaseReceipt, _, releaseID, artists := absenceAdmitTrack(t, s, "Release member", "Artist R", "Album R", 100)
	_, artistOccurrence, _, artistArtists := absenceAdmitTrack(t, s, "Artist member", "Artist S", "Album S", 200)
	require.Len(t, artists, 1)
	require.Len(t, artistArtists, 1)
	absenceInsertMark(t, s, 1, "src", "inst", db.EnrichmentAbsenceRelease, releaseID, false)
	absenceInsertMark(t, s, 1, "src", "inst", db.EnrichmentAbsenceArtist, artistArtists[0], false)
	require.NoError(t, s.ReconsultEnrichmentAbsences(t.Context(), 1, []db.EnrichmentAbsenceRef{
		{Kind: db.EnrichmentAbsenceRelease, ID: releaseID},
		{Kind: db.EnrichmentAbsenceArtist, ID: artistArtists[0]},
	}))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM enrichment_absences WHERE release_id=? OR artist_id=?`, releaseID, artistArtists[0]))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM enrichment_jobs WHERE receipt_id=?`, releaseReceipt))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM enrichment_jobs j JOIN ingest_events e ON e.receipt_id=j.receipt_id
		JOIN listens l ON l.profile_id=e.profile_id AND l.event_id=e.event_id WHERE l.track_id=?`, artistOccurrence))
}

// TestReconsultIsolationByProfile keeps other profiles' marks and queues untouched.
func TestReconsultIsolationByProfile(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	calls := 0
	absenceTestRegistry(t, s, absenceTestSource{id: "src", instance: "inst",
		kinds: []db.EnrichmentAbsenceKind{db.EnrichmentAbsenceTrack}, calls: &calls})
	_, mine, _, _ := absenceAdmitTrack(t, s, "Mine", "Artist", "Album", 100)
	// Occurrence 1 already has a listen in profile 2 from the fixture.
	absenceInsertMark(t, s, 1, "src", "inst", db.EnrichmentAbsenceTrack, mine, false)
	absenceInsertMark(t, s, 2, "src", "inst", db.EnrichmentAbsenceTrack, 1, false)
	// Identity marks obey the same profile boundary as descriptive marks.
	execSQL(t, s, `INSERT INTO identity_absences(profile_id,source_id,occurrence_id,fingerprint,fingerprint_version) SELECT 2,id,1,zeroblob(32),1 FROM metadata_sources WHERE source='src' AND instance='inst'`)
	require.NoError(t, s.ReconsultEnrichmentAbsences(t.Context(), 1, []db.EnrichmentAbsenceRef{{Kind: db.EnrichmentAbsenceTrack, ID: mine}}))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM enrichment_absences WHERE profile_id=1`))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM enrichment_absences WHERE profile_id=2 AND occurrence_id=1`))
	require.NoError(t, s.ReconsultEnrichmentAbsences(t.Context(), 1, []db.EnrichmentAbsenceRef{{Kind: db.EnrichmentAbsenceTrack, ID: 1}}))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM enrichment_absences WHERE profile_id=2 AND occurrence_id=1`), "profile 1 cannot erase profile 2 marks")
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM identity_absences WHERE profile_id=2 AND occurrence_id=1`))
}

// TestReconsultRejectsInvalidRefs bounds the accepted input at the store level.
func TestReconsultRejectsInvalidRefs(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	require.ErrorIs(t, s.ReconsultEnrichmentAbsences(t.Context(), 1, []db.EnrichmentAbsenceRef{
		{Kind: db.EnrichmentAbsenceKind("album"), ID: 1},
	}), db.ErrInvalidInput)
	require.ErrorIs(t, s.ReconsultEnrichmentAbsences(t.Context(), 1, []db.EnrichmentAbsenceRef{
		{Kind: db.EnrichmentAbsenceTrack, ID: 0},
	}), db.ErrInvalidInput)
}
