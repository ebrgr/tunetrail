package enrichment

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// brokenAlbum makes the requests for an album with its track list answer with the given status and body.
func brokenAlbum(status int, body string) func(*http.Request) (int, string) {
	return func(r *http.Request) (int, string) {
		if strings.HasPrefix(r.URL.Path, "/ws/2/release/") && strings.Contains(r.URL.Query().Get("inc"), "recordings") {
			return status, body
		}
		return 0, ""
	}
}

// TestMusicBrainzLowScoreEditionIsStillACandidate counts a second edition with the same title and
// credit whatever its search score: two editions are never one unambiguous album.
func TestMusicBrainzLowScoreEditionIsStillACandidate(t *testing.T) {
	second := edition(albumB, "Album", "Artist")
	second["score"] = 90
	f := &mbFake{found: []any{edition(albumA, "Album", "Artist"), second},
		releases: map[string]any{albumA: album(albumA, mbAlbumTrack(recordingA, "One", "Artist", 200000))}}
	result := f.provider(t).Lookup(t.Context(), historical("One", "Artist", "Album"))
	require.Empty(t, albumDeclared(result))
	require.Zero(t, f.withTracks, "an ambiguous album is not fetched")
}

// TestMusicBrainzAlbumFailureFallsBackToTheTrackSearch covers an album request that fails for a
// reason other than an overloaded server: the track is searched on its own, and the failure is
// remembered for a short time so the other tracks of the album do not repeat the request.
func TestMusicBrainzAlbumFailureFallsBackToTheTrackSearch(t *testing.T) {
	cases := map[string]struct {
		status int
		body   string
	}{
		"bad request":       {http.StatusBadRequest, ""},
		"server error":      {http.StatusInternalServerError, ""},
		"gateway timeout":   {http.StatusGatewayTimeout, ""},
		"unreadable answer": {http.StatusOK, `{"id":`},
	}
	for name, c := range cases {
		t.Run(name+", known album", func(t *testing.T) {
			f := &mbFake{broken: brokenAlbum(c.status, c.body), recordings: []any{candidate(recordingA, 200000, "Album", "Artist", 100)}}
			p := f.provider(t)
			for _, title := range []string{"One", "Two"} {
				req := historical(title, "Artist", "Album")
				req.ReleaseMBID = albumA
				result := p.Lookup(t.Context(), req)
				require.Equal(t, Found, result.Status, title)
				require.Equal(t, recordingA, recordingDeclared(result), title)
			}
			require.Equal(t, 1, f.withTracks, "the failed album is not asked again for the next track")
			require.Equal(t, 2, f.count("/ws/2/recording"))
		})
		t.Run(name+", album found by the search", func(t *testing.T) {
			f := &mbFake{broken: brokenAlbum(c.status, c.body), found: []any{edition(albumA, "Album", "Artist")},
				recordings: []any{candidate(recordingA, 200000, "Album", "Artist", 100)}}
			result := f.provider(t).Lookup(t.Context(), historical("One", "Artist", "Album"))
			require.Equal(t, recordingA, recordingDeclared(result))
			require.Empty(t, albumDeclared(result), "an album that could not be read is not declared")
		})
	}
}

// TestMusicBrainzFailedAlbumSearchFallsBackToTheTrackSearch covers the same failure one step
// earlier, in the search for the album.
func TestMusicBrainzFailedAlbumSearchFallsBackToTheTrackSearch(t *testing.T) {
	f := &mbFake{recordings: []any{candidate(recordingA, 200000, "Album", "Artist", 100)}, broken: func(r *http.Request) (int, string) {
		if r.URL.Path == "/ws/2/release" {
			return http.StatusInternalServerError, ""
		}
		return 0, ""
	}}
	p := f.provider(t)
	for _, title := range []string{"One", "Two"} {
		result := p.Lookup(t.Context(), historical(title, "Artist", "Album"))
		require.Equal(t, recordingA, recordingDeclared(result), title)
	}
	require.Equal(t, []string{"/ws/2/release", "/ws/2/recording", "/ws/2/recording"}, f.paths)
}

// TestMusicBrainzOverloadedAlbumStillPauses keeps the pause of 429 and 503: the server asked for
// time, so the track is not searched and nothing is remembered about the album.
func TestMusicBrainzOverloadedAlbumStillPauses(t *testing.T) {
	for _, status := range []int{http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		f := &mbFake{broken: brokenAlbum(status, ""), recordings: []any{candidate(recordingA, 200000, "Album", "Artist", 100)}}
		p := f.provider(t)
		p.wait = func(context.Context, time.Duration) error { return nil }
		req := historical("One", "Artist", "Album")
		req.ReleaseMBID = albumA
		result := p.Lookup(t.Context(), req)
		require.Equal(t, Failed, result.Status, status)
		require.Equal(t, failureCode(statusError(status)), result.Failure, status)
		require.Zero(t, f.count("/ws/2/recording"), status)
		// The album is asked again once the server answers.
		f.broken = nil
		f.releases = map[string]any{albumA: album(albumA, mbAlbumTrack(recordingA, "One", "Artist", 200000))}
		asked := f.withTracks
		require.Equal(t, recordingA, recordingDeclared(p.Lookup(t.Context(), req)), status)
		require.Equal(t, asked+1, f.withTracks, status)
	}
}

// TestMusicBrainzCancelledAlbumRequestIsNotAnAlbumFailure does not search the track, and remembers
// nothing, when the caller gave up while the album was being asked for.
func TestMusicBrainzCancelledAlbumRequestIsNotAnAlbumFailure(t *testing.T) {
	f := &mbFake{releases: map[string]any{albumA: album(albumA, mbAlbumTrack(recordingA, "One", "Artist", 200000))},
		recordings: []any{candidate(recordingB, 200000, "Album", "Artist", 100)}}
	p := f.provider(t)
	req := historical("One", "Artist", "Album")
	req.ReleaseMBID = albumA
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	result := p.Lookup(cancelled, req)
	require.Equal(t, Failed, result.Status)
	require.Empty(t, result.Declarations)
	require.Zero(t, f.count("/ws/2/recording"))
	require.Equal(t, recordingA, recordingDeclared(p.Lookup(t.Context(), req)), "the album is asked for the next caller")
}

// TestMusicBrainzAlbumFailureAsksPerEntity covers the metadata lookup: when the album with its
// tracks cannot be read, each entity is asked on its own, the failure is remembered for the next
// track, and a failure never becomes a recorded absence.
func TestMusicBrainzAlbumFailureAsksPerEntity(t *testing.T) {
	f := &mbFake{broken: brokenAlbum(http.StatusInternalServerError, ""), releases: map[string]any{albumA: album(albumA)}}
	p := f.provider(t)
	lookup := func(targets ...MetadataTarget) Result {
		return p.Lookup(t.Context(), Request{Chain: ChainMetadata, ProfileID: 1, ReleaseMBID: albumA, MetadataTargets: targets})
	}
	result := lookup(MetadataTarget{Entity: "recording", MBID: recordingA}, MetadataTarget{Entity: "release", MBID: albumA})
	require.Equal(t, Found, result.Status)
	require.Len(t, result.MetadataOutcomes, 2)
	for _, outcome := range result.MetadataOutcomes {
		require.False(t, outcome.Empty, outcome.Target.Entity)
	}
	require.Equal(t, []string{"/ws/2/release/" + albumA, "/ws/2/recording/" + recordingA, "/ws/2/release/" + albumA}, f.paths)
	require.Equal(t, Found, lookup(MetadataTarget{Entity: "recording", MBID: recordingB}).Status)
	require.Equal(t, 1, f.withTracks, "the failed album is not asked again for the next track")

	// When the plain request fails as well, the album is to be retried, not recorded as absent.
	all := &mbFake{broken: func(r *http.Request) (int, string) {
		if strings.HasPrefix(r.URL.Path, "/ws/2/release/") {
			return http.StatusInternalServerError, ""
		}
		return 0, ""
	}}
	failed := all.provider(t).Lookup(t.Context(), Request{Chain: ChainMetadata, ProfileID: 1, ReleaseMBID: albumA, MetadataTargets: []MetadataTarget{{Entity: "release", MBID: albumA}}})
	require.True(t, failed.Retryable)
	require.Empty(t, failed.MetadataOutcomes)
}
