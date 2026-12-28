package sqlite

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/enrichment"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// Tests of the literal metadata rules of ISSUE-193 over the real admission and resolver.

var (
	videoSuffix  = ingest.Rule{Field: ingest.FieldTitle, Operation: ingest.RemoveSuffix, Pattern: " [Official Video]"}
	topicSuffix  = ingest.Rule{Field: ingest.FieldArtist, Operation: ingest.RemoveSuffix, Pattern: " - Topic"}
	deluxeSuffix = ingest.Rule{Field: ingest.FieldRelease, Operation: ingest.RemoveSuffix, Pattern: " (Deluxe)"}
)

// admitPlayer sends one listen of a profile through the player admission.
func admitPlayer(t *testing.T, s *Sqlite, profile int32, snapshot ingest.Snapshot, stamp int64) string {
	t.Helper()
	results, err := s.AdmitOccurrence(t.Context(), ingest.Batch{ProfileID: profile, Source: ingest.ShadowSourceListenBrainz,
		Operation: "single", ReceivedAt: time.Now(), Items: []ingest.Item{{ListenedAt: time.Unix(stamp, 0), Snapshot: snapshot}}})
	require.NoError(t, err)
	require.Len(t, results, 1)
	return results[0].ReceiptID
}

// listen admits and resolves one player listen of profile 1.
func listen(t *testing.T, s *Sqlite, snapshot ingest.Snapshot, stamp int64) string {
	t.Helper()
	id := admitPlayer(t, s, 1, snapshot, stamp)
	resolveOccurrenceFixture(t, s, nil)
	return id
}

// heard reads the catalog text of the listen a receipt created: title, credits and album.
func heard(t *testing.T, s *Sqlite, receipt string) []string {
	t.Helper()
	var title, artists, release string
	require.NoError(t, s.db.QueryRow(`SELECT coalesce(o.presented_title,t.title,''),
		coalesce((SELECT group_concat(name,'; ') FROM (SELECT n.name FROM artist_tracks a JOIN artists_with_name n ON n.id=a.artist_id
			WHERE a.track_id=o.id UNION SELECT name FROM occurrence_credits WHERE occurrence_id=o.id ORDER BY 1)),''),
		coalesce((SELECT title FROM releases_with_title WHERE id=o.release_id),'')
		FROM ingest_events e JOIN listens l ON (l.profile_id,l.event_id)=(e.profile_id,e.event_id)
		JOIN occurrences o ON o.id=l.track_id LEFT JOIN tracks_with_title t ON t.id=o.legacy_track_id
		WHERE e.receipt_id=?`, receipt).Scan(&title, &artists, &release))
	return []string{title, artists, release}
}

// trackOf returns the occurrence a receipt was associated with.
func trackOf(t *testing.T, s *Sqlite, receipt string) int {
	t.Helper()
	return scalar(t, s, `SELECT occurrence_id FROM ingest_events WHERE receipt_id=?`, receipt)
}

// recorded returns the stored result and flag of a receipt, or an empty string without one.
func recorded(t *testing.T, s *Sqlite, receipt string) string {
	t.Helper()
	values := column(t, s, `SELECT received_used||':'||result FROM ingest_normalizations WHERE receipt_id=?`, receipt)
	if len(values) == 0 {
		return ""
	}
	return values[0]
}

// TestRulesCorrectTheCatalogAndKeepTheReceipt corrects the three fields of a new listen, stores only the
// changed text and leaves the received snapshot as sent. A receipt that no rule changes stores nothing.
func TestRulesCorrectTheCatalogAndKeepTheReceipt(t *testing.T) {
	for name, release := range map[string]string{"with album": "Album (Deluxe)", "without album": ""} {
		t.Run(name, func(t *testing.T) {
			s := convertedOccurrenceFixture(t)
			var rules []ingest.Rule
			for _, rule := range []ingest.Rule{videoSuffix, topicSuffix, deluxeSuffix} {
				rules = append(rules, activeRule(t, s, rule))
			}
			snapshot := ingest.Snapshot{Title: "Song [Official Video]", Artist: "Band - Topic", Release: release, Client: "player"}
			id := listen(t, s, snapshot, 1000)
			requireReceiptState(t, s, id, "accepted")
			want := []string{"Song", "Band", ""}
			result := fmt.Sprintf(`0:{"title":"Song","artists":{"Band - Topic":"Band"},"rules":[[%d,1],[%d,1]]}`, rules[0].ID, rules[1].ID)
			if release != "" {
				want[2] = "Album"
				result = fmt.Sprintf(`0:{"title":"Song","release":"Album","artists":{"Band - Topic":"Band"},"rules":[[%d,1],[%d,1],[%d,1]]}`,
					rules[0].ID, rules[1].ID, rules[2].ID)
			}
			require.Equal(t, want, heard(t, s, id))
			require.Equal(t, result, recorded(t, s, id))
			original, _ := ingest.Item{ListenedAt: time.Unix(1000, 0), Snapshot: snapshot}.Encode()
			require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE receipt_id=? AND original_snapshot=?`, id, string(original)))
			require.Zero(t, scalar(t, s, `SELECT count(*) FROM artist_aliases WHERE alias LIKE '% - Topic'`))

			plain := listen(t, s, ingest.Snapshot{Title: "Plain", Artist: "Band", Release: strings.TrimSuffix(release, " (Deluxe)")}, 1100)
			requireReceiptState(t, s, plain, "accepted")
			require.Empty(t, recorded(t, s, plain))
			require.ErrorContains(t, s.Exec(`UPDATE ingest_normalizations SET result='{}'`), "recorded normalization is immutable")
		})
	}
}

// TestRulesReachOnlyNewPlayerListens keeps history, pending receipts, file imports and manual listens as
// they were, and corrects new player listens of every profile (ISSUE-270).
func TestRulesReachOnlyNewPlayerListens(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	snapshot := ingest.Snapshot{Title: "Song [Official Video]", Artist: "Artist"}
	history := listen(t, s, snapshot, 2000)
	waiting := admitPlayer(t, s, 1, snapshot, 2100)
	before := column(t, s, `SELECT e.receipt_id||e.state||l.track_id FROM ingest_events e JOIN listens l USING(profile_id,event_id) ORDER BY 1`)
	activeRule(t, s, videoSuffix)
	require.Equal(t, before, column(t, s, `SELECT e.receipt_id||e.state||l.track_id FROM ingest_events e JOIN listens l USING(profile_id,event_id) ORDER BY 1`))
	// Admitted before the rule existed, resolved after.
	resolveOccurrenceFixture(t, s, nil)
	require.Equal(t, "Song [Official Video]", heard(t, s, waiting)[0])
	require.Equal(t, "Song [Official Video]", heard(t, s, history)[0])
	require.Empty(t, recorded(t, s, waiting))

	for n, format := range []string{"lastfm", "listenbrainz", "koito", "spotify", "maloja"} {
		results, err := s.AdmitOccurrence(t.Context(), ingest.Batch{ProfileID: 1, Source: ingest.ShadowSourceFile, FileFormat: format,
			Operation: "import", FileDigest: ingest.Digest([]byte(format)), ReceivedAt: time.Now(),
			Items: []ingest.Item{{ListenedAt: time.Unix(int64(3000+100*n), 0), Snapshot: snapshot}}})
		require.NoError(t, err)
		resolveOccurrenceFixture(t, s, nil)
		requireReceiptState(t, s, results[0].ReceiptID, "accepted")
		require.Equal(t, "Song [Official Video]", heard(t, s, results[0].ReceiptID)[0], format)
		require.Empty(t, recorded(t, s, results[0].ReceiptID), format)
	}
	track := trackOf(t, s, history)
	saved, err := s.SaveManualListen(t.Context(), db.SaveListenOpts{TrackID: int32(track), ProfileID: 1, Time: time.Unix(4000, 0)})
	require.NoError(t, err)
	require.True(t, saved)
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM listens WHERE origin='manual' AND track_id=?`, track))

	// ISSUE-270: the rules are server-wide, so a new player listen of another profile is corrected too.
	other := admitPlayer(t, s, 2, snapshot, 5000)
	resolveOccurrenceFixture(t, s, nil)
	require.Contains(t, recorded(t, s, other), `"title":"Song"`)

	// A batch sent by a player with listen_type import is corrected like any other delivery.
	offline := playerBatch(snapshot, "offline", "")
	offline.Operation = "import"
	offline.Items = []ingest.Item{{ListenedAt: time.Unix(6000, 0), Snapshot: snapshot},
		{Ordinal: 1, ListenedAt: time.Unix(6200, 0), Snapshot: ingest.Snapshot{Title: "Plain", Artist: "Artist"}}}
	results, err := s.AdmitOccurrence(t.Context(), offline)
	require.NoError(t, err)
	require.Contains(t, recorded(t, s, results[0].ReceiptID), `"title":"Song"`)
	require.Empty(t, recorded(t, s, results[1].ReceiptID))
}

// TestRetryUsesTheRecordedResult changes the rules between admission, a failed attempt and the retry.
func TestRetryUsesTheRecordedResult(t *testing.T) {
	for name, change := range map[string]func(*testing.T, *Sqlite, ingest.Rule){
		"edited": func(t *testing.T, s *Sqlite, rule ingest.Rule) {
			rule.Operation, rule.Pattern, rule.Replacement = ingest.Replace, "Song [Official Video]", "Edited"
			saved, err := s.SaveMetadataRule(t.Context(), rule)
			require.NoError(t, err)
			require.NoError(t, s.SetMetadataRuleActive(t.Context(), saved.ID, saved.Revision, true))
		},
		"deleted": func(t *testing.T, s *Sqlite, rule ingest.Rule) {
			require.NoError(t, s.DeleteMetadataRule(t.Context(), rule.ID))
		},
		"turned off": func(t *testing.T, s *Sqlite, rule ingest.Rule) {
			require.NoError(t, s.SetMetadataRuleActive(t.Context(), rule.ID, rule.Revision, false))
		},
		"joined by another": func(t *testing.T, s *Sqlite, _ ingest.Rule) {
			activeRule(t, s, ingest.Rule{Field: ingest.FieldTitle, Operation: ingest.Replace, Pattern: "Song", Replacement: "Later"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := convertedOccurrenceFixture(t)
			rule := activeRule(t, s, videoSuffix)
			clock := time.Now()
			s.ingestClock = func() time.Time { return clock }
			id := admitPlayer(t, s, 1, ingest.Snapshot{Title: "Song [Official Video]", Artist: "Artist"}, 1000)
			// The first attempt fails inside the decision and is scheduled again.
			execSQL(t, s, `CREATE TEMP TRIGGER fail_once BEFORE INSERT ON listens BEGIN SELECT RAISE(ABORT,'injected'); END`)
			found, err := s.ResolveNextIngest(t.Context(), nil)
			require.True(t, found)
			require.ErrorContains(t, err, "injected")
			execSQL(t, s, `DROP TRIGGER fail_once`)
			change(t, s, rule)
			clock = clock.Add(time.Hour)
			resolveOccurrenceFixture(t, s, nil)
			requireReceiptState(t, s, id, "accepted")
			require.Equal(t, "Song", heard(t, s, id)[0])
			require.Equal(t, fmt.Sprintf(`0:{"title":"Song","rules":[[%d,1]]}`, rule.ID), recorded(t, s, id))
		})
	}
}

// TestDuplicatesCompareTheCorrectedText meets a listen already recorded under the corrected name.
func TestDuplicatesCompareTheCorrectedText(t *testing.T) {
	for review, state := range map[bool]string{true: "pending_duplicate", false: "duplicate"} {
		s := convertedOccurrenceFixture(t)
		require.NoError(t, s.SetIngestReview(t.Context(), 1, review))
		clean := listen(t, s, ingest.Snapshot{Title: "Song", Artist: "Artist"}, 1000)
		activeRule(t, s, videoSuffix)
		dirty := listen(t, s, ingest.Snapshot{Title: "Song [Official Video]", Artist: "Artist"}, 1000)
		requireReceiptState(t, s, dirty, state)
		require.Equal(t, trackOf(t, s, clean), trackOf(t, s, dirty))
		require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM listens WHERE listened_at=1000`))
	}
}

// TestTrustedReplayKeepsTheRecordedResult answers a trusted replay with the original receipt and its
// recorded result, whatever the rules say by then, without opening a review (ISSUE-229).
func TestTrustedReplayKeepsTheRecordedResult(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	require.NoError(t, s.SetIngestReview(t.Context(), 1, true))
	rule := activeRule(t, s, videoSuffix)
	batch := playerBatch(ingest.Snapshot{Title: "Song [Official Video]", Artist: "Artist"}, "", "trusted-1")
	first, err := s.AdmitOccurrence(t.Context(), batch)
	require.NoError(t, err)
	resolveOccurrenceFixture(t, s, nil)
	require.NoError(t, s.DeleteMetadataRule(t.Context(), rule.ID))
	again, err := s.AdmitOccurrence(t.Context(), batch)
	require.NoError(t, err)
	require.Equal(t, first[0].ReceiptID, again[0].ReceiptID)
	require.False(t, again[0].Pending)
	require.Contains(t, recorded(t, s, again[0].ReceiptID), `"title":"Song"`)
}

// TestIdentifiersKeepPriorityOverCorrectedText uses an existing entry that only the received text
// reaches through an identifier or an album position, and the corrected text everywhere else.
func TestIdentifiersKeepPriorityOverCorrectedText(t *testing.T) {
	track := uuid.NewString()
	dirty := ingest.Snapshot{Title: "Song [Official Video]", Artist: "Artist", Release: "Album"}
	for name, change := range map[string]func(*ingest.Snapshot){
		"track MBID":     func(s *ingest.Snapshot) { s.TrackMBID = track },
		"album position": func(s *ingest.Snapshot) { s.DiscNumber, s.TrackNumber = 1, 3 },
	} {
		t.Run(name, func(t *testing.T) {
			s := convertedOccurrenceFixture(t)
			snapshot := dirty
			change(&snapshot)
			// A player declares an unproven track MBID, so the fixture stores it on the existing entry.
			first := listen(t, s, snapshot, 1000)
			execSQL(t, s, `UPDATE occurrences SET track_mbid=nullif(?,'') WHERE id=?`, snapshot.TrackMBID, trackOf(t, s, first))
			activeRule(t, s, videoSuffix)
			second := listen(t, s, snapshot, 2000)
			requireReceiptState(t, s, second, "accepted")
			require.Equal(t, trackOf(t, s, first), trackOf(t, s, second))
			require.Regexp(t, `^1:\{"title":"Song"`, recorded(t, s, second))
		})
	}
	t.Run("recording MBID", func(t *testing.T) {
		s := convertedOccurrenceFixture(t)
		snapshot := dirty
		snapshot.Recording = fixtureRecording
		first := listen(t, s, snapshot, 1000)
		execSQL(t, s, `UPDATE recordings SET musicbrainz_id=?,mbid_source='validated'
			WHERE id=(SELECT recording_id FROM occurrences WHERE id=?)`, fixtureRecording, trackOf(t, s, first))
		activeRule(t, s, videoSuffix)
		// A clean entry without the identifier must lose to the one the identifier names.
		other := listen(t, s, ingest.Snapshot{Title: "Song", Artist: "Artist", Release: "Album"}, 1500)
		require.NotEqual(t, trackOf(t, s, first), trackOf(t, s, other))
		second := listen(t, s, snapshot, 2000)
		require.Equal(t, trackOf(t, s, first), trackOf(t, s, second))
		require.Regexp(t, `^1:`, recorded(t, s, second))
	})
	t.Run("same recording on a corrected album", func(t *testing.T) {
		s := convertedOccurrenceFixture(t)
		snapshot := ingest.Snapshot{Title: "Song", Artist: "Artist", Release: "Album (Deluxe)", Recording: fixtureRecording}
		first := listen(t, s, snapshot, 1000)
		execSQL(t, s, `UPDATE recordings SET musicbrainz_id=?,mbid_source='validated'
			WHERE id=(SELECT recording_id FROM occurrences WHERE id=?)`, fixtureRecording, trackOf(t, s, first))
		activeRule(t, s, deluxeSuffix)
		second := listen(t, s, snapshot, 2000)
		requireReceiptState(t, s, second, "accepted")
		require.Equal(t, "Album", heard(t, s, second)[2])
		require.Equal(t, 1, scalar(t, s, `SELECT count(DISTINCT recording_id) FROM occurrences WHERE id IN (?,?)`,
			trackOf(t, s, first), trackOf(t, s, second)))
		require.Regexp(t, `^0:`, recorded(t, s, second))
	})
	t.Run("an album position does not hold a corrected album", func(t *testing.T) {
		s := convertedOccurrenceFixture(t)
		snapshot := ingest.Snapshot{Title: "Song", Artist: "Artist", Release: "Album (Deluxe)", DiscNumber: 1, TrackNumber: 2}
		first := listen(t, s, snapshot, 1000)
		activeRule(t, s, deluxeSuffix)
		second := listen(t, s, snapshot, 2000)
		requireReceiptState(t, s, second, "accepted")
		require.NotEqual(t, trackOf(t, s, first), trackOf(t, s, second))
		require.Equal(t, "Album", heard(t, s, second)[2])
		require.Regexp(t, `^0:`, recorded(t, s, second))
	})
	t.Run("a verified release MBID wins over a corrected album", func(t *testing.T) {
		s := convertedOccurrenceFixture(t)
		snapshot := ingest.Snapshot{Title: "Song", Artist: "Artist", Release: "Album (Deluxe)"}
		first := listen(t, s, snapshot, 1000)
		release := uuid.New()
		execSQL(t, s, `UPDATE releases SET musicbrainz_id=? WHERE id=(SELECT release_id FROM occurrences WHERE id=?)`,
			release.String(), trackOf(t, s, first))
		activeRule(t, s, deluxeSuffix)
		snapshot.ReleaseMBID = release.String()
		second := admitPlayer(t, s, 1, snapshot, 2000)
		resolveOccurrenceFixture(t, s, &occurrenceReleaseFixture{releases: map[uuid.UUID]*mbz.MusicBrainzRelease{
			release: {ID: release.String(), Title: "Album (Deluxe)"}}})
		require.Equal(t, trackOf(t, s, first), trackOf(t, s, second))
		require.Regexp(t, `^0:`, recorded(t, s, second))
	})
	t.Run("standalone recording keeps a corrected presentation", func(t *testing.T) {
		s := convertedOccurrenceFixture(t)
		snapshot := ingest.Snapshot{Title: "Song [Official Video]", Artist: "Artist", Recording: fixtureRecording}
		first := listen(t, s, snapshot, 1000)
		activeRule(t, s, videoSuffix)
		second := listen(t, s, snapshot, 2000)
		require.Equal(t, "Song", heard(t, s, second)[0])
		require.NotEqual(t, trackOf(t, s, first), trackOf(t, s, second))
		require.Equal(t, 1, scalar(t, s, `SELECT count(DISTINCT recording_id) FROM occurrences WHERE id IN (?,?)`,
			trackOf(t, s, first), trackOf(t, s, second)))
	})
	t.Run("artist MBID identifies the corrected credit", func(t *testing.T) {
		s := convertedOccurrenceFixture(t)
		artist := uuid.NewString()
		execSQL(t, s, `UPDATE artists SET musicbrainz_id=? WHERE id=1`, artist)
		activeRule(t, s, topicSuffix)
		id := listen(t, s, ingest.Snapshot{Title: "New song", Artist: "Other name - Topic", ArtistMBIDs: []string{artist}}, 1000)
		requireReceiptState(t, s, id, "accepted")
		require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM occurrence_credits WHERE occurrence_id=? AND artist_id=1 AND name='Other name'`,
			trackOf(t, s, id)))
	})
	t.Run("a correction onto an ambiguous name uses the received text", func(t *testing.T) {
		s := convertedOccurrenceFixture(t)
		execSQL(t, s, `INSERT INTO artists(id) VALUES(501),(502);
			INSERT INTO artist_aliases VALUES(501,'Twin','Canonical',1),(502,'Twin','Canonical',1)`)
		activeRule(t, s, topicSuffix)
		id := listen(t, s, ingest.Snapshot{Title: "New song", Artist: "Twin - Topic", Release: "New album",
			ArtistMbidMappings: []ingest.ArtistMapping{{Name: "Twin - Topic", MBID: uuid.NewString()}}}, 1000)
		requireReceiptState(t, s, id, "accepted")
		require.Equal(t, "Twin - Topic", heard(t, s, id)[1])
		require.Regexp(t, `^1:`, recorded(t, s, id))
		// The unused corrected name gains no received evidence.
		require.Equal(t, []string{"Twin - Topic"}, column(t, s,
			`SELECT name FROM enrichment_received_artist_credits WHERE receipt_id=? ORDER BY name`, id))
	})
}

// TestCorrectionNeverRemovesMusicBrainzProof proves identifiers against the received text and against
// the corrected one.
func TestCorrectionNeverRemovesMusicBrainzProof(t *testing.T) {
	releaseID := uuid.New()
	for name, test := range map[string]struct {
		release, track string
		recording      bool
	}{
		"published as received":  {"Album (Deluxe)", "Song [Official Video]", true},
		"published as corrected": {"Album", "Song", true},
		// Each version of the text proves what it matches: here only the release.
		"corrected album only": {"Album", "Song [Official Video]", false},
		"received album only":  {"Album (Deluxe)", "Song", false},
	} {
		t.Run(name, func(t *testing.T) {
			s := convertedOccurrenceFixture(t)
			activeRule(t, s, videoSuffix)
			activeRule(t, s, deluxeSuffix)
			track := mbz.MusicBrainzReleaseTrack{Title: test.track, Position: 1, ID: uuid.NewString()}
			track.Recording.ID = fixtureRecording
			client := &occurrenceReleaseFixture{releases: map[uuid.UUID]*mbz.MusicBrainzRelease{releaseID: {ID: releaseID.String(),
				Title: test.release, Media: []mbz.MusicBrainzMedium{{Position: 1, Tracks: []mbz.MusicBrainzReleaseTrack{track}}}}}}
			id := admitPlayer(t, s, 1, ingest.Snapshot{Title: "Song [Official Video]", Artist: "Artist", Release: "Album (Deluxe)",
				ReleaseMBID: releaseID.String(), Recording: fixtureRecording, TrackMBID: track.ID}, 1000)
			resolveOccurrenceFixture(t, s, client)
			requireReceiptState(t, s, id, "accepted")
			if test.recording {
				require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM recordings r JOIN occurrences o ON o.recording_id=r.id
					WHERE o.id=? AND r.musicbrainz_id=? AND r.mbid_source='validated' AND o.track_mbid=?`, trackOf(t, s, id), fixtureRecording, track.ID))
			}
			require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM releases r JOIN occurrences o ON o.release_id=r.id
				WHERE o.id=? AND r.musicbrainz_id=?`, trackOf(t, s, id), releaseID.String()))
			require.Equal(t, []string{"Song", "Artist", "Album"}, heard(t, s, id))
		})
	}
}

// TestCorrectedProofKeepsAnIgnoredDeclaration carries over the declaration that failed its canonical
// lookup under the received text when the corrected text supplies the release proof.
func TestCorrectedProofKeepsAnIgnoredDeclaration(t *testing.T) {
	releaseID := uuid.New()
	track := mbz.MusicBrainzReleaseTrack{Title: "Song [Official Video]", Position: 1, ID: uuid.NewString()}
	track.Recording.ID = fixtureRecording
	received := ingest.Snapshot{Title: "Song [Official Video]", Release: "Album (Deluxe)", ReleaseMBID: releaseID.String(),
		Recording: uuid.NewString()}
	// The release is published under the corrected name, but the track under the received one: the received
	// text proves nothing by itself and the corrected text proves only the release.
	client := &occurrenceReleaseFixture{releases: map[uuid.UUID]*mbz.MusicBrainzRelease{releaseID: {ID: releaseID.String(),
		Title: "Album", Media: []mbz.MusicBrainzMedium{{Position: 1, Tracks: []mbz.MusicBrainzReleaseTrack{track}}}}}}
	corrected := received
	corrected.Release, corrected.Title = "Album", "Song"
	claim := claimedReceipt{snapshot: corrected, received: &received}
	proof := verifyReceipt(t.Context(), claim, client, &occurrenceReleaseCache{})
	require.Equal(t, releaseID.String(), proof.release)
	require.False(t, proof.ignoreDeclaredRecording)
	// Under the received album name, the recording lookup of the declaration fails.
	published := *client.releases[releaseID]
	published.Title = "Album (Deluxe)"
	corrected.Release = "Album (Deluxe)"
	received.Release = "Album (Deluxe)"
	failing := &occurrenceReleaseFixture{releases: map[uuid.UUID]*mbz.MusicBrainzRelease{releaseID: &published}}
	proof = verifyReceipt(t.Context(), claimedReceipt{snapshot: corrected, received: &received}, failing, &occurrenceReleaseCache{})
	require.True(t, proof.ignoreDeclaredRecording)
	require.Equal(t, releaseID.String(), proof.release)
}

// TestRelayAndExportOfACorrectedListen forwards the received text, and exports the catalog entry with the
// received artist identifiers attached to the corrected credit.
func TestRelayAndExportOfACorrectedListen(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	// This scenario exercises the relay worker boundary with the real runtime.
	configureRelayRuntime(t, s)
	require.NoError(t, s.SetProfileRelay(t.Context(), 1, "https://relay.test/prefix", "fictional"))
	execSQL(t, s, `UPDATE relay_destinations SET awaiting_approval=0`)
	activeRule(t, s, videoSuffix)
	activeRule(t, s, topicSuffix)
	artist := uuid.New()
	id := listen(t, s, ingest.Snapshot{Title: "Song [Official Video]", Artist: "Band - Topic", ArtistNames: []string{"Band - Topic"},
		Release: "Album", ArtistMbidMappings: []ingest.ArtistMapping{{Name: "Band - Topic", MBID: artist.String()}}}, time.Now().Unix()-10)
	requireReceiptState(t, s, id, "accepted")
	batch, err := s.ClaimRelayBatch(t.Context(), time.Now().Add(time.Minute))
	require.NoError(t, err)
	require.Len(t, batch.Items, 1)
	body, err := s.RelayPayload(t.Context(), batch, batch.Items[0])
	require.NoError(t, err)
	for _, received := range []string{`"track_name":"Song [Official Video]"`, `"artist_name":"Band - Topic"`, `"artist_names":["Band - Topic"]`} {
		require.Contains(t, string(body), received)
	}
	// The corrected credit carries the received identifier evidence, like the received name would.
	require.Equal(t, []string{"Band", "Band - Topic"}, column(t, s,
		`SELECT name FROM enrichment_received_artist_credits WHERE receipt_id=? ORDER BY name`, id))
	items, err := s.GetExportPage(t.Context(), db.GetExportPageOpts{ProfileID: 1, Limit: 1000})
	require.NoError(t, err)
	var found bool
	for _, item := range items {
		for _, credit := range item.Artists {
			if credit.Name == "Band" {
				found = true
				require.NotNil(t, credit.MbzID)
				require.Equal(t, artist, *credit.MbzID)
			}
		}
	}
	require.True(t, found)
}

// TestMetadataLookupsReadTheCorrectedText sends the corrected names with the received identifiers, and the
// received names when the catalog kept them.
func TestMetadataLookupsReadTheCorrectedText(t *testing.T) {
	for name, kept := range map[string]bool{"corrected": false, "received text kept": true} {
		t.Run(name, func(t *testing.T) {
			s := convertedOccurrenceFixture(t)
			var seen []ingest.Snapshot
			registry := enrichment.NewRegistry()
			require.NoError(t, registry.Register(chainDescriptor("source-a", 100, enrichment.ChainIdentity), chainProvider{"a-instance",
				func(_ context.Context, r enrichment.Request) enrichment.Result {
					seen = append(seen, r.Snapshot)
					return enrichment.Result{Status: enrichment.Found, Declarations: []enrichment.Declaration{recordingDeclaration("source-a")}}
				}}))
			require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), registry))
			snapshot := ingest.Snapshot{Title: "Song [Official Video]", Artist: "Band - Topic", Release: "Album", DiscNumber: 1, TrackNumber: 1}
			if kept {
				listen(t, s, snapshot, 500)
				_, err := s.ResolveNextEnrichmentChain(t.Context(), registry)
				require.NoError(t, err)
				execSQL(t, s, `DELETE FROM metadata_values`)
				seen = nil
			}
			activeRule(t, s, videoSuffix)
			if !kept {
				// A corrected artist names another album, which would not keep the received text.
				activeRule(t, s, topicSuffix)
			}
			id := listen(t, s, snapshot, 1000)
			requireReceiptState(t, s, id, "accepted")
			found, err := s.ResolveNextEnrichmentChain(t.Context(), registry)
			require.NoError(t, err)
			require.True(t, found)
			require.Len(t, seen, 1)
			want := []string{"Song", "Band", "Album"}
			if kept {
				want = []string{"Song [Official Video]", "Band - Topic", "Album"}
			}
			require.Equal(t, want, []string{seen[0].Title, seen[0].Artist, seen[0].Release})
			// The answer commits: the fence still compares the stored receipt.
			require.Equal(t, "found", jobState(t, s, id))
			require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM metadata_values WHERE source='source-a' AND value=?`, fixtureRecording))
		})
	}
}

// TestRuleStorage covers creation, revisions, order, limits and removal.
func TestRuleStorage(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	ctx := t.Context()
	first, err := s.SaveMetadataRule(ctx, videoSuffix)
	require.NoError(t, err)
	require.Equal(t, int64(1), first.Revision)
	require.False(t, first.Active)
	// A caller cannot create an active rule.
	asked := topicSuffix
	asked.Active, asked.Revision = true, 9
	second, err := s.SaveMetadataRule(ctx, asked)
	require.NoError(t, err)
	require.False(t, second.Active)
	third := activeRule(t, s, deluxeSuffix)
	order := func() []int64 {
		rules, err := s.MetadataRules(ctx)
		require.NoError(t, err)
		var ids []int64
		for _, rule := range rules {
			ids = append(ids, rule.ID)
		}
		return ids
	}
	require.Equal(t, []int64{first.ID, second.ID, third.ID}, order())
	require.NoError(t, s.MoveMetadataRule(ctx, third.ID, true))
	require.Equal(t, []int64{first.ID, third.ID, second.ID}, order())
	require.NoError(t, s.MoveMetadataRule(ctx, first.ID, false))
	require.Equal(t, []int64{third.ID, first.ID, second.ID}, order())
	require.NoError(t, s.MoveMetadataRule(ctx, third.ID, true))
	require.NoError(t, s.MoveMetadataRule(ctx, second.ID, false))
	require.Equal(t, []int64{third.ID, first.ID, second.ID}, order())

	// Saving the same definition keeps the rule on; a change turns it off under a new revision.
	same, err := s.SaveMetadataRule(ctx, third)
	require.NoError(t, err)
	require.True(t, same.Active)
	require.Equal(t, third.Revision, same.Revision)
	for _, change := range []func(*ingest.Rule){
		func(r *ingest.Rule) { r.Field = ingest.FieldTitle }, func(r *ingest.Rule) { r.Pattern = " (Live)" },
		func(r *ingest.Rule) { r.Client = "player" }, func(r *ingest.Rule) { r.Operation = ingest.RemovePrefix },
		func(r *ingest.Rule) { r.Operation, r.Replacement = ingest.Replace, "x" }, func(r *ingest.Rule) { r.Replacement = "y" },
	} {
		require.NoError(t, s.SetMetadataRuleActive(ctx, same.ID, same.Revision, true))
		next := same
		change(&next)
		saved, err := s.SaveMetadataRule(ctx, next)
		require.NoError(t, err)
		require.False(t, saved.Active)
		require.Equal(t, same.Revision+1, saved.Revision)
		// The page that showed the previous revision can neither edit nor activate it.
		_, err = s.SaveMetadataRule(ctx, same)
		require.ErrorIs(t, err, db.ErrConflict)
		require.ErrorIs(t, s.SetMetadataRuleActive(ctx, same.ID, same.Revision, true), db.ErrConflict)
		rules, err := s.MetadataRules(ctx)
		require.NoError(t, err)
		require.Equal(t, saved, rules[0])
		same = saved
	}
	bad := videoSuffix
	bad.Pattern = " "
	_, err = s.SaveMetadataRule(ctx, bad)
	require.ErrorIs(t, err, db.ErrInvalidInput)

	require.NoError(t, s.DeleteMetadataRule(ctx, second.ID))
	require.ErrorIs(t, s.DeleteMetadataRule(ctx, second.ID), db.ErrNotFound)
	for n := 2; n < ingest.MaxRules; n++ {
		_, err := s.SaveMetadataRule(ctx, videoSuffix)
		require.NoError(t, err)
	}
	_, err = s.SaveMetadataRule(ctx, videoSuffix)
	require.ErrorIs(t, err, db.ErrRuleLimit)
	require.ErrorIs(t, err, db.ErrInvalidInput)
	// ISSUE-270: the limit counts the whole server, and an edit is still possible at the limit.
	require.Equal(t, ingest.MaxRules, scalar(t, s, `SELECT count(*) FROM server_metadata_rules`))
	same.Pattern = "edited at the limit"
	_, err = s.SaveMetadataRule(ctx, same)
	require.NoError(t, err)
	// A deleted ID never names a later rule.
	newest := int64(scalar(t, s, `SELECT max(id) FROM server_metadata_rules`))
	require.NoError(t, s.DeleteMetadataRule(ctx, newest))
	replacement, err := s.SaveMetadataRule(ctx, videoSuffix)
	require.NoError(t, err)
	require.Greater(t, replacement.ID, newest)
}

// TestRulesApplyToEveryProfile checks the server-wide rules of ISSUE-270: one list corrects the player
// listens of every profile, the preview reads the receipts of all of them against each one's own history,
// the origins come from every profile, and removing a profile leaves the rules in place.
func TestRulesApplyToEveryProfile(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	ctx := t.Context()
	video := activeRule(t, s, videoSuffix)
	deluxe := activeRule(t, s, deluxeSuffix)
	rules, err := s.MetadataRules(ctx)
	require.NoError(t, err)
	require.Equal(t, []ingest.Rule{video, deluxe}, rules)

	// The preview examines the receipts of both profiles, newest first.
	admitPlayer(t, s, 1, ingest.Snapshot{Title: "Mine [Official Video]", Artist: "Artist", Release: "X (Deluxe)", Client: "first"}, 10)
	admitPlayer(t, s, 2, ingest.Snapshot{Title: "Theirs [Official Video]", Artist: "Artist", Release: "Y (Deluxe)", Client: "second"}, 20)
	preview, err := s.PreviewMetadataRules(ctx, 0)
	require.NoError(t, err)
	require.Equal(t, 2, preview.Examined)
	require.Len(t, preview.Items, 2)
	titles := []string{preview.Items[0].After.Title, preview.Items[1].After.Title}
	require.ElementsMatch(t, []string{"Mine", "Theirs"}, titles)
	// Both profiles recorded a corrected receipt when it arrived.
	for _, profile := range []int32{1, 2} {
		require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_normalizations n JOIN ingest_events e USING(receipt_id) WHERE e.profile_id=?`, profile))
	}

	// A file import of ListenBrainz history is not a player, and a shortened name cannot scope a rule.
	_, err = s.AdmitOccurrence(ctx, ingest.Batch{ProfileID: 1, Source: ingest.ShadowSourceFile, FileFormat: "listenbrainz",
		Operation: "import", FileDigest: ingest.Digest([]byte("origins")), ReceivedAt: time.Now(),
		Items: []ingest.Item{{ListenedAt: time.Unix(50, 0), Snapshot: ingest.Snapshot{Title: "File", Artist: "Artist", Client: "importer"}}}})
	require.NoError(t, err)
	admitPlayer(t, s, 1, ingest.Snapshot{Title: "Long", Artist: "Artist", Client: strings.Repeat("c", 130)}, 60)
	offered, err := s.MetadataRuleClients(ctx)
	require.NoError(t, err)
	require.Subset(t, offered, []string{"first", "second"})
	require.NotContains(t, offered, "importer")
	require.NotContains(t, offered, strings.Repeat("c", 120))

	// Removing a profile removes its recorded results and nothing else; the rules stay.
	mineResults := scalar(t, s, `SELECT count(*) FROM ingest_normalizations n JOIN ingest_events e USING(receipt_id) WHERE e.profile_id=1`)
	execSQL(t, s, `DELETE FROM listening_profiles WHERE id=2`)
	require.Equal(t, mineResults, scalar(t, s, `SELECT count(*) FROM ingest_normalizations`))
	rules, err = s.MetadataRules(ctx)
	require.NoError(t, err)
	require.Len(t, rules, 2)
}

// databaseState digests every table, so a single written row or counter shows.
func databaseState(t *testing.T, s *Sqlite) map[string][32]byte {
	t.Helper()
	state := map[string][32]byte{}
	for _, table := range append(column(t, s, `SELECT name FROM sqlite_schema WHERE type='table' AND name NOT LIKE 'sqlite_%'`), "sqlite_sequence") {
		rows, err := s.db.Query(`SELECT * FROM "` + table + `"`)
		require.NoError(t, err)
		columns, err := rows.Columns()
		require.NoError(t, err)
		// Only the column names are read here; no row is visited.
		require.NoError(t, rows.Err())
		require.NoError(t, rows.Close())
		order := ""
		for i := range columns {
			order += fmt.Sprintf(",%d", i+1)
		}
		filter := ""
		if table == "sqlite_sequence" {
			// The migration history numbers its own rows.
			filter = " WHERE name<>'goose_db_version'"
		}
		state[table] = queryDigest(t, s.db, `SELECT * FROM "`+table+`"`+filter+` ORDER BY `+order[1:])
	}
	return state
}

// TestPreviewShowsTheEffectAndWritesNothing previews an inactive rule over real receipts: text, steps in
// order, catalog association and duplicate check, with the whole database unchanged.
func TestPreviewShowsTheEffectAndWritesNothing(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	require.NoError(t, s.SetIngestReview(t.Context(), 1, true))
	ctx := t.Context()
	clean := listen(t, s, ingest.Snapshot{Title: "Song", Artist: "Artist", Client: "web"}, 1000)
	twin := listen(t, s, ingest.Snapshot{Title: "Song [Official Video]", Artist: "Artist", Client: "video"}, 1001)
	alone := listen(t, s, ingest.Snapshot{Title: "Solo [Official Video]", Artist: "Artist", Client: "video"}, 5000)
	positioned := listen(t, s, ingest.Snapshot{Title: "Kept [Official Video]", Artist: "Artist", Release: "Album", DiscNumber: 1, TrackNumber: 9}, 6000)
	empty := listen(t, s, ingest.Snapshot{Title: " [Official Video]", Artist: "Artist"}, 7000)
	for _, id := range []string{clean, twin, alone, positioned, empty} {
		requireReceiptState(t, s, id, "accepted")
	}
	strip := activeRule(t, s, videoSuffix)
	require.NoError(t, s.SetMetadataRuleActive(ctx, strip.ID, strip.Revision, false))

	preview, err := s.PreviewMetadataRules(ctx, 0)
	require.NoError(t, err)
	require.Zero(t, preview.Changed, "no rule is on")
	before := databaseState(t, s)
	changes := scalar(t, s, `SELECT total_changes()`)
	preview, err = s.PreviewMetadataRules(ctx, strip.ID)
	require.NoError(t, err)
	require.Equal(t, changes, scalar(t, s, `SELECT total_changes()`))
	require.Equal(t, before, databaseState(t, s))
	require.Equal(t, 5, preview.Examined)
	require.Equal(t, 4, preview.Changed)
	items := map[string]db.RulePreviewItem{}
	for _, item := range preview.Items {
		items[item.Receipt] = item
	}
	require.Len(t, items, 4)
	strip.Active = false

	got := items[twin]
	require.Equal(t, "video", got.Client)
	require.Equal(t, []string{"Song [Official Video]", "Song"}, []string{got.Before.Title, got.After.Title})
	require.Equal(t, []ingest.RuleStep{{Rule: strip}}, got.Steps)
	require.Equal(t, db.PreviewExisting, got.Without.Catalog)
	require.Equal(t, int64(trackOf(t, s, twin)), got.Without.Track)
	require.Equal(t, db.PreviewDistinct, got.Without.Duplicate, "its own listen is not its duplicate")
	require.Zero(t, got.Without.Candidates)
	require.Equal(t, db.PreviewExisting, got.WithRule.Catalog)
	require.Equal(t, int64(trackOf(t, s, clean)), got.WithRule.Track)
	require.Equal(t, []string{"Song", "Artist"}, []string{got.WithRule.Title, got.WithRule.Artist})
	require.Equal(t, db.PreviewReview, got.WithRule.Duplicate)
	require.Equal(t, 1, got.WithRule.Candidates)

	got = items[alone]
	require.Equal(t, db.PreviewExisting, got.Without.Catalog)
	require.Equal(t, db.PreviewNew, got.WithRule.Catalog)
	require.Equal(t, db.PreviewDistinct, got.WithRule.Duplicate)

	got = items[positioned]
	require.True(t, got.ReceivedUsed)
	require.Equal(t, got.Without, got.WithRule)
	require.Equal(t, "Album", got.WithRule.Release)

	got = items[empty]
	require.True(t, got.Steps[0].Ignored)
	require.Equal(t, got.Before, got.After)

	// With review off, the same second is a duplicate and a nearby second is recorded.
	require.NoError(t, s.SetIngestReview(ctx, 1, false))
	same := listen(t, s, ingest.Snapshot{Title: "Song [Official Video]", Artist: "Artist", Client: "other"}, 1000)
	preview, err = s.PreviewMetadataRules(ctx, strip.ID)
	require.NoError(t, err)
	for _, item := range preview.Items {
		if item.Receipt == same {
			require.Equal(t, db.PreviewDuplicate, item.WithRule.Duplicate)
		}
		if item.Receipt == twin {
			// A nearby second with review off is recorded.
			require.Equal(t, db.PreviewDistinct, item.WithRule.Duplicate)
			require.Equal(t, 1, item.WithRule.Candidates)
		}
	}

	// The preview runs the rules that are on plus the chosen one, in the stored order.
	rename := activeRule(t, s, ingest.Rule{Field: ingest.FieldTitle, Operation: ingest.Replace, Pattern: "Solo", Replacement: "Renamed"})
	for _, want := range []string{"Renamed", "Solo"} {
		preview, err = s.PreviewMetadataRules(ctx, strip.ID)
		require.NoError(t, err)
		for _, item := range preview.Items {
			if item.Receipt == alone {
				require.Equal(t, want, item.After.Title)
			}
		}
		require.NoError(t, s.MoveMetadataRule(ctx, rename.ID, true))
	}
	_, err = s.PreviewMetadataRules(ctx, 999)
	require.ErrorIs(t, err, db.ErrNotFound)
}

// TestPreviewIsBounded reads recent player receipts only and explains at most a page of them.
func TestPreviewIsBounded(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	rule := activeRule(t, s, videoSuffix)
	require.NoError(t, s.SetMetadataRuleActive(t.Context(), rule.ID, rule.Revision, false))
	items := make([]ingest.Item, previewReceipts+30)
	for i := range items {
		items[i] = ingest.Item{Ordinal: i, ListenedAt: time.Unix(int64(1000+10*i), 0),
			Snapshot: ingest.Snapshot{Title: fmt.Sprintf("Song %d [Official Video]", i), Artist: "Artist"}}
	}
	_, err := s.AdmitOccurrence(t.Context(), ingest.Batch{ProfileID: 1, Source: ingest.ShadowSourceListenBrainz, Operation: "import",
		ReceivedAt: time.Now(), Items: items})
	require.NoError(t, err)
	_, err = s.AdmitOccurrence(t.Context(), ingest.Batch{ProfileID: 1, Source: ingest.ShadowSourceFile, FileFormat: "lastfm",
		Operation: "import", FileDigest: ingest.Digest([]byte("file")), ReceivedAt: time.Now().Add(time.Hour),
		Items: []ingest.Item{{ListenedAt: time.Unix(1, 0), Snapshot: ingest.Snapshot{Title: "From a file", Artist: "Artist"}}}})
	require.NoError(t, err)
	preview, err := s.PreviewMetadataRules(t.Context(), rule.ID)
	require.NoError(t, err)
	require.Equal(t, previewReceipts, preview.Examined)
	// The newest receipt came from a file: it neither matches nor takes a place among those read.
	require.Equal(t, previewReceipts, preview.Changed)
	require.Len(t, preview.Items, previewItems)
	require.Equal(t, 1, scalar(t, s, `SELECT count(DISTINCT received_at) FROM ingest_events WHERE profile_id=1 AND file_format IS NULL`))
}

// TestRecordedResultIsSmall stores only the changed text and the rule versions.
func TestRecordedResultIsSmall(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	activeRule(t, s, videoSuffix)
	id := admitPlayer(t, s, 1, ingest.Snapshot{Title: "Song [Official Video]", Artist: "Artist", Release: "Album"}, 10)
	var result map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(recorded(t, s, id)[2:]), &result))
	require.Len(t, result, 2)
	require.Contains(t, result, "title")
	require.Contains(t, result, "rules")
	// A deleted receipt takes its result with it.
	execSQL(t, s, `DELETE FROM ingest_events WHERE receipt_id=?`, id)
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM ingest_normalizations`))
}
