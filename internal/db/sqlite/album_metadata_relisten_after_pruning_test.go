package sqlite

import (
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

// TestAlbumOnlyRelisten verifies album-only answers survive pruning and relistening.
func TestAlbumOnlyRelisten(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	navCalls, releaseCalls := 0, 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/rest/search3":
			navCalls++
			fmt.Fprint(w, `{"subsonic-response":{"status":"ok","searchResult3":{"song":[{"id":"song","title":"Back","artist":"BackArtist","album":"BackAlbum","mediaType":"song"}]}}}`)
		case r.URL.Path == "/rest/getSong":
			navCalls++
			fmt.Fprint(w, `{"subsonic-response":{"status":"ok","song":{"id":"song","albumId":"album","title":"Back","artist":"BackArtist","album":"BackAlbum"}}}`)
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
			require.Greater(t, scalar(t, s, `SELECT count(*) FROM descriptive_metadata m JOIN metadata_sources src ON src.id=m.source_id WHERE m.release_id IS NOT NULL AND src.source=?`, enrichment.SubsonicDescriptor.Source), 0)
			require.Greater(t, scalar(t, s, `SELECT count(*) FROM descriptive_metadata m JOIN metadata_sources src ON src.id=m.source_id WHERE m.release_id IS NOT NULL AND src.source='musicbrainz-search'`), 0)
		}
	}
}
