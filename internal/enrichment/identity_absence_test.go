package enrichment

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/stretchr/testify/require"
)

// TestIdentityAbsenceProviders proves that only a real empty answer marks an identity miss.
func TestIdentityAbsenceProviders(t *testing.T) {
	snapshot := ingest.Snapshot{Title: "Title", Artist: "Artist", Release: "Album"}
	t.Run("navidrome-subsonic", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `{"subsonic-response":{"status":"ok","searchResult3":{}}}`)
		}))
		defer server.Close()
		provider, err := NewSubsonic(server.URL, "", "test", time.Second, time.Nanosecond)
		require.NoError(t, err)
		require.True(t, provider.Lookup(t.Context(), Request{Snapshot: snapshot, Chain: ChainIdentity}).IdentityAbsent)
		invalid := snapshot
		invalid.TruncatedFields = 1
		require.False(t, provider.Lookup(t.Context(), Request{Snapshot: invalid, Chain: ChainIdentity}).IdentityAbsent)
	})
	t.Run("musicbrainz", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"count":0,"recordings":[]}`) }))
		defer server.Close()
		provider := newMusicBrainz(t, server.URL, "test", &mbCountingBudget{client: server.Client()})
		require.True(t, provider.Lookup(t.Context(), Request{Snapshot: snapshot, Chain: ChainIdentity}).IdentityAbsent)
		invalid := snapshot
		invalid.Title = ""
		require.False(t, provider.Lookup(t.Context(), Request{Snapshot: invalid, Chain: ChainIdentity}).IdentityAbsent)
	})
	t.Run("listenbrainz", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{}`) }))
		defer server.Close()
		client := NewListenBrainz("test", server.Client().Transport)
		client.endpoint = server.URL
		req := ListenBrainzRequest{Snapshot: snapshot, Recording: true}
		require.True(t, client.Lookup(t.Context(), "fixture-token", req).IdentityAbsent)
		require.False(t, client.Lookup(t.Context(), "", req).IdentityAbsent)
	})
}

// TestListenBrainzAmbiguousCreditNeverMarks preserves an unresolved duplicate credit for retry.
func TestListenBrainzAmbiguousCreditNeverMarks(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"recording_mbid":%q,"recording_name":"Title","artist_credit_name":"Artist","release_name":"Album","artist_mbids":[%q],"metadata":{"artist":{"artists":[{"name":"Artist","artist_mbid":%q},{"name":"Artist","artist_mbid":%q}]}}}`, recordingID, artistID, artistID, artistID)
	}))
	defer server.Close()
	client := NewListenBrainz("test", server.Client().Transport)
	client.endpoint = server.URL
	result := client.Lookup(t.Context(), "fixture-token", ListenBrainzRequest{Snapshot: ingest.Snapshot{Title: "Title", Artist: "Artist", Release: "Album", Recording: recordingID}, Artists: []string{"Artist"}})
	require.Equal(t, Absent, result.Status)
	require.False(t, result.IdentityAbsent)
}
