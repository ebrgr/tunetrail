package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

const fixtureRecording = "fa000000-0000-4000-8000-000000000001"

type occurrenceReleaseFixture struct {
	mbz.MbzErrorCaller
	releases   map[uuid.UUID]*mbz.MusicBrainzRelease
	recordings map[uuid.UUID]*mbz.MusicBrainzTrack
}

func (m occurrenceReleaseFixture) GetRelease(_ context.Context, id uuid.UUID) (*mbz.MusicBrainzRelease, error) {
	return m.releases[id], nil
}

func (m occurrenceReleaseFixture) GetTrack(_ context.Context, id uuid.UUID) (*mbz.MusicBrainzTrack, error) {
	return m.recordings[id], nil
}

// convertedOccurrenceFixture is a current database with history from before any receipt and review off for
// the first profile.
// It uses a copied database; a test about locks, a full disk or write times takes migratedOccurrenceFixture.
func convertedOccurrenceFixture(t *testing.T) *Sqlite {
	t.Helper()
	s, _ := copiedDB(t)
	return seedOccurrences(t, s)
}

// migratedOccurrenceFixture is the same store on a database built by the real migrations.
func migratedOccurrenceFixture(t *testing.T) *Sqlite {
	t.Helper()
	s, _, _ := migrationDB(t, currentSchemaVersion)
	return seedOccurrences(t, s)
}

func seedOccurrences(t *testing.T, s *Sqlite) *Sqlite {
	t.Helper()
	seedIdentityHistory(t, s)
	require.NoError(t, s.SetIngestReview(t.Context(), 1, false))
	return s
}

func admitOccurrenceFixture(t *testing.T, s *Sqlite, snapshot ingest.Snapshot, stamp int64, key string) string {
	t.Helper()
	receipts, err := s.AdmitOccurrence(context.Background(), ingest.Batch{
		ProfileID: 1, Source: ingest.ShadowSourceListenBrainz, Operation: "single", ClientKey: key, ReceivedAt: time.Now(),
		Items: []ingest.Item{{ListenedAt: time.Unix(stamp, 0), Snapshot: snapshot}},
	})
	require.NoError(t, err)
	require.Len(t, receipts, 1)
	return receipts[0].ReceiptID
}

func resolveOccurrenceFixture(t *testing.T, s *Sqlite, client mbz.MusicBrainzCaller) {
	t.Helper()
	found, err := s.ResolveNextIngest(context.Background(), client)
	require.NoError(t, err)
	require.True(t, found)
}

// requireReceiptState checks a decided receipt and its history. An accepted receipt is its own record
// (ISSUE-204), so it holds the decision and has no automatic revision of it; other states keep theirs.
func requireReceiptState(t *testing.T, s *Sqlite, id, state string) {
	t.Helper()
	if state == "accepted" {
		require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events e WHERE e.receipt_id=? AND e.state=?
			AND e.rule_version='occurrence-v1' AND e.duplicate_decision='different' AND e.resolved_at IS NOT NULL
			AND json_array_length(e.reason_codes)=1 AND json_extract(e.evidence,'$.precision')=e.time_precision
			AND NOT EXISTS (SELECT 1 FROM ingest_revisions r WHERE (r.profile_id,r.receipt_id)=(e.profile_id,e.receipt_id)
				AND r.author='automatic' AND r.decision='different')`, id, state))
		return
	}
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events e JOIN ingest_revisions r USING(profile_id,receipt_id,resolution_version)
		WHERE e.receipt_id=? AND e.state=? AND e.rule_version='occurrence-v1' AND r.rule_version=e.rule_version`, id, state))
}

// TestOccurrenceResolverAB verifies shared recording identity and distinct visible A/B bridges.
func TestOccurrenceResolverAB(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		t.Run(map[bool]string{false: "A-first", true: "B-first"}[reverse], func(t *testing.T) {
			ctx := context.Background()
			s := migratedOccurrenceFixture(t)
			s.db.SetMaxOpenConns(2)
			client := &occurrenceReleaseFixture{releases: map[uuid.UUID]*mbz.MusicBrainzRelease{}}
			var snapshots []ingest.Snapshot
			for i, title := range []string{"Album A", "Album B"} {
				id := uuid.New()
				track := mbz.MusicBrainzReleaseTrack{Title: "Shared", Position: 1, ID: uuid.NewString()}
				track.Recording.ID = fixtureRecording
				client.releases[id] = &mbz.MusicBrainzRelease{ID: id.String(), Title: title, Media: []mbz.MusicBrainzMedium{{Position: 1, Tracks: []mbz.MusicBrainzReleaseTrack{track}}}}
				snapshots = append(snapshots, ingest.Snapshot{Title: "Shared", Artist: "Artist", Release: title, ReleaseMBID: id.String(),
					Recording: fixtureRecording, TrackMBID: track.ID, DiscNumber: 1, TrackNumber: 1, DurationMS: int64(i + 1)})
			}
			if reverse {
				snapshots[0], snapshots[1] = snapshots[1], snapshots[0]
			}
			first := admitOccurrenceFixture(t, s, snapshots[0], 100, "first")
			resolveOccurrenceFixture(t, s, client)
			second := admitOccurrenceFixture(t, s, snapshots[1], 100, "second")
			// Two independent workers contend for the next claim.
			var group sync.WaitGroup
			for range 2 {
				group.Go(func() {
					_, err := s.ResolveNextIngest(ctx, client)
					if err != nil {
						t.Error(err)
					}
				})
			}
			group.Wait()
			requireReceiptState(t, s, first, "accepted")
			requireReceiptState(t, s, second, "accepted")
			require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM recordings WHERE musicbrainz_id=? AND mbid_source='validated'`, fixtureRecording))
			require.Equal(t, 2, scalar(t, s, `SELECT count(DISTINCT o.release_id) FROM occurrences o JOIN recordings r ON r.id=o.recording_id
				JOIN tracks t ON t.id=o.legacy_track_id WHERE r.musicbrainz_id=?`, fixtureRecording))
			require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM listens WHERE origin='listenbrainz_api' AND listened_at=100`))
			require.Zero(t, scalar(t, s, `SELECT count(*) FROM recordings r WHERE NOT EXISTS (SELECT 1 FROM occurrences o WHERE o.recording_id=r.id)`))

			execSQL(t, s, `DELETE FROM tracks WHERE musicbrainz_id=?`, fixtureRecording)
			legacy, err := s.SaveTrack(ctx, db.SaveTrackOpts{RecordingMbzID: uuid.MustParse(fixtureRecording), AlbumID: 1, ArtistIDs: []int32{1}, Title: "Shared"})
			require.NoError(t, err)
			execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at) VALUES(2,?,160)`, legacy.ID)
			require.ErrorIs(t, s.UpdateTrack(ctx, db.UpdateTrackOpts{ID: legacy.ID, MusicBrainzID: uuid.New()}), db.ErrConflict)
			again := admitOccurrenceFixture(t, s, snapshots[1], 200, "after-delete")
			resolveOccurrenceFixture(t, s, client)
			requireReceiptState(t, s, again, "accepted")
			require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM recordings WHERE musicbrainz_id=?`, fixtureRecording))
		})
	}
}

// TestOccurrenceResolverIntro exercises positions, proof, ambiguity and source claims.
func TestOccurrenceResolverIntro(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	releaseID := uuid.New()
	tracks := []mbz.MusicBrainzReleaseTrack{{Title: "Intro", Position: 1, ID: uuid.NewString()}, {Title: "Intro", Position: 1, ID: uuid.NewString()}}
	for i := range tracks {
		tracks[i].Recording.ID = fixtureRecording
	}
	release := &mbz.MusicBrainzRelease{ID: releaseID.String(), Title: "Two discs",
		Media: []mbz.MusicBrainzMedium{{Position: 1, Tracks: tracks[:1]}, {Position: 2, Tracks: tracks[1:]}}}
	client := &occurrenceReleaseFixture{releases: map[uuid.UUID]*mbz.MusicBrainzRelease{releaseID: release}}
	snapshot := ingest.Snapshot{Title: "Intro", Artist: "Artist", Release: release.Title, ReleaseMBID: release.ID, Recording: fixtureRecording}
	for i, track := range tracks {
		item := snapshot
		item.DiscNumber, item.TrackNumber, item.TrackMBID = i+1, 1, track.ID
		id := admitOccurrenceFixture(t, s, item, 300, track.ID)
		resolveOccurrenceFixture(t, s, client)
		requireReceiptState(t, s, id, "accepted")
	}
	require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM occurrences WHERE track_mbid IS NOT NULL AND track_number=1`))
	for _, item := range []ingest.Snapshot{
		snapshot,
		{Title: "Intro", Artist: "Artist", Release: release.Title, DiscNumber: 2, TrackNumber: 1, TrackMBID: tracks[0].ID},
		{Title: "Intro", Artist: "Artist", Release: "Wrong album", TrackMBID: tracks[0].ID},
	} {
		id := admitOccurrenceFixture(t, s, item, 301, uuid.NewString())
		resolveOccurrenceFixture(t, s, nil)
		requireReceiptState(t, s, id, "pending_identity")
	}
	for _, position := range []int{1, 2} {
		item := ingest.Snapshot{Title: "Intro", Artist: "Artist", Release: "Provisional album", DiscNumber: 1, TrackNumber: position,
			Recording: uuid.NewString(), MBIDSource: "external-service", MBIDDeclaredAt: "2026-11-20T00:00:00Z"}
		id := admitOccurrenceFixture(t, s, item, 400, uuid.NewString())
		resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
		requireReceiptState(t, s, id, "accepted")
	}
	require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM occurrences o JOIN recordings r ON r.id=o.recording_id
		WHERE o.track_mbid IS NULL AND o.track_number IN (1,2) AND r.musicbrainz_id IS NULL`))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM outbox`))
}

// TestOccurrenceResolverOverlap times first visibility and preserves ambiguous imports.
func TestOccurrenceResolverOverlap(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	require.NoError(t, s.SetIngestReview(t.Context(), 1, true))
	snapshot := ingest.Snapshot{Title: "Track", Artist: "Artist", Release: "Album"}
	var elapsed time.Duration
	for i, stamp := range []int64{500, 501, 500} {
		batch := ingest.Batch{ProfileID: 1, Source: ingest.ShadowSourceFile, FileFormat: "lastfm", Operation: "import",
			FileDigest: ingest.Digest([]byte(uuid.NewString())),
			ReceivedAt: time.Now(), Items: []ingest.Item{{ListenedAt: time.Unix(stamp, 0), Snapshot: snapshot}}}
		items, err := s.AdmitOccurrence(context.Background(), batch)
		require.NoError(t, err)
		began := time.Now()
		resolveOccurrenceFixture(t, s, nil)
		elapsed += time.Since(began)
		state := "pending_duplicate"
		if i == 0 {
			state = "accepted"
			t.Logf("first admitted listen visible after %s", time.Since(began))
		}
		requireReceiptState(t, s, items[0].ReceiptID, state)
	}
	t.Logf("three resolver calls: %s; two pending out of three", elapsed)
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM listens WHERE origin='lastfm_import'`))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE state='pending_duplicate' AND reason_codes='["legacy_identity_collision"]' AND json_extract(evidence,'$.candidates[0]') LIKE 'event:%'`))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM outbox`))
}

// TestOccurrenceResolverRecovery proves stale claims and failed commits leave no catalog data.
func TestOccurrenceResolverRecovery(t *testing.T) {
	ctx := context.Background()
	s := convertedOccurrenceFixture(t)
	snapshot := ingest.Snapshot{Title: "Never residual", Artist: "New artist", Release: "New release"}
	id := admitOccurrenceFixture(t, s, snapshot, 800, "durable")
	receipt, _, _, err := s.claimNextIngest(ctx)
	require.NoError(t, err)
	receipt.snapshot, receipt.unix = snapshot, 800
	execSQL(t, s, `UPDATE ingest_events SET work_version=work_version+1,lease_owner=NULL,lease_until=NULL WHERE receipt_id=?`, id)
	require.NoError(t, s.finishOccurrence(ctx, receipt, occurrenceProof{}))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM release_aliases WHERE alias='New release'`))
	execSQL(t, s, `CREATE TABLE occurrence_commit_failure (profile INTEGER REFERENCES listening_profiles(id) DEFERRABLE INITIALLY DEFERRED);
		CREATE TRIGGER occurrence_commit_failure_inject AFTER UPDATE OF state ON ingest_events WHEN NEW.state='accepted'
		BEGIN INSERT INTO occurrence_commit_failure VALUES(-1); END`)
	found, err := s.ResolveNextIngest(ctx, nil)
	require.True(t, found)
	var unavailable *ingest.ErrUnavailable
	require.ErrorAs(t, err, &unavailable)
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM release_aliases WHERE alias='New release'`))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM listens WHERE listened_at=800`))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE receipt_id=? AND state='retryable'`, id))
	execSQL(t, s, `DROP TRIGGER occurrence_commit_failure_inject;
		UPDATE ingest_events SET next_attempt_at=0 WHERE receipt_id=?`, id)
	resolveOccurrenceFixture(t, s, nil)
	requireReceiptState(t, s, id, "accepted")
}

// TestOccurrenceResolverStandalone persists a new declared recording without an album.
func TestOccurrenceResolverStandalone(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	item := ingest.Snapshot{Title: "Solo", ArtistNames: []string{"A", "B"}, Recording: fixtureRecording}
	id := admitOccurrenceFixture(t, s, item, 901, "standalone")
	resolveOccurrenceFixture(t, s, nil)
	requireReceiptState(t, s, id, "accepted")
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM occurrences WHERE release_id IS NULL AND legacy_track_id IS NULL AND presented_title='Solo'`))
	require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM occurrence_credits`))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM recordings r JOIN occurrences o ON o.recording_id=r.id
		WHERE o.presented_title='Solo' AND r.musicbrainz_id=? AND r.mbid_source='legacy_declared'`, fixtureRecording))
}

// TestOccurrenceProvisionalPromotion verifies that later proof keeps the original bridge and recording.
func TestOccurrenceProvisionalPromotion(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	item := ingest.Snapshot{Title: "Shared", Artist: "Artist", Release: "Provisional", DiscNumber: 1, TrackNumber: 1}
	original := admitOccurrenceFixture(t, s, item, 1000, "provisional")
	resolveOccurrenceFixture(t, s, nil)
	requireReceiptState(t, s, original, "accepted")

	releaseID := uuid.New()
	track := mbz.MusicBrainzReleaseTrack{Title: item.Title, Position: 1, ID: uuid.NewString()}
	track.Recording.ID = fixtureRecording
	client := &occurrenceReleaseFixture{releases: map[uuid.UUID]*mbz.MusicBrainzRelease{
		releaseID: {ID: releaseID.String(), Title: item.Release, Media: []mbz.MusicBrainzMedium{{Position: 1, Tracks: []mbz.MusicBrainzReleaseTrack{track}}}},
	}}
	item.Recording, item.ReleaseMBID, item.TrackMBID = fixtureRecording, releaseID.String(), track.ID
	proven := admitOccurrenceFixture(t, s, item, 1010, "proven")
	resolveOccurrenceFixture(t, s, client)
	requireReceiptState(t, s, proven, "accepted")
	require.Equal(t, 1, scalar(t, s, `SELECT count(DISTINCT occurrence_id) FROM ingest_events WHERE receipt_id IN (?,?)`, original, proven))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM occurrences o JOIN recordings r ON r.id=o.recording_id
		WHERE o.track_mbid=? AND r.musicbrainz_id=? AND r.mbid_source='validated'`, track.ID, fixtureRecording))
}

// TestOccurrenceAliasCredits keeps the first artist primary when its aliases repeat.
func TestOccurrenceAliasCredits(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	execSQL(t, s, `INSERT INTO artist_aliases VALUES(1,'Artist alias','Fixture',0);
		INSERT INTO artists(id) VALUES(2);
		INSERT INTO artist_aliases VALUES(2,'Guest','Fixture',1)`)
	item := ingest.Snapshot{Title: "One", Release: "Alias album", ArtistNames: []string{"Artist", "Guest", "Artist alias"}}
	for i, title := range []string{"One", "Two"} {
		item.Title = title
		id := admitOccurrenceFixture(t, s, item, int64(1200+i), "aliases-"+title)
		resolveOccurrenceFixture(t, s, nil)
		requireReceiptState(t, s, id, "accepted")
	}
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM release_aliases WHERE alias='Alias album'`))
	require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM artist_tracks at JOIN track_aliases t ON t.track_id=at.track_id
		WHERE t.alias IN ('One','Two') AND at.artist_id=1 AND at.is_primary=1`))
	require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM artist_releases a JOIN release_aliases r USING(release_id) WHERE r.alias='Alias album'`))
}

// TestOccurrenceOriginGuard permits duplicates from other writers but rejects false origins on acceptance.
func TestOccurrenceOriginGuard(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at,event_id,origin) VALUES(1,1,1300,'file-event','lastfm_import')`)
	item := ingest.Snapshot{Title: "Intro", Artist: "Artist", Release: "Album"}
	for _, query := range []string{`SELECT event_id FROM listens WHERE profile_id=1 AND track_id=1 AND listened_at=42`, `SELECT event_id FROM listens WHERE event_id='file-event'`} {
		id := admitOccurrenceFixture(t, s, item, 1301, uuid.NewString())
		update := `UPDATE ingest_events SET state=?,identity_status='resolved',resolution_version=1,event_id=(` + query + `),
			occurrence_id=1,recording_id=(SELECT recording_id FROM occurrences WHERE id=1),resolved_at=1 WHERE receipt_id=?`
		_, err := s.db.Exec(update, "accepted", id)
		require.ErrorContains(t, err, "link origin conflicts")
		execSQL(t, s, update, "duplicate", id)
	}
	require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE state='duplicate'`))

	// Each source and file format accepts only its own origin, on insert and on update.
	formats := []struct{ source, format, origin string }{
		{"listenbrainz", "", "listenbrainz_api"}, {"file", "listenbrainz", "listenbrainz_import"}, {"file", "koito", "native_import"},
		{"file", "lastfm", "lastfm_import"}, {"file", "spotify", "spotify_import"}, {"file", "maloja", "maloja_import"},
	}
	execSQL(t, s, `INSERT INTO integrations(id,profile_id,source_type,created_at) VALUES('guard',1,'file',0)`)
	const insert = `INSERT INTO ingest_events(receipt_id,profile_id,source_instance_id,schema_version,source_type,adapter_version,batch_id,item_ordinal,
		operation,received_at,time_precision,time_semantics,original_snapshot,snapshot_digest,digest_version,file_format,format_version,file_digest,
		state,identity_status,resolved_at,resolution_version,event_id,occurrence_id,recording_id)
		SELECT ?,1,'guard',1,?,'1',?,0,'import',0,'second','start','{}','digest','1',nullif(?,''),CASE WHEN ?<>'' THEN '1' END,
			CASE WHEN ?<>'' THEN printf('%064d',?) END,'accepted','resolved',1,1,?,1,(SELECT recording_id FROM occurrences WHERE id=1)`
	for i, own := range formats {
		for j, listen := range formats {
			id := fmt.Sprintf("guard-%d-%d", i, j)
			execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at,event_id,origin) VALUES(1,1,?,?,?)`, 5000+i*10+j, id, listen.origin)
			_, err := s.db.Exec(insert, id, own.source, id, own.format, own.format, own.format, i*10+j, id)
			if own.origin != listen.origin {
				require.ErrorContains(t, err, "link origin conflicts", id)
				continue
			}
			require.NoError(t, err, id)
			// Rewriting an accepted link keeps passing, and moving it to a foreign origin does not.
			execSQL(t, s, `UPDATE ingest_events SET state=state,event_id=event_id WHERE receipt_id=?`, id)
			_, err = s.db.Exec(`UPDATE ingest_events SET event_id='file-event',resolution_version=2 WHERE receipt_id=?`, id)
			if own.origin != "lastfm_import" {
				require.ErrorContains(t, err, "link origin conflicts", id)
			} else {
				require.NoError(t, err, id)
			}
		}
	}
}

// TestOccurrenceProofRedirects distinguishes canonical IDs, missing proof and conflicting recordings.
func TestOccurrenceProofRedirects(t *testing.T) {
	request, canonical, recording := uuid.New(), uuid.New(), uuid.New()
	track := mbz.MusicBrainzReleaseTrack{Title: "Song", ID: uuid.NewString(), Position: 1}
	track.Recording.ID = fixtureRecording
	release := &mbz.MusicBrainzRelease{ID: canonical.String(), Title: "Album", Media: []mbz.MusicBrainzMedium{{Position: 1, Tracks: []mbz.MusicBrainzReleaseTrack{track}}}}
	client := &occurrenceReleaseFixture{releases: map[uuid.UUID]*mbz.MusicBrainzRelease{request: release},
		recordings: map[uuid.UUID]*mbz.MusicBrainzTrack{recording: {ID: fixtureRecording}}}
	item := ingest.Snapshot{Title: track.Title, Artist: "Artist", Release: release.Title, ReleaseMBID: request.String(), Recording: recording.String(), TrackMBID: track.ID}
	proof := verifyOccurrence(context.Background(), item, client)
	require.False(t, proof.conflict)
	require.Equal(t, canonical.String(), proof.release)
	require.Equal(t, fixtureRecording, proof.recording)
	delete(client.recordings, recording)
	proof = verifyOccurrence(context.Background(), item, client)
	require.False(t, proof.conflict)
	require.True(t, proof.ignoreDeclaredRecording)
	require.Empty(t, proof.recording)
	client.recordings[recording] = &mbz.MusicBrainzTrack{ID: recording.String()}
	proof = verifyOccurrence(context.Background(), item, client)
	require.True(t, proof.conflict)
	require.Equal(t, recording.String(), proof.evidence.RecordingReturned)
	conflicted := convertedOccurrenceFixture(t)
	conflictID := admitOccurrenceFixture(t, conflicted, item, 1300, "recording-conflict")
	resolveOccurrenceFixture(t, conflicted, client)
	requireReceiptState(t, conflicted, conflictID, "pending_identity")
	require.Equal(t, 1, scalar(t, conflicted, `SELECT count(*) FROM ingest_events WHERE receipt_id=?
		AND json_extract(evidence,'$.musicbrainz.release_requested')=? AND json_extract(evidence,'$.musicbrainz.release_returned')=?
		AND json_extract(evidence,'$.musicbrainz.release_title')=? AND json_extract(evidence,'$.musicbrainz.recording_declared')=?
		AND json_extract(evidence,'$.musicbrainz.recording_returned')=? AND json_extract(evidence,'$.musicbrainz.track_recording')=?
		AND json_extract(evidence,'$.musicbrainz.track_declared')=? AND json_extract(evidence,'$.musicbrainz.track_returned')=?`,
		conflictID, request.String(), canonical.String(), release.Title, recording.String(), recording.String(), fixtureRecording, track.ID, track.ID))
	item.Release = "Presented album"
	s := convertedOccurrenceFixture(t)
	// The raw track ID already exists under a different album and must not steer metadata fallback.
	execSQL(t, s, `UPDATE occurrences SET track_mbid=? WHERE id=1`, track.ID)
	id := admitOccurrenceFixture(t, s, item, 1300, "title-disagreement")
	resolveOccurrenceFixture(t, s, client)
	requireReceiptState(t, s, id, "accepted")
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE receipt_id=?
		AND json_extract(evidence,'$.musicbrainz.release_title_differs')=1
		AND json_extract(evidence,'$.musicbrainz.release_returned')=?`, id, canonical.String()))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM release_aliases a JOIN releases r ON r.id=a.release_id
		WHERE a.alias='Presented album' AND r.musicbrainz_id IS NULL`))
}

// TestOccurrenceExternalRecordingClaim preserves the validated recording on a conflicting service hint.
func TestOccurrenceExternalRecordingClaim(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	execSQL(t, s, `INSERT INTO release_aliases VALUES(1,'Album','Fixture',1);
		UPDATE recordings SET musicbrainz_id=?,mbid_source='validated' WHERE id=(SELECT recording_id FROM occurrences WHERE id=1);
		UPDATE track_aliases SET alias='Single song' WHERE track_id=1 AND is_primary=1`, fixtureRecording)
	item := ingest.Snapshot{Title: "Single song", Artist: "Artist", Release: "Album", Recording: uuid.NewString(),
		MBIDSource: "external-service", MBIDDeclaredAt: "2026-11-20T00:00:00Z"}
	id := admitOccurrenceFixture(t, s, item, 1400, "external-hint")
	resolveOccurrenceFixture(t, s, nil)
	requireReceiptState(t, s, id, "accepted")
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events e JOIN recordings r ON r.id=e.recording_id
		WHERE e.receipt_id=? AND e.occurrence_id=1 AND r.musicbrainz_id=?
		AND json_extract(e.original_snapshot,'$.mbid_source')='external-service'`, id, fixtureRecording))
	item.MBIDSource = ""
	id = admitOccurrenceFixture(t, s, item, 1410, "source-contradiction")
	resolveOccurrenceFixture(t, s, nil)
	requireReceiptState(t, s, id, "pending_identity")
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE receipt_id=? AND json_extract(evidence,'$.candidates[0]')='occurrence:1'`, id))
}

// TestOccurrenceProvenTrackDisambiguatesRelease uses the proof before the raw track claim.
func TestOccurrenceProvenTrackDisambiguatesRelease(t *testing.T) {
	ctx := context.Background()
	s := convertedOccurrenceFixture(t)
	proven := uuid.NewString()
	execSQL(t, s, `INSERT INTO releases(id) VALUES(2);
		INSERT INTO release_aliases VALUES(1,'Same album','Fixture',1),(2,'Same album','Fixture',1);
		INSERT INTO artist_releases VALUES(1,2,1);
		UPDATE occurrences SET track_mbid=? WHERE id=1`, proven)
	require.NoError(t, s.withIngestWriter(ctx, func(tx *sql.Conn) error {
		match, candidates, err := resolveOccurrence(ctx, tx, ingest.Snapshot{Title: "Intro", Artist: "Artist", Release: "Same album", TrackMBID: uuid.NewString()},
			occurrenceProof{track: proven})
		require.NoError(t, err)
		require.Empty(t, candidates)
		require.EqualValues(t, 1, match.id)
		return nil
	}))
}

// TestOccurrenceWriteConflicts reports a shared recording identifier as a typed administrative conflict.
func TestOccurrenceWriteConflicts(t *testing.T) {
	ctx := context.Background()
	s, _, _ := migrationDB(t, currentSchemaVersion)
	seedIdentityHistory(t, s)
	execSQL(t, s, `UPDATE recordings SET musicbrainz_id=?,mbid_source='validated' WHERE id=(SELECT recording_id FROM occurrences WHERE id=1)`, fixtureRecording)
	err := s.UpdateTrack(ctx, db.UpdateTrackOpts{ID: 70, MusicBrainzID: uuid.MustParse(fixtureRecording)})
	require.ErrorIs(t, err, db.ErrConflict)
	require.ErrorContains(t, err, "recordings.musicbrainz_id")
}

// TestAlbumMergeWithIngestReceipt covers a receipt resolved after the merge was reviewed.
func TestAlbumMergeWithIngestReceipt(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	ctx := t.Context()
	sourceImage, destinationImage := uuid.NewString(), uuid.NewString()
	execSQL(t, s, `INSERT INTO releases(id,image) VALUES(2,?);
		UPDATE releases SET image=? WHERE id=1;
		INSERT INTO release_aliases VALUES(1,'Album','Fixture',1)`, destinationImage, sourceImage)
	plan, err := s.PreviewCatalogMutation(ctx, db.CatalogPlan{Action: "merge", Kind: "album", From: 1, To: 2, ReplaceImage: true})
	require.NoError(t, err)

	id := admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "New track", Artist: "Artist", Release: "Album"}, 1600, "album-merge")
	resolveOccurrenceFixture(t, s, nil)
	requireReceiptState(t, s, id, "accepted")
	require.Equal(t, 1, scalar(t, s, `SELECT o.release_id FROM ingest_events e
		JOIN occurrences o ON o.id=e.occurrence_id WHERE e.receipt_id=?`, id))

	require.False(t, plan.AlbumMergeLinkedReceipts)
	blocked, err := s.PreviewCatalogMutation(ctx, plan)
	require.NoError(t, err)
	require.True(t, blocked.AlbumMergeLinkedReceipts)
	require.True(t, blocked.AlbumMergeReversible)
	// Once the destination also has a receipt, neither direction works.
	execSQL(t, s, `INSERT INTO release_aliases VALUES(2,'Other album','Fixture',1);
		INSERT INTO artist_releases(artist_id,release_id,is_primary) SELECT DISTINCT artist_id,2,1 FROM artist_tracks WHERE track_id=70`)
	other := admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "Other track", Artist: "Artist", Release: "Other album"}, 1700, "album-merge-destination")
	resolveOccurrenceFixture(t, s, nil)
	require.Equal(t, 2, scalar(t, s, `SELECT o.release_id FROM ingest_events e
		JOIN occurrences o ON o.id=e.occurrence_id WHERE e.receipt_id=?`, other))
	blocked, err = s.PreviewCatalogMutation(ctx, plan)
	require.NoError(t, err)
	require.True(t, blocked.AlbumMergeLinkedReceipts)
	require.False(t, blocked.AlbumMergeReversible)
	require.ErrorIs(t, s.ApplyCatalogMutation(ctx, plan), db.ErrAlbumMergeLinkedReceipts)
	require.ErrorIs(t, s.ApplyCatalogMutation(ctx, blocked), db.ErrAlbumMergeLinkedReceipts)
	require.ErrorIs(t, s.MergeAlbums(ctx, 1, 2, true), db.ErrAlbumMergeLinkedReceipts)
	var cover string
	require.NoError(t, s.db.QueryRowContext(ctx, `SELECT image FROM releases WHERE id=2`).Scan(&cover))
	require.Equal(t, destinationImage, cover)
	require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM releases WHERE id IN (1,2)`))
	require.Equal(t, 1, scalar(t, s, `SELECT release_id FROM tracks WHERE id=70`))
	requireReceiptState(t, s, id, "accepted")
	assertForeignKeys(t, s)
}

// TestOccurrenceLinkedReleaseGuard rejects merge reassignment and permits release deletion.
func TestOccurrenceLinkedReleaseGuard(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	item := ingest.Snapshot{Title: "Track", Artist: "Artist", Release: "Bound release"}
	id := admitOccurrenceFixture(t, s, item, 1600, "release-guard")
	resolveOccurrenceFixture(t, s, nil)
	requireReceiptState(t, s, id, "accepted")
	release := scalar(t, s, `SELECT release_id FROM release_aliases WHERE alias='Bound release'`)
	_, err := s.db.ExecContext(t.Context(), `UPDATE tracks SET release_id=1 WHERE release_id=?`, release)
	require.ErrorContains(t, err, "Cannot move release")
	requireReceiptState(t, s, id, "accepted")
	execSQL(t, s, `DELETE FROM releases WHERE id=?`, release)
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE receipt_id=?`, id))
	require.NoError(t, checkIntegrity(s.db))
}

// TestOccurrenceLegacyUnpositionedCharacterization records how textual matching reuses a legacy bridge.
func TestOccurrenceLegacyUnpositionedCharacterization(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	execSQL(t, s, `DELETE FROM tracks WHERE id=70;
		INSERT INTO release_aliases VALUES(1,'Legacy album','Fixture',1)`)
	item := ingest.Snapshot{Title: "Intro", Artist: "Artist", Release: "Legacy album", TrackNumber: 1}
	// The legacy bridge has no position, so either asserted disc matches its text.
	for _, disc := range []int{1, 2} {
		item.DiscNumber = disc
		id := admitOccurrenceFixture(t, s, item, int64(1700+10*disc), uuid.NewString())
		resolveOccurrenceFixture(t, s, nil)
		requireReceiptState(t, s, id, "accepted")
		require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE receipt_id=? AND occurrence_id=1`, id))
	}
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM occurrences WHERE id=1 AND disc_number IS NULL AND track_number IS NULL`))
}

// TestOccurrenceReimportAfterDeletion recreates only missing ordinals in keyed API and file deliveries.
func TestOccurrenceReimportAfterDeletion(t *testing.T) {
	for _, source := range []string{ingest.ShadowSourceListenBrainz, ingest.ShadowSourceFile} {
		t.Run(source, func(t *testing.T) {
			ctx := context.Background()
			s := convertedOccurrenceFixture(t)
			batch := ingest.Batch{ProfileID: 1, Source: source, Operation: "import", ReceivedAt: time.Now(),
				Items: []ingest.Item{
					{Ordinal: 0, ListenedAt: time.Unix(1800, 0), Snapshot: ingest.Snapshot{Title: "A", Artist: "Artist", Release: "Album"}},
					{Ordinal: 1, ListenedAt: time.Unix(1820, 0), Snapshot: ingest.Snapshot{Title: "B", Artist: "Artist", Release: "Album"}},
				}}
			if source == ingest.ShadowSourceFile {
				batch.FileFormat, batch.FileDigest = "lastfm", ingest.Digest([]byte("file"))
			} else {
				batch.ClientKey = "batch"
			}
			first, err := s.AdmitOccurrence(ctx, batch)
			require.NoError(t, err)
			resolveOccurrenceFixture(t, s, nil)
			resolveOccurrenceFixture(t, s, nil)
			var track int32
			var oldEvent string
			require.NoError(t, s.db.QueryRow(`SELECT occurrence_id,event_id FROM ingest_events WHERE receipt_id=?`, first[0].ReceiptID).Scan(&track, &oldEvent))
			duplicate := admitOccurrenceFixture(t, s, batch.Items[0].Snapshot, 1800, "linked-duplicate")
			execSQL(t, s, `UPDATE ingest_events SET state='duplicate',identity_status='resolved',resolution_version=1,
				duplicate_decision='same',event_id=?,occurrence_id=?,recording_id=(SELECT recording_id FROM occurrences WHERE id=?),
				resolved_at=1 WHERE receipt_id=?`, oldEvent, track, track, duplicate)
			execSQL(t, s, `INSERT INTO ingest_revisions VALUES(1,?,1,'fixture','same','["fixture"]','{}','occurrence-v1',0)`, duplicate)
			require.NoError(t, s.DeleteListen(db.WithProfile(ctx, 1), track, time.Unix(1800, 0)))
			require.Zero(t, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE receipt_id=?`, duplicate))
			require.Zero(t, scalar(t, s, `SELECT count(*) FROM ingest_revisions WHERE receipt_id=?`, duplicate))
			require.Zero(t, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE receipt_id=?`, first[0].ReceiptID))
			require.Zero(t, scalar(t, s, `SELECT count(*) FROM ingest_revisions WHERE receipt_id=?`, first[0].ReceiptID))
			partial, err := s.AdmitOccurrence(ctx, batch)
			require.NoError(t, err)
			require.NotEqual(t, first[0].ReceiptID, partial[0].ReceiptID)
			require.Equal(t, first[1].ReceiptID, partial[1].ReceiptID)
			resolveOccurrenceFixture(t, s, nil)
			require.Zero(t, scalar(t, s, `SELECT count(*) FROM listens WHERE event_id=?`, oldEvent))
			require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM listens WHERE profile_id=1 AND listened_at IN (1800,1820)`))
			execSQL(t, s, `DELETE FROM listens WHERE profile_id=1 AND listened_at IN (1800,1820)`)
			full, err := s.AdmitOccurrence(ctx, batch)
			require.NoError(t, err)
			require.NotEqual(t, partial[0].ReceiptID, full[0].ReceiptID)
			require.NotEqual(t, partial[1].ReceiptID, full[1].ReceiptID)
		})
	}
}

// TestOccurrenceDiscardPending protects an active claim and releases the key after expiry.
func TestOccurrenceDiscardPending(t *testing.T) {
	ctx := t.Context()
	s := convertedOccurrenceFixture(t)
	now := time.Now()
	s.ingestClock = func() time.Time { return now }
	snapshot := ingest.Snapshot{Title: "Discarded", Artist: "Artist", Release: "Album"}
	id := admitOccurrenceFixture(t, s, snapshot, 1900, "discard")
	preview, err := s.IngestDiscardPreview(ctx, 1, id, 1)
	require.NoError(t, err)
	digest := preview.Receipts[0].Digest
	lease, _, _, err := s.claimNextIngest(ctx)
	require.NoError(t, err)
	require.Equal(t, id, lease.id)
	require.ErrorIs(t, s.DiscardIngestPending(ctx, 2, 7, id, digest), db.ErrNotFound)
	require.ErrorIs(t, s.DiscardIngestPending(ctx, 1, 7, id, digest), db.ErrConflict)
	now = now.Add(3 * time.Minute)
	require.ErrorIs(t, s.DiscardIngestPending(ctx, 1, 7, id, digest), db.ErrConflict)
	preview, err = s.IngestDiscardPreview(ctx, 1, id, 1)
	require.NoError(t, err)
	require.NoError(t, s.DiscardIngestPending(ctx, 1, 7, id, preview.Receipts[0].Digest))
	lease.snapshot = snapshot
	lease.unix = 1900
	require.NoError(t, s.finishOccurrence(ctx, lease, occurrenceProof{}))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM listens WHERE listened_at=1900`))
	require.NotEqual(t, id, admitOccurrenceFixture(t, s, snapshot, 1900, "discard"))
}

// TestExpandedSnapshotReplay replays a retry that carries more fields than the stored observation.
func TestExpandedSnapshotReplay(t *testing.T) {
	ctx := context.Background()
	s := convertedOccurrenceFixture(t)
	batch := ingest.Batch{ProfileID: 1, Source: ingest.ShadowSourceListenBrainz, Operation: "single", ClientKey: "stable", ReceivedAt: time.Now(),
		Items: []ingest.Item{{ListenedAt: time.Unix(1780000000, 0), Snapshot: ingest.Snapshot{Title: "Song", Artist: "Artist", Release: "Album"}}}}
	snapshot, digest := batch.Items[0].Encode()
	execSQL(t, s, `INSERT INTO integrations(id,profile_id,source_type,created_at) VALUES('listenbrainz:1',1,'listenbrainz',0);
		INSERT INTO ingest_events(receipt_id,profile_id,source_instance_id,schema_version,source_type,adapter_version,batch_id,
			item_ordinal,operation,received_at,time_precision,time_semantics,original_snapshot,snapshot_digest,digest_version,
			client_idempotency_key,batch_digest,state,identity_status,duplicate_decision,resolved_at,resolution_version,occurrence_id,recording_id,event_id)
		VALUES('old',1,'listenbrainz:1',1,'listenbrainz','1','seed',0,'single',0,'second','unknown',?,?,?,'stable','old',
			'duplicate','resolved','same',1,1,1,(SELECT recording_id FROM occurrences WHERE id=1),(SELECT event_id FROM listens WHERE profile_id=1 AND track_id=1 AND listened_at=42))`,
		string(snapshot), digest, ingest.DigestVersion)
	batch.Items[0].Snapshot.TrackNumber = 2
	for range 2 {
		results, err := s.AdmitOccurrence(ctx, batch)
		require.NoError(t, err)
		require.Len(t, results, 1)
		require.True(t, results[0].Replay)
		require.Equal(t, "old", results[0].ReceiptID)
	}
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE client_idempotency_key='stable'`))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_observations WHERE receipt_id='old' AND json_extract(original_snapshot,'$.track_number')=2`))
}

// TestOccurrenceReleaseProofCache reuses successful evidence and retries unavailable evidence.
func TestOccurrenceReleaseProofCache(t *testing.T) {
	var cache occurrenceReleaseCache
	id := uuid.New()
	calls := 0
	lookup := func(context.Context, uuid.UUID) (*mbz.MusicBrainzRelease, error) {
		calls++
		if calls == 1 {
			return nil, errors.New("fixture unavailable")
		}
		return &mbz.MusicBrainzRelease{ID: id.String()}, nil
	}
	_, err := cache.occurrenceReleaseLookup(context.Background(), id, lookup)
	require.Error(t, err)
	for range 2 {
		release, err := cache.occurrenceReleaseLookup(context.Background(), id, lookup)
		require.NoError(t, err)
		require.Equal(t, id.String(), release.ID)
	}
	require.Equal(t, 2, calls)
}

// TestProfileDeleteRemovesResolvedOccurrencePending releases the selected occurrence's pending key.
func TestProfileDeleteRemovesResolvedOccurrencePending(t *testing.T) {
	ctx := context.Background()
	s := convertedOccurrenceFixture(t)
	require.NoError(t, s.SetIngestReview(t.Context(), 1, true))
	snapshot := ingest.Snapshot{Title: "Profile delete", Artist: "Artist", Release: "Album"}
	accepted := admitOccurrenceFixture(t, s, snapshot, 2000, "accepted")
	resolveOccurrenceFixture(t, s, nil)
	pending := admitOccurrenceFixture(t, s, snapshot, 2000, "pending")
	resolveOccurrenceFixture(t, s, nil)
	requireReceiptState(t, s, pending, "pending_duplicate")
	var track int32
	var event string
	require.NoError(t, s.db.QueryRow(`SELECT occurrence_id,event_id FROM ingest_events WHERE receipt_id=?`, accepted).Scan(&track, &event))
	plan, err := s.PreviewProfileDelete(ctx, 1, "track", track)
	require.NoError(t, err)
	_, err = s.ApplyProfileDelete(ctx, plan)
	require.NoError(t, err)
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE receipt_id IN (?,?)`, accepted, pending))
	recreated := admitOccurrenceFixture(t, s, snapshot, 2000, "pending")
	require.NotEqual(t, pending, recreated)
	resolveOccurrenceFixture(t, s, nil)
	requireReceiptState(t, s, recreated, "accepted")
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM listens WHERE event_id=?`, event))
}

// TestOccurrenceStandaloneExactCredits guards against partial-credit matches and homonyms.
func TestOccurrenceStandaloneExactCredits(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	execSQL(t, s, `INSERT INTO artist_aliases VALUES(1,'Artist alias','Fixture',0)`)
	for i, item := range []ingest.Snapshot{
		{Title: "Solo", ArtistNames: []string{"Artist", "Guest"}},
		{Title: "Solo", ArtistNames: []string{"Artist alias", "Guest"}},
		{Title: "Solo", Artist: "Artist"},
		{Title: "Solo", Artist: "Other artist"},
		{Title: "Another", Artist: "Artist"},
	} {
		id := admitOccurrenceFixture(t, s, item, 2000+int64(i)*10, "")
		resolveOccurrenceFixture(t, s, nil)
		requireReceiptState(t, s, id, "accepted")
	}
	require.Equal(t, 4, scalar(t, s, `SELECT count(*) FROM occurrences WHERE release_id IS NULL`))
	require.Equal(t, 4, scalar(t, s, `SELECT count(DISTINCT recording_id) FROM occurrences WHERE release_id IS NULL`))
	require.Equal(t, 1, scalar(t, s, `SELECT count(DISTINCT track_id) FROM listens WHERE listened_at IN (2000,2010)`))

	execSQL(t, s, `INSERT INTO recordings DEFAULT VALUES;
		INSERT INTO occurrences(recording_id,presented_title) VALUES(last_insert_rowid(),'Solo');
		INSERT INTO occurrence_credits(occurrence_id,position,name) VALUES(last_insert_rowid(),0,'Artist');
		INSERT INTO listens(profile_id,track_id,listened_at) VALUES(1,(SELECT max(id) FROM occurrences),2040)`)
	// Two candidates already heard by the profile still require identity review.
	id := admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "Solo", Artist: "Artist"}, 2050, "")
	resolveOccurrenceFixture(t, s, nil)
	requireReceiptState(t, s, id, "pending_identity")
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE receipt_id=? AND reason_codes='["ambiguous_occurrence"]'`, id))
}

// TestOccurrenceStandaloneRecordingAndReaders checks known recordings, rankings and archive recovery.
func TestOccurrenceStandaloneRecordingAndReaders(t *testing.T) {
	ctx := db.WithProfile(t.Context(), 1)
	s := convertedOccurrenceFixture(t)
	execSQL(t, s, `UPDATE recordings SET musicbrainz_id=? WHERE id=(SELECT recording_id FROM occurrences WHERE id=1)`, fixtureRecording)
	for _, stamp := range []int64{2000, 2010} {
		item := ingest.Snapshot{Title: "Standalone", Artist: "Artist", Recording: fixtureRecording, ReleaseMBID: uuid.NewString()}
		id := admitOccurrenceFixture(t, s, item, stamp, "")
		resolveOccurrenceFixture(t, s, nil)
		requireReceiptState(t, s, id, "accepted")
	}
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM occurrences
		WHERE release_id IS NULL AND recording_id=(SELECT recording_id FROM occurrences WHERE id=1)`))

	opts := db.GetItemsOpts{Page: 1, Limit: 100, Timeframe: db.Timeframe{Period: db.PeriodAllTime}}
	recordings, err := s.GetTopTracksPaginated(ctx, opts)
	require.NoError(t, err)
	opts.TrackGrouping = db.TrackByRelease
	releases, err := s.GetTopTracksPaginated(ctx, opts)
	require.NoError(t, err)
	var recordingTotal, releaseTotal, unknownTotal int64
	for _, row := range recordings.Items {
		recordingTotal += row.Item.ListenCount
	}
	for _, row := range releases.Items {
		releaseTotal += row.Item.ListenCount
		if row.Item.AlbumID == 0 {
			unknownTotal += row.Item.ListenCount
		}
	}
	require.EqualValues(t, 2, unknownTotal)
	require.EqualValues(t, scalar(t, s, `SELECT count(*) FROM listens WHERE profile_id=1`), recordingTotal)
	require.Equal(t, recordingTotal, releaseTotal)

	inbox, err := s.IngestInbox(ctx, 1, nil, time.Now().Add(-time.Hour), time.Now().Add(time.Second))
	require.NoError(t, err)
	require.Len(t, inbox, 1)
	require.EqualValues(t, 2, inbox[0].Accepted)
	require.EqualValues(t, 2, inbox[0].Incomplete)
	require.Zero(t, inbox[0].Missing)

	items, err := s.GetExportPage(ctx, db.GetExportPageOpts{ProfileID: 1, Limit: 100})
	require.NoError(t, err)
	target := convertedOccurrenceFixture(t)
	require.NoError(t, target.Exec(`DELETE FROM listens`))
	count, err := target.RestoreArchive(ctx, 1, items)
	require.NoError(t, err)
	require.Equal(t, len(items), count)
	require.Equal(t, 2, scalar(t, target, `SELECT count(*) FROM listens l JOIN occurrences o ON o.id=l.track_id
		WHERE l.profile_id=1 AND o.release_id IS NULL AND o.presented_title='Standalone'`))
}

// TestOccurrenceStandaloneSameSecond covers both duplicate review settings.
func TestOccurrenceStandaloneSameSecond(t *testing.T) {
	for _, tc := range []struct {
		name, state string
		review      bool
	}{{"off", "duplicate", false}, {"on", "pending_duplicate", true}} {
		t.Run(tc.name, func(t *testing.T) {
			s := convertedOccurrenceFixture(t)
			require.NoError(t, s.SetIngestReview(t.Context(), 1, tc.review))
			item := ingest.Snapshot{Title: "Same second", Artist: "Artist"}
			first := admitOccurrenceFixture(t, s, item, 2000, "first")
			resolveOccurrenceFixture(t, s, nil)
			requireReceiptState(t, s, first, "accepted")
			require.Equal(t, first, admitOccurrenceFixture(t, s, item, 2000, "first"))
			repeat := admitOccurrenceFixture(t, s, item, 2000, "")
			resolveOccurrenceFixture(t, s, nil)
			requireReceiptState(t, s, repeat, tc.state)
			require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM listens WHERE profile_id=1 AND listened_at=2000`))
		})
	}
}

// TestOccurrenceHomonymousArtistCredits preserves ambiguity when a merge transfers a shared name.
func TestOccurrenceHomonymousArtistCredits(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	execSQL(t, s, `INSERT INTO artists(id,musicbrainz_id) VALUES
		(20,'fa000000-0000-4000-8000-000000000020'),
		(21,'fa000000-0000-4000-8000-000000000021'),
		(22,'fa000000-0000-4000-8000-000000000022');
		INSERT INTO artist_aliases VALUES(20,'Homonym','Fixture',1),(21,'Homonym','Fixture',1),(22,'Destination','Fixture',1)`)
	require.NoError(t, s.MergeArtists(t.Context(), 20, 22, false))

	item := ingest.Snapshot{Title: "Homonymous credit", Artist: "Homonym"}
	id := admitOccurrenceFixture(t, s, item, 2200, "")
	resolveOccurrenceFixture(t, s, nil)
	requireReceiptState(t, s, id, "accepted")
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM occurrence_credits c JOIN ingest_events e USING(occurrence_id)
		WHERE e.receipt_id=? AND c.name='Homonym' AND c.artist_id IS NULL`, id))

	// Album-backed tracks need unambiguous catalog links before creation.
	item.Release = "Homonymous album"
	id = admitOccurrenceFixture(t, s, item, 2210, "")
	resolveOccurrenceFixture(t, s, nil)
	requireReceiptState(t, s, id, "pending_identity")
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events
		WHERE receipt_id=? AND reason_codes='["ambiguous_artist_credit"]' AND json_extract(original_snapshot,'$.artist')='Homonym'`, id))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM release_aliases WHERE alias='Homonymous album'`))
	require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM artist_aliases WHERE alias='Homonym'`))
}

// TestOccurrenceAliasPriority88 keeps validated IDs stronger than primary text matches.
func TestOccurrenceAliasPriority88(t *testing.T) {
	s := mergeFixture(t)
	ctx := t.Context()
	releaseMBID, trackMBID, recordingMBID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	execSQL(t, s, `UPDATE releases SET musicbrainz_id=? WHERE id=2`, releaseMBID)
	execSQL(t, s, `INSERT INTO release_aliases VALUES(2,'One','User',0)`)
	execSQL(t, s, `UPDATE occurrences SET track_mbid=? WHERE id=2`, trackMBID)
	execSQL(t, s, `INSERT INTO track_aliases VALUES(2,'One','User',0)`)
	execSQL(t, s, `INSERT INTO artist_tracks VALUES(1,2,0)`)
	tx, err := s.db.Conn(ctx)
	require.NoError(t, err)
	defer tx.Close()
	item := ingest.Snapshot{Title: "One", Artist: "One", Release: "One"}
	for _, proof := range []occurrenceProof{{release: releaseMBID}, {track: trackMBID}} {
		match, conflicts, err := resolveOccurrence(ctx, tx, item, proof)
		require.NoError(t, err)
		require.Empty(t, conflicts)
		require.EqualValues(t, 2, match.id)
	}
	// A recording ID also outranks a title match within the same release.
	_, err = tx.ExecContext(ctx, `UPDATE tracks SET release_id=1 WHERE id=2`)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, `UPDATE recordings SET musicbrainz_id=?,mbid_source='validated'
		WHERE id=(SELECT recording_id FROM occurrences WHERE id=2)`, recordingMBID)
	require.NoError(t, err)
	match, conflicts, err := resolveOccurrence(ctx, tx, item, occurrenceProof{recording: recordingMBID})
	require.NoError(t, err)
	require.Empty(t, conflicts)
	require.EqualValues(t, 2, match.id)
}
