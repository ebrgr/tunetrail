package sqlite

import (
	"context"
	"database/sql"
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// standaloneOccurrence admits and resolves one release-less listen and returns its occurrence.
func standaloneOccurrence(t *testing.T, s *Sqlite, title, recording string, stamp int64, key string) int64 {
	t.Helper()
	receipt := admitOccurrenceFixture(t, s, ingest.Snapshot{Title: title, Artist: "Artist", Recording: recording}, stamp, key)
	resolveOccurrenceFixture(t, s, nil)
	requireReceiptState(t, s, receipt, "accepted")
	return int64(scalar(t, s, `SELECT occurrence_id FROM ingest_events WHERE receipt_id=?`, receipt))
}

// provenRelease returns a MusicBrainz fixture whose release proves fixtureRecording for title.
func provenRelease(title string) (*occurrenceReleaseFixture, ingest.Snapshot) {
	releaseID := uuid.New()
	track := mbz.MusicBrainzReleaseTrack{Title: title, Position: 1, ID: uuid.NewString()}
	track.Recording.ID = fixtureRecording
	client := &occurrenceReleaseFixture{releases: map[uuid.UUID]*mbz.MusicBrainzRelease{
		releaseID: {ID: releaseID.String(), Title: "Proof album", Media: []mbz.MusicBrainzMedium{{Position: 1, Tracks: []mbz.MusicBrainzReleaseTrack{track}}}},
	}}
	return client, ingest.Snapshot{Title: title, Artist: "Artist", Release: "Proof album", ReleaseMBID: releaseID.String(),
		Recording: fixtureRecording, TrackMBID: track.ID, DiscNumber: 1, TrackNumber: 1}
}

func recordingOf(t *testing.T, s *Sqlite, occurrence int64) int {
	t.Helper()
	return scalar(t, s, `SELECT recording_id FROM occurrences WHERE id=?`, occurrence)
}

// TestPromotionSeparatesUnprovenSiblings covers the case of the ISSUE-187 evaluation under rule R1:
// two different tracks declare the same MBID, then an album proves it for one of them.
func TestPromotionSeparatesUnprovenSiblings(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	songA := standaloneOccurrence(t, s, "Song A", fixtureRecording, 500, "a")
	songB := standaloneOccurrence(t, s, "Song B", fixtureRecording, 501, "b")
	require.Equal(t, recordingOf(t, s, songA), recordingOf(t, s, songB), "a shared declaration sums both tracks")
	execSQL(t, s, `INSERT INTO enrichment_absences(profile_id,source_id,occurrence_id) SELECT 1,id,? FROM metadata_sources LIMIT 1`, songB)

	client, item := provenRelease("Song A")
	proven := admitOccurrenceFixture(t, s, item, 600, "proof")
	resolveOccurrenceFixture(t, s, client)
	requireReceiptState(t, s, proven, "accepted")
	album := int64(scalar(t, s, `SELECT occurrence_id FROM ingest_events WHERE receipt_id=?`, proven))

	// The proven track and its equivalent standalone presentation keep the validated recording (187 point 3).
	require.Equal(t, recordingOf(t, s, album), recordingOf(t, s, songA))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM recordings WHERE id=? AND musicbrainz_id=? AND mbid_source='validated'`,
		recordingOf(t, s, album), fixtureRecording))
	// The different track leaves for a declared recording without MBID, with its listen and receipt.
	require.NotEqual(t, recordingOf(t, s, album), recordingOf(t, s, songB))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM recordings WHERE id=? AND musicbrainz_id IS NULL AND mbid_source='legacy_declared'`,
		recordingOf(t, s, songB)))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM listens WHERE track_id=?`, songB))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE occurrence_id=? AND recording_id=?`, songB, recordingOf(t, s, songB)))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_revisions WHERE reason_codes='["recording_reconciled"]'`))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM enrichment_absences WHERE occurrence_id=?`, songB))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM recording_moves`))
	// The player keeps declaring the MBID for Song B: the listen joins the separated occurrence.
	require.Equal(t, songB, standaloneOccurrence(t, s, "Song B", fixtureRecording, 650, "b-again"))
}

// TestPromotionOfExistingOccurrence applies R1 where an existing album occurrence is proven.
func TestPromotionOfExistingOccurrence(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	client, item := provenRelease("Song A")
	unproven := &occurrenceReleaseFixture{releases: map[uuid.UUID]*mbz.MusicBrainzRelease{}}
	first := admitOccurrenceFixture(t, s, item, 600, "unproven")
	resolveOccurrenceFixture(t, s, unproven)
	requireReceiptState(t, s, first, "accepted")
	album := int64(scalar(t, s, `SELECT occurrence_id FROM ingest_events WHERE receipt_id=?`, first))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM recordings WHERE id=? AND mbid_source='legacy_declared'`, recordingOf(t, s, album)))
	// A different track shares the declared recording, as an unproven declaration would.
	// Song B declared the same MBID, which R1 requires before separating it.
	songB := standaloneOccurrence(t, s, "Song B", fixtureRecording, 601, "b")
	emptied := recordingOf(t, s, songB)
	require.NoError(t, moveOccurrenceRecordingTx(t, s, songB, int64(emptied), int64(recordingOf(t, s, album))))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM recordings WHERE id=?`, emptied))

	again := admitOccurrenceFixture(t, s, item, 700, "proof")
	resolveOccurrenceFixture(t, s, client)
	requireReceiptState(t, s, again, "accepted")
	require.Equal(t, int(album), scalar(t, s, `SELECT occurrence_id FROM ingest_events WHERE receipt_id=?`, again))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM recordings WHERE id=? AND musicbrainz_id=? AND mbid_source='validated'`,
		recordingOf(t, s, album), fixtureRecording))
	require.NotEqual(t, recordingOf(t, s, album), recordingOf(t, s, songB))
}

func moveOccurrenceRecordingTx(t *testing.T, s *Sqlite, occurrence, from, to int64) error {
	t.Helper()
	return s.withIngestWriter(context.Background(), func(w *sql.Conn) error {
		return moveOccurrenceRecording(context.Background(), w, occurrence, from, to)
	})
}

// TestCorrectStandaloneRecordingMBID corrects and clears the MBID of a release-less occurrence.
func TestCorrectStandaloneRecordingMBID(t *testing.T) {
	ctx := context.Background()
	s := convertedOccurrenceFixture(t)
	wrong := "fa000000-0000-4000-8000-0000000000aa"
	song := standaloneOccurrence(t, s, "Song", wrong, 500, "song")
	other := standaloneOccurrence(t, s, "Other", fixtureRecording, 501, "other")
	execSQL(t, s, `INSERT INTO enrichment_absences(profile_id,source_id,occurrence_id) SELECT 1,id,? FROM metadata_sources LIMIT 1;
		INSERT INTO identity_absences SELECT 1,id,?,zeroblob(32),1 FROM metadata_sources LIMIT 1;
		DELETE FROM enrichment_jobs`, song, song)

	info, err := s.GetOccurrenceRecording(ctx, int32(song))
	require.NoError(t, err)
	require.Equal(t, db.OccurrenceRecording{MBID: wrong, Source: "legacy_declared", Standalone: true}, info)

	// An MBID of another recording is reported with a merge destination, never a UNIQUE failure.
	var taken *db.RecordingMBIDTakenError
	err = s.SetOccurrenceRecordingMBID(ctx, int32(song), uuid.MustParse(fixtureRecording))
	require.ErrorAs(t, err, &taken)
	require.ErrorIs(t, err, db.ErrConflict)
	require.Equal(t, int32(other), taken.Occurrence)

	// An earlier lookup stored the wrong MBID as a declaration for this occurrence.
	execSQL(t, s, `INSERT INTO metadata_values(profile_id,recording_id,occurrence_id,event_id,kind,value,instance,source,observed_at)
		SELECT 1,o.recording_id,o.id,l.event_id,'mbid',?,'https://musicbrainz.org','musicbrainz','2026-12-06'
		FROM occurrences o JOIN listens l ON l.track_id=o.id WHERE o.id=?`, wrong, song)
	corrected := uuid.New()
	require.NoError(t, s.SetOccurrenceRecordingMBID(ctx, int32(song), corrected))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM metadata_values WHERE occurrence_id=? AND value=?`, song, wrong))
	// The next lookup asks for the corrected MBID, not the one the receipt carried.
	lookup := ingest.Snapshot{Title: "Song", Artist: "Artist", Recording: wrong}
	claim := &enrichmentClaim{profile: 1, occurrence: song, recording: int64(recordingOf(t, s, song))}
	require.NoError(t, s.enrichmentKnownIDs(ctx, claim, &lookup, "https://musicbrainz.org"))
	require.Equal(t, corrected.String(), lookup.Recording)
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM recordings WHERE id=? AND musicbrainz_id=? AND mbid_source='legacy_declared'`,
		recordingOf(t, s, song), corrected.String()))
	// The correction frees a new lookup (decision-013).
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM enrichment_absences WHERE occurrence_id=?`, song))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM identity_absences WHERE occurrence_id=?`, song))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM enrichment_jobs j JOIN ingest_events e ON e.receipt_id=j.receipt_id
		WHERE e.occurrence_id=? AND j.state='pending'`, song))

	// The player keeps declaring the wrong MBID: the corrected occurrence still receives the listen.
	require.Equal(t, song, standaloneOccurrence(t, s, "Song", wrong, 502, "stale"))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM recordings WHERE musicbrainz_id=?`, wrong))

	require.NoError(t, s.SetOccurrenceRecordingMBID(ctx, int32(song), uuid.Nil))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM recordings WHERE id=? AND musicbrainz_id IS NULL`, recordingOf(t, s, song)))
	require.Equal(t, song, standaloneOccurrence(t, s, "Song", wrong, 503, "stale-again"))

	// Shared recordings and album tracks are refused.
	require.NoError(t, s.MergeTracks(ctx, int32(other), int32(song)))
	require.ErrorIs(t, s.SetOccurrenceRecordingMBID(ctx, int32(song), uuid.New()), db.ErrConflict)
	require.ErrorIs(t, s.SetOccurrenceRecordingMBID(ctx, 1, uuid.New()), db.ErrInvalidInput)
	require.ErrorIs(t, s.SetOccurrenceRecordingMBID(ctx, 9999, uuid.New()), db.ErrNotFound)
}

// TestSplitOccurrencePlan separates one occurrence from a shared recording with a reviewed plan.
func TestSplitOccurrencePlan(t *testing.T) {
	ctx := context.Background()
	s := convertedOccurrenceFixture(t)
	songA := standaloneOccurrence(t, s, "Song A", fixtureRecording, 500, "a")
	songB := standaloneOccurrence(t, s, "Song B", fixtureRecording, 501, "b")
	shared := recordingOf(t, s, songA)
	execSQL(t, s, `INSERT INTO enrichment_absences(profile_id,source_id,occurrence_id) SELECT 1,id,? FROM metadata_sources LIMIT 1;
		DELETE FROM enrichment_jobs`, songB)
	events := scalar(t, s, `SELECT count(*) FROM listens`)

	plan, err := s.PreviewCatalogMutation(ctx, db.CatalogPlan{Action: "split", Kind: "track", From: int32(songB)})
	require.NoError(t, err)
	require.Equal(t, fixtureRecording, plan.SourceMBID)
	require.Equal(t, []db.CatalogImpactProfile{{ID: 1, Name: "One", Listens: 1}}, plan.Profiles)
	require.Equal(t, []db.CatalogImpactProfile{{ID: 1, Name: "One", Listens: 1}}, plan.DestinationProfiles)
	require.NoError(t, s.ApplyCatalogMutation(ctx, plan))

	require.Equal(t, shared, recordingOf(t, s, songA))
	require.NotEqual(t, shared, recordingOf(t, s, songB))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM recordings WHERE id=? AND musicbrainz_id IS NULL`, recordingOf(t, s, songB)))
	require.Equal(t, events, scalar(t, s, `SELECT count(*) FROM listens`))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE occurrence_id=? AND recording_id=?`, songB, recordingOf(t, s, songB)))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM enrichment_absences WHERE occurrence_id=?`, songB))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM enrichment_jobs j JOIN ingest_events e ON e.receipt_id=j.receipt_id
		WHERE e.occurrence_id=? AND j.state='pending'`, songB))

	// Nothing is left to split; album tracks and stale plans are refused.
	_, err = s.PreviewCatalogMutation(ctx, db.CatalogPlan{Action: "split", Kind: "track", From: int32(songB)})
	require.ErrorIs(t, err, db.ErrConflict)
	_, err = s.PreviewCatalogMutation(ctx, db.CatalogPlan{Action: "split", Kind: "track", From: 1})
	require.ErrorIs(t, err, db.ErrInvalidInput)
	require.ErrorIs(t, s.ApplyCatalogMutation(ctx, plan), db.ErrConflict)
}

// TestMergeAfterClearingMBID joins an occurrence to the recording that owns its corrected MBID.
func TestMergeAfterClearingMBID(t *testing.T) {
	ctx := context.Background()
	s := convertedOccurrenceFixture(t)
	wrong := "fa000000-0000-4000-8000-0000000000aa"
	song := standaloneOccurrence(t, s, "Song", wrong, 500, "song")
	owner := standaloneOccurrence(t, s, "Song (owner)", fixtureRecording, 501, "owner")
	original := recordingOf(t, s, song)

	_, err := s.PreviewCatalogMutation(ctx, db.CatalogPlan{Action: "merge", Kind: "track", From: 1, To: int32(song), ClearSourceMBID: true})
	require.ErrorIs(t, err, db.ErrInvalidInput, "only a standalone source has its own recording MBID")
	// Without clearing, two MBIDs cannot merge.
	plain, err := s.PreviewCatalogMutation(ctx, db.CatalogPlan{Action: "merge", Kind: "track", From: int32(song), To: int32(owner)})
	require.NoError(t, err)
	require.ErrorIs(t, s.ApplyCatalogMutation(ctx, plain), db.ErrConflict)

	plan, err := s.PreviewCatalogMutation(ctx, db.CatalogPlan{Action: "merge", Kind: "track", From: int32(song), To: int32(owner), ClearSourceMBID: true})
	require.NoError(t, err)
	require.NoError(t, s.ApplyCatalogMutation(ctx, plan))
	require.Equal(t, recordingOf(t, s, owner), recordingOf(t, s, song))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM recordings WHERE musicbrainz_id=?`, fixtureRecording))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM recordings WHERE musicbrainz_id=?`, wrong))

	// Undo returns the occurrence to its own recording, now without the wrong MBID.
	require.NoError(t, s.UndoTrackMerge(ctx, int32(song), int32(owner)))
	require.Equal(t, original, recordingOf(t, s, song))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM recordings WHERE id=? AND musicbrainz_id IS NULL`, original))
}

// TestSplitKeepsPendingReceiptConsistent resolves a receipt left pending on a separated occurrence.
func TestSplitKeepsPendingReceiptConsistent(t *testing.T) {
	ctx := context.Background()
	s := convertedOccurrenceFixture(t)
	require.NoError(t, s.SetIngestReview(ctx, 1, true))
	songA := standaloneOccurrence(t, s, "Song A", fixtureRecording, 500, "a")
	songB := standaloneOccurrence(t, s, "Song B", fixtureRecording, 501, "b")
	// The same listen again waits for a duplicate decision on Song B.
	pending := admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "Song B", Artist: "Artist", Recording: fixtureRecording}, 501, "again")
	resolveOccurrenceFixture(t, s, nil)
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE receipt_id=? AND state='pending_duplicate' AND occurrence_id=?`, pending, songB))

	plan, err := s.PreviewCatalogMutation(ctx, db.CatalogPlan{Action: "split", Kind: "track", From: int32(songB)})
	require.NoError(t, err)
	require.NoError(t, s.ApplyCatalogMutation(ctx, plan))
	require.NotEqual(t, recordingOf(t, s, songA), recordingOf(t, s, songB))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE receipt_id=? AND recording_id=?`, pending, recordingOf(t, s, songB)))

	var event string
	require.NoError(t, s.db.QueryRow(`SELECT event_id FROM listens WHERE track_id=?`, songB).Scan(&event))
	version := int64(scalar(t, s, `SELECT resolution_version FROM ingest_events WHERE receipt_id=?`, pending))
	require.NoError(t, s.ResolveIngestReview(ctx, 1, 1, db.IngestReviewDecision{Receipt: pending, Candidate: event, Value: "same", Version: version}))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE receipt_id=? AND state='duplicate' AND recording_id=?`, pending, recordingOf(t, s, songB)))
}

// TestPromotionKeepsEditorialMerge keeps a sibling joined by an administrator's merge: R1 separates
// only siblings whose own receipts declared the proven MBID.
func TestPromotionKeepsEditorialMerge(t *testing.T) {
	ctx := context.Background()
	s := convertedOccurrenceFixture(t)
	client, item := provenRelease("Song A")
	unproven := &occurrenceReleaseFixture{releases: map[uuid.UUID]*mbz.MusicBrainzRelease{}}
	first := admitOccurrenceFixture(t, s, item, 600, "unproven")
	resolveOccurrenceFixture(t, s, unproven)
	album := int64(scalar(t, s, `SELECT occurrence_id FROM ingest_events WHERE receipt_id=?`, first))
	remaster := standaloneOccurrence(t, s, "Song A - 2011 Remaster", "", 601, "remaster")
	require.NoError(t, s.MergeTracks(ctx, int32(remaster), int32(album)))
	require.Equal(t, recordingOf(t, s, album), recordingOf(t, s, remaster))

	again := admitOccurrenceFixture(t, s, item, 700, "proof")
	resolveOccurrenceFixture(t, s, client)
	requireReceiptState(t, s, again, "accepted")
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM recordings WHERE id=? AND musicbrainz_id=? AND mbid_source='validated'`,
		recordingOf(t, s, album), fixtureRecording))
	require.Equal(t, recordingOf(t, s, album), recordingOf(t, s, remaster), "the editorial merge survives the proof")
}

// TestUnknownMBIDKeepsOwnRecording keeps a new version apart: an MBID unknown to the catalog creates
// its own recording even when a release-less track with the same title and artist has another MBID.
func TestUnknownMBIDKeepsOwnRecording(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	studio := standaloneOccurrence(t, s, "Song", fixtureRecording, 500, "studio")
	live := "fa000000-0000-4000-8000-0000000000dd"
	other := standaloneOccurrence(t, s, "Song", live, 501, "live")
	require.NotEqual(t, studio, other)
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM recordings WHERE id=? AND musicbrainz_id=?`, recordingOf(t, s, other), live))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM recordings WHERE id=? AND musicbrainz_id=?`, recordingOf(t, s, studio), fixtureRecording))
}
