package enrichment

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/stretchr/testify/require"
)

// albumServer answers for one album with any number of songs and one artist that has no
// MusicBrainz ID, so every track needs getSong, getAlbum and getArtist. It counts each endpoint.
type albumServer struct {
	*httptest.Server
	mu    sync.Mutex
	calls map[string]int
	// failAlbum makes the next getAlbum requests fail.
	failAlbum int
}

func newAlbumServer(t *testing.T) *albumServer {
	a := &albumServer{calls: map[string]int{}}
	a.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		endpoint := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		a.mu.Lock()
		a.calls[endpoint]++
		fail := endpoint == "getAlbum" && a.failAlbum > 0
		if fail {
			a.failAlbum--
		}
		a.mu.Unlock()
		if fail {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		require.NoError(t, r.ParseForm())
		title := r.Form.Get("query") + strings.TrimPrefix(r.Form.Get("id"), "song-")
		song := `{"id":"song-` + title + `","albumId":"album-1","title":"` + title + `","artist":"Artist","artistId":"artist-1","album":"Album","mediaType":"song"}`
		switch endpoint {
		case "search3":
			_, _ = w.Write([]byte(`{"subsonic-response":{"status":"ok","searchResult3":{"song":[` + song + `]}}}`))
		case "getSong":
			_, _ = w.Write([]byte(`{"subsonic-response":{"status":"ok","song":` + song + `}}`))
		case "getAlbum":
			_, _ = w.Write([]byte(`{"subsonic-response":{"status":"ok","album":{"id":"album-1","name":"Album","musicBrainzId":"AAAAAAAA-AAAA-4AAA-8AAA-AAAAAAAAAAAA","genres":[{"name":"Indie"}]}}}`))
		case "getArtist":
			_, _ = w.Write([]byte(`{"subsonic-response":{"status":"ok","artist":{"id":"artist-1","name":"Artist"}}}`))
		}
	}))
	t.Cleanup(a.Close)
	return a
}

// count returns the requests seen for one endpoint.
func (a *albumServer) count(endpoint string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.calls[endpoint]
}

// albumTrack asks for one track of the album as the given profile.
func albumTrack(profile int32, title string) Request {
	return Request{ProfileID: profile, Chain: ChainIdentity, Snapshot: ingest.Snapshot{Title: title, Artist: "Artist", Release: "Album"}}
}

// TestSubsonicAlbumAndArtistAreRequestedOncePerAlbum covers #85: the tracks of an album share one
// getAlbum and one getArtist while the answer is valid, and the answer is never shared between
// profiles, accounts or servers, nor kept after a failure or past a reconsult.
func TestSubsonicAlbumAndArtistAreRequestedOncePerAlbum(t *testing.T) {
	server := newAlbumServer(t)
	c, err := NewSubsonic(server.URL, "u=one&t=secret", "test", time.Second, time.Nanosecond)
	require.NoError(t, err)
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }
	for _, title := range []string{"One", "Two", "Three"} {
		result := c.Lookup(t.Context(), albumTrack(1, title))
		require.Equal(t, Found, result.Status, title)
		// Every track still gets the album data, from the server or from the kept answer.
		require.Contains(t, result.Declarations, Declaration{Entity: "release", Field: "genre", Value: "Indie", Source: sourceSubsonic, ObservedAt: result.Declarations[0].ObservedAt}, title)
		// The album ID of the server's tags is declared with each track (#85).
		require.Contains(t, result.Declarations, Declaration{Entity: "release", Field: "musicbrainz_id", Value: albumA, Source: sourceSubsonic, ObservedAt: result.Declarations[0].ObservedAt}, title)
	}
	require.Equal(t, 3, server.count("search3"))
	require.Equal(t, 3, server.count("getSong"))
	require.Equal(t, 1, server.count("getAlbum"))
	require.Equal(t, 1, server.count("getArtist"))

	// Another profile never reuses the answer.
	require.Equal(t, Found, c.Lookup(t.Context(), albumTrack(2, "One")).Status)
	require.Equal(t, 2, server.count("getAlbum"))
	require.Equal(t, 2, server.count("getArtist"))

	// Another account on the same server has its own provider and its own answers.
	other, err := NewSubsonic(server.URL, "u=two&t=secret", "test", time.Second, time.Nanosecond)
	require.NoError(t, err)
	require.NotEqual(t, c.Instance(), other.Instance())
	require.Equal(t, Found, other.Lookup(t.Context(), albumTrack(1, "One")).Status)
	require.Equal(t, 3, server.count("getAlbum"))

	// A reconsult reaches the server and replaces the kept answer.
	fresh := albumTrack(1, "One")
	fresh.BypassCache = true
	require.Equal(t, Found, c.Lookup(t.Context(), fresh).Status)
	require.Equal(t, 4, server.count("getAlbum"))
	require.Equal(t, Found, c.Lookup(t.Context(), albumTrack(1, "Four")).Status)
	require.Equal(t, 4, server.count("getAlbum"))

	// The answer expires with the result cache.
	now = now.Add(lookupCacheTTL)
	require.Equal(t, Found, c.Lookup(t.Context(), albumTrack(1, "Five")).Status)
	require.Equal(t, 5, server.count("getAlbum"))
}

// TestSubsonicFailedAlbumIsNotKept asks again after a failed getAlbum instead of replaying it.
func TestSubsonicFailedAlbumIsNotKept(t *testing.T) {
	server := newAlbumServer(t)
	server.failAlbum = 1
	c, err := NewSubsonic(server.URL, "", "test", time.Second, time.Nanosecond)
	require.NoError(t, err)
	failed := c.Lookup(t.Context(), albumTrack(1, "One"))
	require.True(t, failed.Retryable)
	require.Equal(t, Found, c.Lookup(t.Context(), albumTrack(1, "Two")).Status)
	require.Equal(t, 2, server.count("getAlbum"))
	require.Equal(t, Found, c.Lookup(t.Context(), albumTrack(1, "Three")).Status)
	require.Equal(t, 2, server.count("getAlbum"))
}

// TestSubsonicSearchReadsTheAlbumAgain keeps a search the user asked for away from kept answers.
func TestSubsonicSearchReadsTheAlbumAgain(t *testing.T) {
	server := newAlbumServer(t)
	c, err := NewSubsonic(server.URL, "", "test", time.Second, time.Nanosecond)
	require.NoError(t, err)
	require.Equal(t, Found, c.Lookup(t.Context(), albumTrack(1, "One")).Status)
	require.Equal(t, Found, c.SearchMetadata(t.Context(), albumTrack(1, "Two"), "Two").Status)
	require.Equal(t, 2, server.count("getAlbum"))
}
