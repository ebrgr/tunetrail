package enrichment

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ebrgr/tunetrail/internal/ingest"
)

const (
	albumA = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	albumB = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
)

// mbFake answers release searches, releases with their tracks and plain lookups from fixed data.
type mbFake struct {
	found    []any          // the releases a release search returns
	releases map[string]any // release ID to the release with its track list
	// recordings is what a recording search returns.
	recordings []any
	// broken answers a request with a status and a body of its own; a zero status lets it through.
	broken func(*http.Request) (int, string)
	paths  []string
	// withTracks counts the requests for an album together with its track list.
	withTracks int
}

// edition builds one release of a release search.
func edition(id, title, artist string) map[string]any {
	return map[string]any{"id": id, "score": 100, "title": title, "artist-credit": []any{map[string]any{"name": artist, "artist": map[string]any{"id": mbArtistID, "name": artist}}}}
}

// albumTrack builds one track of a release, with its recording.
func mbAlbumTrack(recording, title, artist string, length int) map[string]any {
	credit := []any{map[string]any{"name": artist, "artist": map[string]any{"id": mbArtistID, "name": artist}}}
	return map[string]any{"title": title, "length": length, "artist-credit": credit,
		"recording": map[string]any{"id": recording, "title": title, "length": length, "first-release-date": "1999-05", "genres": []any{map[string]any{"name": "Rock", "count": 3}}, "artist-credit": credit}}
}

// album builds a release with its track list.
func album(id string, tracks ...any) map[string]any {
	return map[string]any{"id": id, "date": "2001-02-03", "genres": []any{map[string]any{"name": "Pop", "count": 2}},
		"release-group": map[string]any{"id": recordingLetters, "first-release-date": "1999"}, "media": []any{map[string]any{"tracks": tracks}}}
}

func (f *mbFake) provider(t *testing.T) *MusicBrainz {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.paths = append(f.paths, r.URL.Path)
		id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		if strings.Contains(r.URL.Query().Get("inc"), "recordings") {
			f.withTracks++
		}
		if f.broken != nil {
			if status, body := f.broken(r); status != 0 {
				w.WriteHeader(status)
				_, _ = w.Write([]byte(body))
				return
			}
		}
		switch {
		case r.URL.Path == "/ws/2/release":
			_ = json.NewEncoder(w).Encode(map[string]any{"count": len(f.found), "releases": f.found})
		case r.URL.Path == "/ws/2/recording":
			_ = json.NewEncoder(w).Encode(map[string]any{"count": len(f.recordings), "recordings": append([]any{}, f.recordings...)})
		case strings.HasPrefix(r.URL.Path, "/ws/2/release/") && f.releases[id] != nil:
			_ = json.NewEncoder(w).Encode(f.releases[id])
		case strings.HasPrefix(r.URL.Path, "/ws/2/release/"):
			w.WriteHeader(http.StatusNotFound)
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "first-release-date": "1980", "genres": []any{map[string]any{"name": "Jazz", "count": 1}}})
		}
	}))
	t.Cleanup(server.Close)
	return newMusicBrainz(t, server.URL, "test", &mbCountingBudget{client: server.Client()})
}

// count returns how many requests went to paths with the given prefix.
func (f *mbFake) count(prefix string) int {
	n := 0
	for _, path := range f.paths {
		if strings.HasPrefix(path, prefix) {
			n++
		}
	}
	return n
}

// historical is the request of a track that came from an import.
func historical(title, artist, release string) Request {
	return Request{ProfileID: 1, ByAlbum: true, Snapshot: ingest.Snapshot{Title: title, Artist: artist, Release: release}}
}

// albumDeclared returns the album ID a result declares, or "".
func albumDeclared(result Result) string {
	for _, d := range result.Declarations {
		if d.Entity == "release" && d.Field == "musicbrainz_id" {
			return d.Value
		}
	}
	return ""
}

// TestMusicBrainzAlbumIsSearchedOncePerAlbum covers the album every track of an import shares.
func TestMusicBrainzAlbumIsSearchedOncePerAlbum(t *testing.T) {
	f := &mbFake{found: []any{edition(albumA, "Album", "Artist")},
		releases: map[string]any{albumA: album(albumA, mbAlbumTrack(recordingA, "One", "Artist", 200000), mbAlbumTrack(recordingB, "Two", "Artist", 210000))}}
	p := f.provider(t)
	for _, title := range []string{"One", "Two"} {
		result := p.Lookup(t.Context(), historical(title, "Artist", "Album"))
		require.Equal(t, Found, result.Status)
		require.Equal(t, albumA, albumDeclared(result))
	}
	require.Equal(t, 2, f.count("/ws/2/release"), "one search and one album for both tracks")
	// Another profile shares nothing.
	other := historical("One", "Artist", "Album")
	other.ProfileID = 2
	require.Equal(t, albumA, albumDeclared(p.Lookup(t.Context(), other)))
	require.Equal(t, 4, f.count("/ws/2/release"))
	// A new listen is looked up on its own, as before.
	live := historical("Two", "Artist", "Album")
	live.ByAlbum, live.ProfileID = false, 3
	require.Empty(t, albumDeclared(p.Lookup(t.Context(), live)))
	require.Equal(t, 4, f.count("/ws/2/release"))
}

// TestMusicBrainzAmbiguousAlbumIsNotDeclared covers the albums that a title cannot single out.
func TestMusicBrainzAmbiguousAlbumIsNotDeclared(t *testing.T) {
	one := album(albumA, mbAlbumTrack(recordingA, "One", "Artist", 200000))
	cases := map[string]struct {
		found   []any
		artist  string
		release string
	}{
		"two editions with the same title":   {[]any{edition(albumA, "Album", "Artist"), edition(albumB, "Album", "Artist")}, "Artist", "Album"},
		"homonymous album of another artist": {[]any{edition(albumA, "Album", "Other Artist")}, "Artist", "Album"},
		"compilation":                        {[]any{edition(albumA, "Album", "Various Artists")}, "Artist", "Album"},
		"only a deluxe edition":              {[]any{edition(albumA, "Album (Deluxe Edition)", "Artist")}, "Artist", "Album"},
		"track without an album":             {[]any{edition(albumA, "Album", "Artist")}, "Artist", ""},
		"track missing from the album":       {[]any{edition(albumB, "Album", "Artist")}, "Artist", "Album"},
		"album that no longer exists":        {[]any{edition("cccccccc-cccc-4ccc-8ccc-cccccccccccc", "Album", "Artist")}, "Artist", "Album"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := &mbFake{found: c.found, releases: map[string]any{albumA: one, albumB: album(albumB, mbAlbumTrack(recordingB, "Two", "Artist", 1))}}
			result := f.provider(t).Lookup(t.Context(), historical("One", c.artist, c.release))
			require.Empty(t, albumDeclared(result))
			require.Empty(t, result.Declarations)
		})
	}
}

// TestMusicBrainzDeluxeEditionBesideThePlainOne keeps the edition whose title is the one listened to.
func TestMusicBrainzDeluxeEditionBesideThePlainOne(t *testing.T) {
	f := &mbFake{found: []any{edition(albumA, "Album", "Artist"), edition(albumB, "Album (Deluxe Edition)", "Artist")},
		releases: map[string]any{albumA: album(albumA, mbAlbumTrack(recordingA, "One", "Artist", 200000))}}
	require.Equal(t, albumA, albumDeclared(f.provider(t).Lookup(t.Context(), historical("One", "Artist", "Album"))))
}

// TestMusicBrainzGuestDoesNotHideTheAlbum searches by the first credited artist.
func TestMusicBrainzGuestDoesNotHideTheAlbum(t *testing.T) {
	f := &mbFake{found: []any{edition(albumA, "Album", "Artist")},
		releases: map[string]any{albumA: album(albumA, mbAlbumTrack(recordingA, "One", "Artist", 200000))}}
	req := historical("One", "Artist feat. Guest", "Album")
	req.Snapshot.ArtistNames = []string{"Artist", "Guest"}
	require.Equal(t, albumA, albumDeclared(f.provider(t).Lookup(t.Context(), req)))
}

// TestMusicBrainzKnownAlbumAnswersItsRecordings reads the album and its tracks with one request.
func TestMusicBrainzKnownAlbumAnswersItsRecordings(t *testing.T) {
	f := &mbFake{releases: map[string]any{albumA: album(albumA, mbAlbumTrack(recordingA, "One", "Artist", 200000), mbAlbumTrack(recordingB, "Two", "Artist", 210000))}}
	p := f.provider(t)
	lookup := func(req Request) map[string][]string {
		req.Chain, req.ProfileID = ChainMetadata, 1
		fields := map[string][]string{}
		for _, d := range p.Lookup(t.Context(), req).Declarations {
			fields[d.Entity+"/"+d.Field] = append(fields[d.Entity+"/"+d.Field], d.Value)
		}
		return fields
	}
	first := lookup(Request{ReleaseMBID: albumA, MetadataTargets: []MetadataTarget{{Entity: "recording", MBID: recordingA}, {Entity: "release", MBID: albumA}}})
	require.Equal(t, []string{"Rock"}, first["recording/genre"])
	require.Equal(t, []string{"1999-05"}, first["recording/first_recording_date"])
	require.Equal(t, []string{"2001-02-03"}, first["release/release_date"])
	require.Equal(t, []string{"1999"}, first["release/first_release_date"])
	second := lookup(Request{ReleaseMBID: albumA, MetadataTargets: []MetadataTarget{{Entity: "recording", MBID: recordingB}}})
	require.Equal(t, []string{"Rock"}, second["recording/genre"])
	require.Equal(t, []string{"/ws/2/release/" + albumA}, f.paths)
	// A recording that is not on the album is asked on its own.
	third := lookup(Request{ReleaseMBID: albumA, MetadataTargets: []MetadataTarget{{Entity: "recording", MBID: mbArtistID}}})
	require.Equal(t, []string{"Jazz"}, third["recording/genre"])
	require.Equal(t, []string{"/ws/2/release/" + albumA, "/ws/2/recording/" + mbArtistID}, f.paths)
	// A reconsult reads the album again.
	lookup(Request{ReleaseMBID: albumA, BypassCache: true, MetadataTargets: []MetadataTarget{{Entity: "recording", MBID: recordingA}, {Entity: "release", MBID: albumA}}})
	require.Equal(t, 2, f.count("/ws/2/release/"))
}

// TestMusicBrainzMissingAlbumIsAskedOnce keeps the album's absence apart from its recordings.
func TestMusicBrainzMissingAlbumIsAskedOnce(t *testing.T) {
	f := &mbFake{}
	p := f.provider(t)
	result := p.Lookup(t.Context(), Request{Chain: ChainMetadata, ProfileID: 1, ReleaseMBID: albumA,
		MetadataTargets: []MetadataTarget{{Entity: "recording", MBID: recordingA}, {Entity: "release", MBID: albumA}}})
	require.Equal(t, []string{"/ws/2/release/" + albumA, "/ws/2/recording/" + recordingA}, f.paths)
	require.Len(t, result.MetadataOutcomes, 2)
	require.False(t, result.MetadataOutcomes[0].Empty)
	require.True(t, result.MetadataOutcomes[1].Empty)
}
