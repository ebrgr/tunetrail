package enrichment

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/stretchr/testify/require"
)

// TestNavidromePresentation keeps collaboration matches bounded by identity evidence.
func TestNavidromePresentation(t *testing.T) {
	base := ingest.Snapshot{Title: "Canção Azul", Artist: "Aurora, Horizonte featuring Vento", Release: "Álbum Novo", DurationMS: 180000, TrackNumber: 2, DiscNumber: 1}
	song := subsonicSong{Title: "Cancao  Azul", Artist: "Horizonte", Album: "Album Novo", Duration: 181, Track: 2, Disc: 1}
	require.True(t, songMatches(base, song))
	for _, tc := range []struct {
		name   string
		change func(*subsonicSong)
		reason string
	}{
		{"title", func(s *subsonicSong) { s.Title = "Other" }, "title_not_found"},
		{"artist", func(s *subsonicSong) { s.Artist = "Horizon" }, "artist_differs"},
		{"edition", func(s *subsonicSong) { s.Album = "Album Novo Deluxe" }, "album_differs"},
		{"duration", func(s *subsonicSong) { s.Duration = 183 }, "duration_differs"},
		{"track", func(s *subsonicSong) { s.Track = 3 }, "track_differs"},
		{"disc", func(s *subsonicSong) { s.Disc = 2 }, "disc_differs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			copy := song
			tc.change(&copy)
			require.False(t, songMatches(base, copy))
			require.Equal(t, tc.reason, songMismatch(base, copy))
		})
	}
	require.False(t, artistCreditMatches("Artisan", "Art"))
	require.False(t, artistCreditMatches("The Fictional Ensemble", "Fictional Ensemble"))
	require.False(t, artistCreditMatches("Aurora", "Aurora featuring Vento"))
}

// TestNavidromeYearWithoutIdentity reproduces the observed response shape with fictional data.
func TestNavidromeYearWithoutIdentity(t *testing.T) {
	song := subsonicSong{ID: "fictional", Title: "Blue Morning", Artist: "Fictional Ensemble", Album: "Fictional Dawn", Duration: 180, Year: 2004, Track: 2, Disc: 1, MediaType: "song"}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		response := subsonicResponse{}
		response.Response.Status = "ok"
		if strings.HasSuffix(r.URL.Path, "search3") {
			response.Response.Search.Songs = []subsonicSong{song}
		} else {
			response.Response.Song = song
		}
		require.NoError(t, json.NewEncoder(w).Encode(response))
	}))
	defer server.Close()
	provider, err := NewSubsonic(server.URL, "u=fictional", "test", time.Second, time.Nanosecond)
	require.NoError(t, err)
	result := provider.Lookup(t.Context(), Request{ProfileID: 1, Snapshot: ingest.Snapshot{Title: song.Title, Artist: song.Artist, Release: song.Album, DurationMS: 180000, TrackNumber: 2, DiscNumber: 1}})
	require.Equal(t, Found, result.Status)
	require.True(t, result.IdentityAbsent)
	require.Equal(t, "identity_missing", result.Reason)
	require.Len(t, result.Declarations, 1)
	require.Equal(t, "recording_year", result.Declarations[0].Field)
	require.Equal(t, "2004", result.Declarations[0].Value)
}
