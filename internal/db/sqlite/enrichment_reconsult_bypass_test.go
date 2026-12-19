package sqlite

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/enrichment"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/stretchr/testify/require"
)

// The user-requested reconsult must reach the external source even while the provider still holds
// the previous answer in memory; other listens keep using the cache. Each test below fails on the
// code before the correction, where the queued pass replays the cached answer and re-records the
// mark.

// TestReconsultBypassesSubsonicCache reproduces the reviewer scenario: the song is added to the
// library after an empty answer and the reconsult must fetch it in the same process.
func TestReconsultBypassesSubsonicCache(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	var searchCalls atomic.Int32
	added := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/search3":
			searchCalls.Add(1)
			if added {
				fmt.Fprintf(w, `{"subsonic-response":{"status":"ok","searchResult3":{"song":[{"id":"song","title":"Late","artist":"LateArtist","album":"LateAlbum","mediaType":"song","musicBrainzId":%q,"artists":[{"id":"artist","name":"LateArtist","musicBrainzId":%q}]}]}}}`, fixtureRecording, knownArtist174)
			} else {
				fmt.Fprint(w, `{"subsonic-response":{"status":"ok","searchResult3":{}}}`)
			}
		case "/rest/getSong":
			fmt.Fprint(w, `{"subsonic-response":{"status":"ok","song":{"id":"song","albumId":"album","title":"Late","artist":"LateArtist","album":"LateAlbum","year":2001}}}`)
		case "/rest/getAlbum":
			fmt.Fprint(w, `{"subsonic-response":{"status":"ok","album":{"id":"album","name":"LateAlbum"}}}`)
		}
	}))
	defer server.Close()
	provider, err := enrichment.NewSubsonic(server.URL, "", "test", time.Second, time.Nanosecond)
	require.NoError(t, err)
	registry := enrichment.NewRegistry()
	require.NoError(t, registry.Register(enrichment.SubsonicDescriptor, provider))
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), registry))
	snapshot := ingest.Snapshot{Title: "Late", Artist: "LateArtist", Release: "LateAlbum"}
	first := admitOccurrenceFixture(t, s, snapshot, 1700040000, "late-1")
	resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	_, err = s.ResolveNextEnrichmentChain(t.Context(), registry)
	require.NoError(t, err)
	occurrence := scalar(t, s, `SELECT occurrence_id FROM ingest_events WHERE receipt_id=?`, first)
	require.EqualValues(t, 1, searchCalls.Load())
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM enrichment_absences WHERE occurrence_id=?`, occurrence))

	added = true
	require.NoError(t, s.ReconsultEnrichmentAbsences(t.Context(), 1, []db.EnrichmentAbsenceRef{{Kind: db.EnrichmentAbsenceTrack, ID: int64(occurrence)}}))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM enrichment_absences WHERE occurrence_id=?`, occurrence))
	_, err = s.ResolveNextEnrichmentChain(t.Context(), registry)
	require.NoError(t, err)
	require.EqualValues(t, 2, searchCalls.Load(), "the reconsult reaches the source instead of the cached empty answer")
	require.Greater(t, scalar(t, s, `SELECT count(*) FROM descriptive_metadata WHERE occurrence_id=?`, occurrence), 0)
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM enrichment_absences WHERE occurrence_id=?`, occurrence))
}

// TestReconsultLeavesOtherListensOnCache keeps the memory cache for listens that come after the
// reconsulted pass; the fresh answer replaces the cached one.
func TestReconsultLeavesOtherListensOnCache(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	var searchCalls atomic.Int32
	added := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/search3":
			searchCalls.Add(1)
			if added {
				fmt.Fprintf(w, `{"subsonic-response":{"status":"ok","searchResult3":{"song":[{"id":"song","title":"Late","artist":"LateArtist","album":"LateAlbum","mediaType":"song","musicBrainzId":%q,"artists":[{"id":"artist","name":"LateArtist","musicBrainzId":%q}]}]}}}`, fixtureRecording, knownArtist174)
			} else {
				fmt.Fprint(w, `{"subsonic-response":{"status":"ok","searchResult3":{}}}`)
			}
		case "/rest/getSong":
			fmt.Fprint(w, `{"subsonic-response":{"status":"ok","song":{"id":"song","albumId":"album","title":"Late","artist":"LateArtist","album":"LateAlbum","year":2001}}}`)
		case "/rest/getAlbum":
			fmt.Fprint(w, `{"subsonic-response":{"status":"ok","album":{"id":"album","name":"LateAlbum"}}}`)
		}
	}))
	defer server.Close()
	provider, err := enrichment.NewSubsonic(server.URL, "", "test", time.Second, time.Nanosecond)
	require.NoError(t, err)
	registry := enrichment.NewRegistry()
	require.NoError(t, registry.Register(enrichment.SubsonicDescriptor, provider))
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), registry))
	snapshot := ingest.Snapshot{Title: "Late", Artist: "LateArtist", Release: "LateAlbum"}
	first := admitOccurrenceFixture(t, s, snapshot, 1700040000, "late-1")
	resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	_, err = s.ResolveNextEnrichmentChain(t.Context(), registry)
	require.NoError(t, err)
	occurrence := scalar(t, s, `SELECT occurrence_id FROM ingest_events WHERE receipt_id=?`, first)
	added = true
	require.NoError(t, s.ReconsultEnrichmentAbsences(t.Context(), 1, []db.EnrichmentAbsenceRef{{Kind: db.EnrichmentAbsenceTrack, ID: int64(occurrence)}}))
	_, err = s.ResolveNextEnrichmentChain(t.Context(), registry)
	require.NoError(t, err)
	require.EqualValues(t, 2, searchCalls.Load())
	require.Greater(t, scalar(t, s, `SELECT count(*) FROM descriptive_metadata WHERE occurrence_id=?`, occurrence), 0)
	// Two further listens of the same track must be served from the refreshed cache.
	for i := 0; i < 2; i++ {
		receipt := admitOccurrenceFixture(t, s, snapshot, 1700041000+int64(i), fmt.Sprintf("late-%d", i+2))
		resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
		_, err = s.ResolveNextEnrichmentChain(t.Context(), registry)
		require.NoError(t, err)
		require.EqualValues(t, 2, searchCalls.Load(), "listen %d must not reach the source again", receipt)
	}
}

// TestReconsultBypassesMusicBrainzIdentityCache covers the identity chain: the name search answer
// kept in memory must not answer the reconsult.
func TestReconsultBypassesMusicBrainzIdentityCache(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	var searchCalls atomic.Int32
	added := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/ws/2/recording" && r.URL.Query().Has("query"):
			searchCalls.Add(1)
			if added {
				fmt.Fprintf(w, `{"count":1,"recordings":[{"id":%q,"score":100,"releases":[{"title":"Album M"}],"artist-credit":[{"name":"Artist M","artist":{"id":%q}}]}]}`, fixtureRecording, knownArtist174)
			} else {
				fmt.Fprint(w, `{"count":0,"recordings":[]}`)
			}
		case strings.HasPrefix(r.URL.Path, "/ws/2/recording/"):
			fmt.Fprintf(w, `{"id":%q,"genres":[],"tags":[]}`, fixtureRecording)
		}
	}))
	defer server.Close()
	registry := enrichment.NewRegistry()
	require.NoError(t, registry.Register(enrichment.MusicBrainzDescriptor,
		newMusicBrainzProvider(t, server.URL, "test", chainMusicBrainzBudget{client: server.Client()})))
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), registry))
	snapshot := ingest.Snapshot{Title: "Track M", Artist: "Artist M", Release: "Album M"}
	first := admitOccurrenceFixture(t, s, snapshot, 1700042000, "mb-1")
	resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	_, err := s.ResolveNextEnrichmentChain(t.Context(), registry)
	require.NoError(t, err)
	occurrence := scalar(t, s, `SELECT occurrence_id FROM ingest_events WHERE receipt_id=?`, first)
	require.EqualValues(t, 1, searchCalls.Load())

	added = true
	require.NoError(t, s.ReconsultEnrichmentAbsences(t.Context(), 1, []db.EnrichmentAbsenceRef{{Kind: db.EnrichmentAbsenceTrack, ID: int64(occurrence)}}))
	_, err = s.ResolveNextEnrichmentChain(t.Context(), registry)
	require.NoError(t, err)
	require.EqualValues(t, 2, searchCalls.Load(), "the reconsulted identity search must reach MusicBrainz")
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM metadata_values WHERE profile_id=1 AND recording_id=(SELECT recording_id FROM occurrences WHERE id=?)
		AND value=? AND source='musicbrainz-search'`, occurrence, fixtureRecording))
	// A later listen stays on the refreshed identity cache.
	third := admitOccurrenceFixture(t, s, snapshot, 1700043000, "mb-3")
	resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	_, err = s.ResolveNextEnrichmentChain(t.Context(), registry)
	require.NoError(t, err)
	require.EqualValues(t, 2, searchCalls.Load(), "listen %s must not repeat the identity search", third)
}

// TestReconsultBypassesListenBrainzCache covers the token-bound source: the mapper answer kept in
// memory must not answer the reconsult.
func TestReconsultBypassesListenBrainzCache(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	approveListenBrainz175(t, s, 1, enrichment.ListenBrainzBase, "profile-one")
	var calls atomic.Int32
	added := false
	client := listenBrainz175Fixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if added {
			fmt.Fprintf(w, `{"recording_mbid":%q,"recording_name":"Track L","artist_credit_name":"Artist L","release_name":"Album L","artist_mbids":[]}`, fixtureRecording)
		} else {
			fmt.Fprint(w, `{}`)
		}
	})
	registry := enrichment.NewRegistry()
	require.NoError(t, registry.Register(enrichment.ListenBrainzDescriptor, enrichment.NewListenBrainzProvider(client)))
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), registry))
	snapshot := ingest.Snapshot{Title: "Track L", Artist: "Artist L", Release: "Album L"}
	first := admitOccurrenceFixture(t, s, snapshot, 1700044000, "lb-1")
	resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	_, err := s.ResolveNextEnrichmentChain(t.Context(), registry)
	require.NoError(t, err)
	occurrence := scalar(t, s, `SELECT occurrence_id FROM ingest_events WHERE receipt_id=?`, first)
	require.EqualValues(t, 1, calls.Load())

	added = true
	require.NoError(t, s.ReconsultEnrichmentAbsences(t.Context(), 1, []db.EnrichmentAbsenceRef{{Kind: db.EnrichmentAbsenceTrack, ID: int64(occurrence)}}))
	_, err = s.ResolveNextEnrichmentChain(t.Context(), registry)
	require.NoError(t, err)
	require.EqualValues(t, 2, calls.Load(), "the reconsulted mapper lookup must reach ListenBrainz")
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM metadata_values WHERE profile_id=1 AND recording_id=(SELECT recording_id FROM occurrences WHERE id=?)
		AND value=? AND source='listenbrainz-lookup'`, occurrence, fixtureRecording))
}

// TestReconsultBypassesPendingWork covers work already queued for the entity: the pass that runs
// after the request must not reuse the cached empty answer.
func TestReconsultBypassesPendingWork(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	var searchCalls atomic.Int32
	added := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/search3":
			searchCalls.Add(1)
			if added {
				fmt.Fprintf(w, `{"subsonic-response":{"status":"ok","searchResult3":{"song":[{"id":"song","title":"Late","artist":"LateArtist","album":"LateAlbum","mediaType":"song","musicBrainzId":%q,"artists":[{"id":"artist","name":"LateArtist","musicBrainzId":%q}]}]}}}`, fixtureRecording, knownArtist174)
			} else {
				fmt.Fprint(w, `{"subsonic-response":{"status":"ok","searchResult3":{}}}`)
			}
		case "/rest/getSong":
			fmt.Fprint(w, `{"subsonic-response":{"status":"ok","song":{"id":"song","albumId":"album","title":"Late","artist":"LateArtist","album":"LateAlbum","year":2001}}}`)
		case "/rest/getAlbum":
			fmt.Fprint(w, `{"subsonic-response":{"status":"ok","album":{"id":"album","name":"LateAlbum"}}}`)
		}
	}))
	defer server.Close()
	provider, err := enrichment.NewSubsonic(server.URL, "", "test", time.Second, time.Nanosecond)
	require.NoError(t, err)
	registry := enrichment.NewRegistry()
	require.NoError(t, registry.Register(enrichment.SubsonicDescriptor, provider))
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), registry))
	snapshot := ingest.Snapshot{Title: "Late", Artist: "LateArtist", Release: "LateAlbum"}
	first := admitOccurrenceFixture(t, s, snapshot, 1700045000, "late-1")
	resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	_, err = s.ResolveNextEnrichmentChain(t.Context(), registry)
	require.NoError(t, err)
	occurrence := scalar(t, s, `SELECT occurrence_id FROM ingest_events WHERE receipt_id=?`, first)
	// A second listen leaves its job pending in the queue.
	second := admitOccurrenceFixture(t, s, snapshot, 1700045100, "late-2")
	resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	require.Equal(t, "pending", jobState(t, s, second))

	added = true
	require.NoError(t, s.ReconsultEnrichmentAbsences(t.Context(), 1, []db.EnrichmentAbsenceRef{{Kind: db.EnrichmentAbsenceTrack, ID: int64(occurrence)}}))
	_, err = s.ResolveNextEnrichmentChain(t.Context(), registry)
	require.NoError(t, err)
	require.EqualValues(t, 2, searchCalls.Load(), "the pending work must consult the source after the request")
	require.Greater(t, scalar(t, s, `SELECT count(*) FROM descriptive_metadata WHERE occurrence_id=?`, occurrence), 0)
}

// TestReconsultFailureDropsSubsonicAnswer covers the failure rule for Navidrome: a failed
// reconsult stores nothing, removes the previous in-memory answer, and the next listen of the same
// track consults the server again.
func TestReconsultFailureDropsSubsonicAnswer(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	var searchCalls atomic.Int32
	added, down := false, false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down {
			searchCalls.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		switch r.URL.Path {
		case "/rest/search3":
			searchCalls.Add(1)
			if added {
				fmt.Fprintf(w, `{"subsonic-response":{"status":"ok","searchResult3":{"song":[{"id":"song","title":"Late","artist":"LateArtist","album":"LateAlbum","mediaType":"song","musicBrainzId":%q,"artists":[{"id":"artist","name":"LateArtist","musicBrainzId":%q}]}]}}}`, fixtureRecording, knownArtist174)
			} else {
				fmt.Fprint(w, `{"subsonic-response":{"status":"ok","searchResult3":{}}}`)
			}
		case "/rest/getSong":
			fmt.Fprint(w, `{"subsonic-response":{"status":"ok","song":{"id":"song","albumId":"album","title":"Late","artist":"LateArtist","album":"LateAlbum","year":2001}}}`)
		case "/rest/getAlbum":
			fmt.Fprint(w, `{"subsonic-response":{"status":"ok","album":{"id":"album","name":"LateAlbum"}}}`)
		}
	}))
	defer server.Close()
	provider, err := enrichment.NewSubsonic(server.URL, "", "test", time.Second, time.Nanosecond)
	require.NoError(t, err)
	registry := enrichment.NewRegistry()
	require.NoError(t, registry.Register(enrichment.SubsonicDescriptor, provider))
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), registry))
	snapshot := ingest.Snapshot{Title: "Late", Artist: "LateArtist", Release: "LateAlbum"}
	first := admitOccurrenceFixture(t, s, snapshot, 1700046000, "late-1")
	resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	_, err = s.ResolveNextEnrichmentChain(t.Context(), registry)
	require.NoError(t, err)
	occurrence := scalar(t, s, `SELECT occurrence_id FROM ingest_events WHERE receipt_id=?`, first)
	require.EqualValues(t, 1, searchCalls.Load())
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM enrichment_absences WHERE occurrence_id=?`, occurrence))

	added, down = true, true
	require.NoError(t, s.ReconsultEnrichmentAbsences(t.Context(), 1, []db.EnrichmentAbsenceRef{{Kind: db.EnrichmentAbsenceTrack, ID: int64(occurrence)}}))
	_, err = s.ResolveNextEnrichmentChain(t.Context(), registry)
	require.NoError(t, err)
	require.EqualValues(t, 3, searchCalls.Load(), "the failed consultation reaches the source (identity and metadata)")
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM enrichment_absences WHERE occurrence_id=?`, occurrence), "failure never re-records the mark")
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM descriptive_metadata WHERE occurrence_id=?`, occurrence))
	// The failed consultation removed the previous in-memory answer: the next listen asks again.
	down = false
	later := admitOccurrenceFixture(t, s, snapshot, 1700047000, "late-3")
	resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	_, err = s.ResolveNextEnrichmentChain(t.Context(), registry)
	require.NoError(t, err)
	require.EqualValues(t, 4, searchCalls.Load(), "listen %s must consult the source after the failed reconsult", later)
	require.Greater(t, scalar(t, s, `SELECT count(*) FROM descriptive_metadata WHERE occurrence_id=?`, occurrence), 0)
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM enrichment_absences WHERE occurrence_id=?`, occurrence))
}

// TestReconsultFailureDropsMusicBrainzAnswer covers the same failure rule for the MusicBrainz
// identity cache.
func TestReconsultFailureDropsMusicBrainzAnswer(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	var searchCalls atomic.Int32
	added, down := false, false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/ws/2/recording" && r.URL.Query().Has("query"):
			searchCalls.Add(1)
			if down {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			if added {
				fmt.Fprintf(w, `{"count":1,"recordings":[{"id":%q,"score":100,"releases":[{"title":"Album M"}],"artist-credit":[{"name":"Artist M","artist":{"id":%q}}]}]}`, fixtureRecording, knownArtist174)
			} else {
				fmt.Fprint(w, `{"count":0,"recordings":[]}`)
			}
		case strings.HasPrefix(r.URL.Path, "/ws/2/recording/"):
			fmt.Fprintf(w, `{"id":%q,"genres":[],"tags":[]}`, fixtureRecording)
		}
	}))
	defer server.Close()
	registry := enrichment.NewRegistry()
	require.NoError(t, registry.Register(enrichment.MusicBrainzDescriptor,
		newMusicBrainzProvider(t, server.URL, "test", chainMusicBrainzBudget{client: server.Client()})))
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), registry))
	snapshot := ingest.Snapshot{Title: "Track M", Artist: "Artist M", Release: "Album M"}
	first := admitOccurrenceFixture(t, s, snapshot, 1700046000, "mb-1")
	resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	_, err := s.ResolveNextEnrichmentChain(t.Context(), registry)
	require.NoError(t, err)
	occurrence := scalar(t, s, `SELECT occurrence_id FROM ingest_events WHERE receipt_id=?`, first)
	require.EqualValues(t, 1, searchCalls.Load())

	added, down = true, true
	require.NoError(t, s.ReconsultEnrichmentAbsences(t.Context(), 1, []db.EnrichmentAbsenceRef{{Kind: db.EnrichmentAbsenceTrack, ID: int64(occurrence)}}))
	_, err = s.ResolveNextEnrichmentChain(t.Context(), registry)
	require.NoError(t, err)
	require.EqualValues(t, 2, searchCalls.Load(), "the failed consultation reaches the service")
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM metadata_values WHERE profile_id=1 AND recording_id=(SELECT recording_id FROM occurrences WHERE id=?) AND source='musicbrainz-search'`, occurrence))
	down = false
	later := admitOccurrenceFixture(t, s, snapshot, 1700047000, "mb-3")
	resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	_, err = s.ResolveNextEnrichmentChain(t.Context(), registry)
	require.NoError(t, err)
	require.EqualValues(t, 3, searchCalls.Load(), "listen %s must repeat the identity search after the failed reconsult", later)
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM metadata_values WHERE profile_id=1 AND recording_id=(SELECT recording_id FROM occurrences WHERE id=?)
		AND value=? AND source='musicbrainz-search'`, occurrence, fixtureRecording))
}

// TestReconsultFailureDropsListenBrainzAnswer covers the same failure rule for the mapper cache of
// the credential-bound source.
func TestReconsultFailureDropsListenBrainzAnswer(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	approveListenBrainz175(t, s, 1, enrichment.ListenBrainzBase, "profile-one")
	var calls atomic.Int32
	added, down := false, false
	client := listenBrainz175Fixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if down {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if added {
			fmt.Fprintf(w, `{"recording_mbid":%q,"recording_name":"Track L","artist_credit_name":"Artist L","release_name":"Album L","artist_mbids":[]}`, fixtureRecording)
		} else {
			fmt.Fprint(w, `{}`)
		}
	})
	registry := enrichment.NewRegistry()
	require.NoError(t, registry.Register(enrichment.ListenBrainzDescriptor, enrichment.NewListenBrainzProvider(client)))
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), registry))
	snapshot := ingest.Snapshot{Title: "Track L", Artist: "Artist L", Release: "Album L"}
	first := admitOccurrenceFixture(t, s, snapshot, 1700046000, "lb-1")
	resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	_, err := s.ResolveNextEnrichmentChain(t.Context(), registry)
	require.NoError(t, err)
	occurrence := scalar(t, s, `SELECT occurrence_id FROM ingest_events WHERE receipt_id=?`, first)
	require.EqualValues(t, 1, calls.Load())

	added, down = true, true
	require.NoError(t, s.ReconsultEnrichmentAbsences(t.Context(), 1, []db.EnrichmentAbsenceRef{{Kind: db.EnrichmentAbsenceTrack, ID: int64(occurrence)}}))
	_, err = s.ResolveNextEnrichmentChain(t.Context(), registry)
	require.NoError(t, err)
	require.EqualValues(t, 2, calls.Load(), "the failed consultation reaches the mapper")
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM metadata_values WHERE profile_id=1 AND recording_id=(SELECT recording_id FROM occurrences WHERE id=?) AND source='listenbrainz-lookup'`, occurrence))
	down = false
	later := admitOccurrenceFixture(t, s, snapshot, 1700047000, "lb-3")
	resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	_, err = s.ResolveNextEnrichmentChain(t.Context(), registry)
	require.NoError(t, err)
	require.EqualValues(t, 3, calls.Load(), "listen %s must repeat the mapper lookup after the failed reconsult", later)
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM metadata_values WHERE profile_id=1 AND recording_id=(SELECT recording_id FROM occurrences WHERE id=?)
		AND value=? AND source='listenbrainz-lookup'`, occurrence, fixtureRecording))
}
