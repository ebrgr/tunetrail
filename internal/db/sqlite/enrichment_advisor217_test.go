package sqlite

import (
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/enrichment"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/stretchr/testify/require"
)

// TestAdvisor217RelistenRestoresNavAndRelease verifies partial markers after pruning.
func TestAdvisor217RelistenRestoresNavAndRelease(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	navCalls, releaseCalls := 0, 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/rest/search3":
			navCalls++
			fmt.Fprint(w, `{"subsonic-response":{"status":"ok","searchResult3":{"song":[{"id":"song","title":"Back","artist":"BackArtist","album":"BackAlbum","mediaType":"song"}]}}}`)
		case r.URL.Path == "/rest/getSong":
			navCalls++
			fmt.Fprint(w, `{"subsonic-response":{"status":"ok","song":{"id":"song","albumId":"album","title":"Back","artist":"BackArtist","album":"BackAlbum","year":2005,"genres":[{"name":"Rock"}]}}}`)
		case r.URL.Path == "/rest/getAlbum":
			navCalls++
			fmt.Fprint(w, `{"subsonic-response":{"status":"ok","album":{"id":"album","name":"BackAlbum","genres":[{"name":"Rock"}]}}}`)
		case strings.HasPrefix(r.URL.Path, "/ws/2/release/"):
			releaseCalls++
			fmt.Fprintf(w, `{"id":%q,"date":"2001","genres":[{"name":"rock","count":3}]}`, correctionRelease)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	snap := ingest.Snapshot{Title: "Back", Artist: "BackArtist", Release: "BackAlbum", ReleaseMBID: correctionRelease}
	var receipts []string
	for i := 0; i < 3; i++ {
		p, err := enrichment.NewSubsonic(server.URL, "", "test", time.Second, time.Nanosecond)
		require.NoError(t, err)
		r := enrichment.NewRegistry()
		require.NoError(t, r.Register(enrichment.SubsonicDescriptor, p))
		require.NoError(t, r.Register(enrichment.MusicBrainzDescriptor, newMusicBrainzProvider(t, server.URL, "test", chainMusicBrainzBudget{client: server.Client()})))
		require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), r))
		receipt := admitOccurrenceFixture(t, s, snap, 1700020000+int64(i*100), fmt.Sprintf("back-%d", i))
		receipts = append(receipts, receipt)
		resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
		_, err = s.ResolveNextEnrichmentChain(t.Context(), r)
		require.NoError(t, err)
		if i == 0 {
			require.Equal(t, 3, navCalls)
			require.Equal(t, 1, releaseCalls)
			require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM enrichment_absences WHERE partial=1`))
		} else if i == 1 {
			// While values still exist, restarting providers must not trigger another lookup.
			require.Equal(t, 3, navCalls)
			require.Equal(t, 1, releaseCalls)
			for _, id := range receipts {
				var event string
				require.NoError(t, s.db.QueryRow(`SELECT event_id FROM ingest_events WHERE receipt_id=?`, id).Scan(&event))
				require.NoError(t, s.DeleteListenEvent(db.WithProfile(t.Context(), 1), event))
			}
			require.Zero(t, scalar(t, s, `SELECT count(*) FROM descriptive_metadata WHERE occurrence_id IS NOT NULL OR release_id IS NOT NULL`))
			require.Greater(t, scalar(t, s, `SELECT count(*) FROM enrichment_absences`), 0)
		} else {
			require.Equal(t, 6, navCalls)
			require.Equal(t, 2, releaseCalls)
			require.Greater(t, scalar(t, s, `SELECT count(*) FROM descriptive_metadata WHERE occurrence_id IS NOT NULL`), 0)
			require.Greater(t, scalar(t, s, `SELECT count(*) FROM descriptive_metadata m JOIN metadata_sources src ON src.id=m.source_id WHERE m.release_id IS NOT NULL AND src.source='musicbrainz-search'`), 0)
		}
	}
}

// TestAdvisor217RecordingArtistMarkers checks all three per-entity marker read paths.
func TestAdvisor217RecordingArtistMarkers(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	receipt := chainReceipt(t, s, "Advisor", 1700021000)
	var occurrence, recording, artist int64
	require.NoError(t, s.db.QueryRow(`SELECT occurrence_id,recording_id FROM ingest_events WHERE receipt_id=?`, receipt).Scan(&occurrence, &recording))
	require.NoError(t, s.db.QueryRow(`SELECT artist_id FROM artist_aliases WHERE alias='Advisor artist'`).Scan(&artist))
	c := enrichmentClaim{profile: 1, occurrence: occurrence, recording: recording, artists: map[string]int64{"Advisor artist": artist}}
	snap := ingest.Snapshot{Recording: fixtureRecording, Artist: "Advisor artist", ArtistMBIDs: []string{"33333333-3333-4333-8333-333333333333"}}
	err := s.withIngestWriter(t.Context(), func(tx *sql.Conn) error {
		for _, target := range []enrichment.MetadataTarget{{Entity: "recording", MBID: fixtureRecording}, {Entity: "artist", Name: "Advisor artist", MBID: snap.ArtistMBIDs[0]}} {
			d := enrichment.Declaration{Entity: target.Entity, Name: target.Name, Field: "genre", Value: "Rock", Source: enrichment.MusicBrainzDescriptor.Source, ObservedAt: time.Now()}
			if err := writeDescriptiveDeclaration(t.Context(), tx, c, "fixture", d); err != nil {
				return err
			}
			if err := storeEnrichmentAbsence(t.Context(), tx, c, d.Source, "fixture", target, true); err != nil {
				return err
			}
		}
		return nil
	})
	require.NoError(t, err)
	targets, err := s.metadataTargets(t.Context(), c, snap, nil, enrichment.MusicBrainzDescriptor.Source, "fixture")
	require.NoError(t, err)
	require.Empty(t, targets)
	var event string
	require.NoError(t, s.db.QueryRow(`SELECT event_id FROM ingest_events WHERE receipt_id=?`, receipt).Scan(&event))
	require.NoError(t, s.DeleteListenEvent(db.WithProfile(t.Context(), 1), event))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM descriptive_metadata`))
	targets, err = s.metadataTargets(t.Context(), c, snap, nil, enrichment.MusicBrainzDescriptor.Source, "fixture")
	require.NoError(t, err)
	require.Len(t, targets, 2)
}

// TestAdvisor217EmptyMarkersSurviveDeletion keeps definitive empty results across listens.
func TestAdvisor217EmptyMarkersSurviveDeletion(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	navCalls, metadataCalls := 0, 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rest/search3" {
			navCalls++
			fmt.Fprint(w, `{"subsonic-response":{"status":"ok","searchResult3":{"song":[]}}}`)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/ws/2/") {
			metadataCalls++
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()
	snap := ingest.Snapshot{Title: "No data", Artist: "No data artist", Release: "No data album", Recording: fixtureRecording, ReleaseMBID: correctionRelease, ArtistMBIDs: []string{"33333333-3333-4333-8333-333333333333"}}
	for i := 0; i < 2; i++ {
		p, err := enrichment.NewSubsonic(server.URL, "", "test", time.Second, time.Nanosecond)
		require.NoError(t, err)
		r := enrichment.NewRegistry()
		require.NoError(t, r.Register(enrichment.SubsonicDescriptor, p))
		require.NoError(t, r.Register(enrichment.MusicBrainzDescriptor, newMusicBrainzProvider(t, server.URL, "test", chainMusicBrainzBudget{client: server.Client()})))
		require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), r))
		receipt := admitOccurrenceFixture(t, s, snap, 1700022000+int64(i*100), fmt.Sprintf("empty-%d", i))
		resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
		_, err = s.ResolveNextEnrichmentChain(t.Context(), r)
		require.NoError(t, err)
		if i == 0 {
			require.Equal(t, 1, navCalls)
			require.Equal(t, 3, metadataCalls)
			require.Equal(t, 4, scalar(t, s, `SELECT count(*) FROM enrichment_absences WHERE partial=0`))
			var event string
			require.NoError(t, s.db.QueryRow(`SELECT event_id FROM ingest_events WHERE receipt_id=?`, receipt).Scan(&event))
			require.NoError(t, s.DeleteListenEvent(db.WithProfile(t.Context(), 1), event))
		} else {
			require.Equal(t, 1, navCalls)
			require.Equal(t, 3, metadataCalls)
		}
	}
}

// TestAdvisor217MarkerClassificationByInstance binds partial status to the exact source instance.
func TestAdvisor217MarkerClassificationByInstance(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	receipt := chainReceipt(t, s, "Instance", 1700023000)
	var occurrence, recording int64
	require.NoError(t, s.db.QueryRow(`SELECT occurrence_id,recording_id FROM ingest_events WHERE receipt_id=?`, receipt).Scan(&occurrence, &recording))
	c := enrichmentClaim{profile: 1, occurrence: occurrence, recording: recording}
	target := enrichment.MetadataTarget{Entity: "recording", MBID: fixtureRecording}
	write := func(instance string, withValue bool) {
		t.Helper()
		err := s.withIngestWriter(t.Context(), func(tx *sql.Conn) error {
			if withValue {
				d := enrichment.Declaration{Entity: "recording", Field: "genre", Value: "Rock", Source: enrichment.MusicBrainzDescriptor.Source, ObservedAt: time.Now()}
				if err := writeDescriptiveDeclaration(t.Context(), tx, c, instance, d); err != nil {
					return err
				}
			}
			return storeEnrichmentAbsence(t.Context(), tx, c, enrichment.MusicBrainzDescriptor.Source, "fixture", target, true)
		})
		require.NoError(t, err)
	}
	write("other-instance", true)
	require.Zero(t, scalar(t, s, `SELECT partial FROM enrichment_absences`))
	targets, err := s.metadataTargets(t.Context(), c, ingest.Snapshot{Recording: fixtureRecording}, nil, enrichment.MusicBrainzDescriptor.Source, "fixture")
	require.NoError(t, err)
	require.Empty(t, targets)
	// Simulate an existing value from the same instance, independent of source-wide limits.
	execSQL(t, s, `INSERT INTO descriptive_metadata(profile_id,occurrence_id,source_id,kind,value,observed_at) SELECT 1,?,id,'genre','Jazz','2026-01-01' FROM metadata_sources WHERE instance='fixture'`, occurrence)
	write("fixture", false)
	require.Equal(t, 1, scalar(t, s, `SELECT partial FROM enrichment_absences`))
	execSQL(t, s, `DELETE FROM descriptive_metadata WHERE source_id=(SELECT id FROM metadata_sources WHERE instance='fixture')`)
	targets, err = s.metadataTargets(t.Context(), c, ingest.Snapshot{Recording: fixtureRecording}, nil, enrichment.MusicBrainzDescriptor.Source, "fixture")
	require.NoError(t, err)
	require.Len(t, targets, 1)
}

// TestAdvisor217RelistenRestoresRecordingAndArtist exercises both MusicBrainz entity paths.
func TestAdvisor217RelistenRestoresRecordingAndArtist(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		fmt.Fprintf(w, `{"id":%q,"genres":[{"name":"Rock","count":4}]}`, id)
	}))
	defer server.Close()
	artistID := "33333333-3333-4333-8333-333333333333"
	snap := ingest.Snapshot{Title: "Artist return", Artist: "Artist return artist", Release: "Album", Recording: fixtureRecording, ArtistMBIDs: []string{artistID}}
	var receipts []string
	for i := 0; i < 3; i++ {
		r := enrichment.NewRegistry()
		require.NoError(t, r.Register(enrichment.MusicBrainzDescriptor, newMusicBrainzProvider(t, server.URL, "test", chainMusicBrainzBudget{client: server.Client()})))
		require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), r))
		receipt := admitOccurrenceFixture(t, s, snap, 1700024000+int64(i*100), fmt.Sprintf("return-%d", i))
		receipts = append(receipts, receipt)
		resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
		_, err := s.ResolveNextEnrichmentChain(t.Context(), r)
		require.NoError(t, err)
		if i == 0 {
			require.Equal(t, 2, calls)
			var occurrence, recording, artist int64
			require.NoError(t, s.db.QueryRow(`SELECT occurrence_id,recording_id FROM ingest_events WHERE receipt_id=?`, receipt).Scan(&occurrence, &recording))
			require.NoError(t, s.db.QueryRow(`SELECT artist_id FROM artist_aliases WHERE alias=?`, snap.Artist).Scan(&artist))
			c := enrichmentClaim{profile: 1, occurrence: occurrence, recording: recording, artists: map[string]int64{snap.Artist: artist}}
			err = s.withIngestWriter(t.Context(), func(tx *sql.Conn) error {
				for _, target := range []enrichment.MetadataTarget{{Entity: "recording", MBID: fixtureRecording}, {Entity: "artist", Name: snap.Artist, MBID: artistID}} {
					if err := storeEnrichmentAbsence(t.Context(), tx, c, enrichment.MusicBrainzDescriptor.Source, server.URL, target, true); err != nil {
						return err
					}
				}
				return nil
			})
			require.NoError(t, err)
		} else if i == 1 {
			require.Equal(t, 2, calls)
			for _, id := range receipts {
				var event string
				require.NoError(t, s.db.QueryRow(`SELECT event_id FROM ingest_events WHERE receipt_id=?`, id).Scan(&event))
				require.NoError(t, s.DeleteListenEvent(db.WithProfile(t.Context(), 1), event))
			}
			require.Zero(t, scalar(t, s, `SELECT count(*) FROM descriptive_metadata`))
		} else {
			require.Equal(t, 4, calls)
			require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM descriptive_metadata WHERE occurrence_id IS NOT NULL`))
			require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM descriptive_metadata WHERE artist_id IS NOT NULL`))
		}
	}
}
