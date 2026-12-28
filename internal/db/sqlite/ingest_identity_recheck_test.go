package sqlite

import (
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestPendingIdentityRecheck exercises edits, existing matches, and both original and updated decisions.
func TestPendingIdentityRecheck(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	ctx := t.Context()
	track := ingest.Snapshot{Title: "Song", Artist: "Artist", Release: "Edition A"}
	for i, album := range []string{"Edition A", "Edition B", "Different A", "Different B", "Foreign"} {
		item := track
		item.Release = album
		id := admitOccurrenceFixture(t, s, item, int64(100+i*100), "")
		resolveOccurrenceFixture(t, s, nil)
		requireReceiptState(t, s, id, "accepted")
	}
	editionA := scalar(t, s, "SELECT release_id FROM release_aliases WHERE alias='Edition A'")
	editionB := scalar(t, s, "SELECT release_id FROM release_aliases WHERE alias='Edition B'")
	execSQL(t, s, `UPDATE release_aliases SET alias='Shared' WHERE alias LIKE 'Edition %';
	   UPDATE release_aliases SET alias='Intrinsically tied' WHERE alias LIKE 'Different %'`)
	track.Release = "Shared"
	accepted := admitOccurrenceFixture(t, s, track, 1100, "")
	duplicate := admitOccurrenceFixture(t, s, track, 100, "")
	discarded := admitOccurrenceFixture(t, s, track, 1200, "")
	missing := track
	missing.Title = "Unheard"
	missingTrack := admitOccurrenceFixture(t, s, missing, 1300, "")
	tie := track
	tie.Release = "Intrinsically tied"
	stillTied := admitOccurrenceFixture(t, s, tie, 1400, "")
	other := track
	other.Title = " "
	otherReason := admitOccurrenceFixture(t, s, other, 1500, "")
	for range 6 {
		resolveOccurrenceFixture(t, s, nil)
	}
	for _, id := range []string{accepted, duplicate, discarded, missingTrack, stillTied, otherReason} {
		requireReceiptState(t, s, id, "pending_identity")
	}
	discard, err := s.IngestDiscardPreview(ctx, 1, discarded, 1)
	require.NoError(t, err)
	require.NoError(t, s.DiscardIngestPending(ctx, 1, 1, discarded, discard.Receipts[0].Digest))
	var snapshot string
	require.NoError(t, s.db.QueryRow("SELECT original_snapshot FROM ingest_events WHERE receipt_id=?", accepted).Scan(&snapshot))
	require.NoError(t, s.RecheckPendingIdentity(ctx, nil))
	requireReceiptState(t, s, accepted, "pending_identity")

	// A foreign alias on the wrong candidate must never win the recheck.
	execSQL(t, s, "INSERT INTO release_aliases VALUES(?, 'Private', 'ProfileImport:2', 0)", editionA)
	require.NoError(t, s.SaveAlbumAliases(ctx, int32(editionB), []string{"Renamed"}, "User"))

	require.NoError(t, s.SetPrimaryAlbumAlias(ctx, int32(editionB), "Renamed"))
	for range 2 {
		require.NoError(t, s.RecheckPendingIdentity(ctx, nil))
	}
	requireReceiptState(t, s, accepted, "accepted")
	requireReceiptState(t, s, duplicate, "duplicate")
	requireReceiptState(t, s, missingTrack, "accepted")
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events e JOIN occurrences o ON o.id=e.occurrence_id
		JOIN track_aliases a ON a.track_id=o.id
		WHERE e.receipt_id=? AND e.resolution_version=2 AND o.release_id=? AND a.alias='Unheard'`, missingTrack, editionA))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events e JOIN occurrences o ON o.id=e.occurrence_id
		WHERE e.receipt_id=? AND e.original_snapshot=? AND e.resolution_version=2 AND o.release_id=?`, accepted, snapshot, editionA))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_revisions WHERE receipt_id=? AND resolution_version=1
		AND reason_codes='["ambiguous_occurrence"]'`, accepted))
	require.Equal(t, 1, scalar(t, s, "SELECT count(*) FROM listens WHERE profile_id=1 AND listened_at=100"))
	require.Zero(t, scalar(t, s, "SELECT count(*) FROM ingest_events WHERE receipt_id=?", discarded))
	require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE receipt_id IN (?,?)
		AND state='pending_identity' AND resolution_version=1`, stillTied, otherReason))
	require.Equal(t, 1, scalar(t, s, "SELECT count(*) FROM track_aliases WHERE alias='Unheard'"))
	require.NoError(t, checkIntegrity(s.db))
}

// TestPendingIdentityRecheckReleaseMBID verifies catalog changes wake the worker and proof retains priority.
func TestPendingIdentityRecheckReleaseMBID(t *testing.T) {
	ctx := t.Context()
	s, err := NewInMemory()
	require.NoError(t, err)
	t.Cleanup(func() { s.Close(ctx) })
	seedIdentityHistory(t, s)
	require.NoError(t, s.SetIngestReview(ctx, 1, false))
	snapshot := ingest.Snapshot{Title: "Song", Artist: "Artist"}
	for i, name := range []string{"First", "Second"} {
		snapshot.Release = name
		id := admitOccurrenceFixture(t, s, snapshot, int64(100+i*100), "")
		resolveOccurrenceFixture(t, s, nil)
		requireReceiptState(t, s, id, "accepted")
	}
	first := scalar(t, s, "SELECT release_id FROM release_aliases WHERE alias='First'")
	second := scalar(t, s, "SELECT release_id FROM release_aliases WHERE alias='Second'")
	execSQL(t, s, "UPDATE release_aliases SET alias='Twin' WHERE alias IN ('First','Second')")
	select {
	case <-s.PendingIdentityWake():
	default:
		t.Fatal("alias edit did not schedule a recheck")
	}
	releaseID := uuid.New()
	snapshot.Release, snapshot.ReleaseMBID = "Twin", releaseID.String()
	id := admitOccurrenceFixture(t, s, snapshot, 1200, "")
	resolveOccurrenceFixture(t, s, nil)
	requireReceiptState(t, s, id, "pending_identity")
	// Image-only edits do not schedule a pass.
	execSQL(t, s, "UPDATE releases SET image_source='fixture' WHERE id=?", first)
	select {
	case <-s.PendingIdentityWake():
		t.Fatal("image edit scheduled an identity recheck")
	default:
	}
	require.NoError(t, s.UpdateAlbum(ctx, db.UpdateAlbumOpts{ID: int32(second), MusicBrainzID: releaseID}))
	select {
	case <-s.PendingIdentityWake():
	default:
		t.Fatal("release identity update did not schedule a recheck")
	}
	client := &occurrenceReleaseFixture{releases: map[uuid.UUID]*mbz.MusicBrainzRelease{
		releaseID: {ID: releaseID.String(), Title: "Twin"},
	}}
	require.NoError(t, s.RecheckPendingIdentity(ctx, client))
	requireReceiptState(t, s, id, "accepted")
	require.Equal(t, second, scalar(t, s, `SELECT o.release_id FROM ingest_events e JOIN occurrences o ON o.id=e.occurrence_id WHERE e.receipt_id=?`, id))
}

// TestPendingIdentityRecheckAfterAlbumMerge covers existing, missing and still ambiguous tracks.
func TestPendingIdentityRecheckAfterAlbumMerge(t *testing.T) {
	ctx := t.Context()
	s, err := NewInMemory()
	require.NoError(t, err)
	t.Cleanup(func() { s.Close(ctx) })
	seedIdentityHistory(t, s)
	require.NoError(t, s.SetIngestReview(ctx, 1, false))

	album := db.SaveAlbumOpts{Title: "Duplicate Album", ArtistIDs: []int32{1}}
	to, err := s.SaveAlbum(ctx, album)
	require.NoError(t, err)
	from, err := s.SaveAlbum(ctx, album)
	require.NoError(t, err)
	for _, item := range []struct {
		album int32
		title string
	}{{from.ID, "Known track"}, {from.ID, "Repeated track"}, {to.ID, "Repeated track"}} {
		_, err := s.SaveTrack(ctx, db.SaveTrackOpts{AlbumID: item.album, Title: item.title, ArtistIDs: []int32{1}})
		require.NoError(t, err)
	}
	album.Title = "Removed Album"
	removedA, err := s.SaveAlbum(ctx, album)
	require.NoError(t, err)
	removedB, err := s.SaveAlbum(ctx, album)
	require.NoError(t, err)

	receipts := make(map[string]string)
	for i, title := range []string{"Known track", "New track", "Repeated track", "Removed track"} {
		item := ingest.Snapshot{Title: title, Artist: "Artist", Release: "Duplicate Album"}
		if title == "New track" {
			item.DiscNumber, item.TrackNumber = 1, 2
		}
		if title == "Removed track" {
			item.Release = album.Title
		}
		id := admitOccurrenceFixture(t, s, item, int64(1100+i*100), "")
		resolveOccurrenceFixture(t, s, nil)
		requireReceiptState(t, s, id, "pending_identity")
		receipts[title] = id
	}

	require.NoError(t, s.DeleteAlbum(ctx, removedA.ID))
	require.NoError(t, s.DeleteAlbum(ctx, removedB.ID))
	select {
	case <-s.PendingIdentityWake():
	default:
	}
	require.NoError(t, s.MergeAlbums(ctx, from.ID, to.ID, false))
	select {
	case <-s.PendingIdentityWake():
	default:
		t.Fatal("album merge did not schedule a recheck")
	}
	require.NoError(t, s.RecheckPendingIdentity(ctx, nil))
	select {
	case <-s.PendingIdentityWake():
		t.Fatal("the new track alone scheduled another pass")
	default:
	}
	require.NoError(t, s.RecheckPendingIdentity(ctx, nil))

	for _, title := range []string{"Known track", "New track"} {
		id := receipts[title]
		requireReceiptState(t, s, id, "accepted")
		require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events e JOIN occurrences o ON o.id=e.occurrence_id
			WHERE e.receipt_id=? AND e.resolution_version=2 AND o.release_id=?`, id, to.ID))
	}
	for _, title := range []string{"Repeated track", "Removed track"} {
		id := receipts[title]
		requireReceiptState(t, s, id, "pending_identity")
		require.Equal(t, 1, scalar(t, s, "SELECT resolution_version FROM ingest_events WHERE receipt_id=?", id))
	}
	require.Equal(t, 1, scalar(t, s, "SELECT count(*) FROM track_aliases WHERE alias='New track'"))
	require.Equal(t, 1, scalar(t, s, "SELECT count(*) FROM releases WHERE id IN (?,?)", from.ID, to.ID))
	require.Zero(t, scalar(t, s, "SELECT count(*) FROM release_aliases WHERE alias='Removed Album'"))
}
