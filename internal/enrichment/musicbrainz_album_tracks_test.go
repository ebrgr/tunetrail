package enrichment

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// recordingDeclared returns the recording ID a result declares, or "".
func recordingDeclared(result Result) string {
	for _, d := range result.Declarations {
		if d.Entity == "recording" && d.Field == "musicbrainz_id" {
			return d.Value
		}
	}
	return ""
}

// TestMusicBrainzAlbumGivesTheRecordingOfEachTrack takes the recordings of an album from its
// track list, so no track of it is searched on its own.
func TestMusicBrainzAlbumGivesTheRecordingOfEachTrack(t *testing.T) {
	f := &mbFake{found: []any{edition(albumA, "Album", "Artist")},
		releases: map[string]any{albumA: album(albumA, mbAlbumTrack(recordingA, "One", "Artist", 200000), mbAlbumTrack(recordingB, "Two’s “Song”", "Artist", 210000))}}
	p := f.provider(t)
	first := p.Lookup(t.Context(), historical("One", "Artist", "Album"))
	require.Equal(t, recordingA, recordingDeclared(first))
	require.Equal(t, albumA, albumDeclared(first))
	// The artist the recording credits is declared as the per-track search would declare it.
	require.Contains(t, first.Declarations, Declaration{Entity: "artist", Name: "Artist", Field: "musicbrainz_id", Value: mbArtistID, Source: musicBrainzSource, ObservedAt: first.Declarations[0].ObservedAt})
	// Plain quotes in the imported title match the typographic ones of the track list.
	require.Equal(t, recordingB, recordingDeclared(p.Lookup(t.Context(), historical(`Two's "Song"`, "Artist", "Album"))))
	require.Equal(t, []string{"/ws/2/release", "/ws/2/release/" + albumA}, f.paths)

	// The album another source already found needs no search at all.
	known := historical("One", "Artist", "Other title in the files")
	known.ProfileID, known.ReleaseMBID = 2, albumA
	result := p.Lookup(t.Context(), known)
	require.Equal(t, recordingA, recordingDeclared(result))
	require.Empty(t, albumDeclared(result), "a known album is not declared again")
	// The other profile reads the album itself; nothing is searched, neither album nor track.
	require.Equal(t, []string{"/ws/2/release", "/ws/2/release/" + albumA, "/ws/2/release/" + albumA}, f.paths)
}

// TestMusicBrainzAlbumTrackMustBeSingledOut covers the track lists that do not answer for a
// track: it is then searched on its own, and the search here finds nothing.
func TestMusicBrainzAlbumTrackMustBeSingledOut(t *testing.T) {
	studio, live := mbAlbumTrack(recordingA, "One", "Artist", 200000), mbAlbumTrack(recordingB, "One", "Artist", 300000)
	cases := map[string]struct {
		tracks   []any
		reported int64 // the length the listen reported
		catalog  int64 // the length the catalog has
		want     string
	}{
		"deluxe edition with a studio and a live version":  {[]any{studio, live}, 0, 0, ""},
		"repeated title told apart by the catalog length":  {[]any{studio, live}, 0, 299000, recordingB},
		"repeated title told apart by the reported length": {[]any{studio, live}, 201000, 0, recordingA},
		"repeated title and a time played that fits both":  {[]any{studio, live}, 0, 90000, ""},
		"the same recording on two discs":                  {[]any{studio, studio}, 0, 0, recordingA},
		"time played shorter than the track":               {[]any{studio}, 0, 90000, recordingA},
		"catalog length longer than the recording":         {[]any{studio}, 0, 260000, ""},
		"reported length that does not fit":                {[]any{studio}, 90000, 0, ""},
		"compilation track of another artist":              {[]any{mbAlbumTrack(recordingA, "One", "Somebody Else", 200000)}, 0, 0, ""},
		"bonus version with another title":                 {[]any{mbAlbumTrack(recordingB, "One (live)", "Artist", 300000), studio}, 0, 0, recordingA},
		"track that is not on the album":                   {[]any{mbAlbumTrack(recordingB, "Two", "Artist", 200000)}, 0, 0, ""},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := &mbFake{releases: map[string]any{albumA: album(albumA, c.tracks...)}}
			req := historical("One", "Artist", "Album")
			req.ReleaseMBID, req.Snapshot.DurationMS, req.TrackDurationMS = albumA, c.reported, c.catalog
			result := f.provider(t).Lookup(t.Context(), req)
			require.Equal(t, c.want, recordingDeclared(result))
			// Only a track the album did not answer is searched on its own.
			searches := 1
			if c.want != "" {
				searches = 0
			}
			require.Equal(t, searches, f.count("/ws/2/recording"))
			require.Equal(t, 1, f.count("/ws/2/release/"))
		})
	}
}

// TestMusicBrainzTrackWithoutAlbumIsSearchedAlone keeps the per-track lookup for what has no album.
func TestMusicBrainzTrackWithoutAlbumIsSearchedAlone(t *testing.T) {
	f := &mbFake{found: []any{edition(albumA, "Album", "Artist"), edition(albumB, "Album", "Artist")}}
	p := f.provider(t)
	// Without an album title nothing is asked: the per-track search needs one too.
	require.Equal(t, Absent, p.Lookup(t.Context(), historical("One", "Artist", "")).Status)
	require.Empty(t, f.paths)
	// Two albums fit the title: the album is not fetched and the track is searched on its own.
	require.Equal(t, Absent, p.Lookup(t.Context(), historical("One", "Artist", "Album")).Status)
	require.Equal(t, []string{"/ws/2/release", "/ws/2/recording"}, f.paths)
	// A new listen never starts from the album, even when its ID is known.
	live := historical("One", "Artist", "Album")
	live.ByAlbum, live.ReleaseMBID, live.ProfileID = false, albumA, 5
	p.Lookup(t.Context(), live)
	require.Equal(t, []string{"/ws/2/release", "/ws/2/recording", "/ws/2/recording"}, f.paths)
}

// TestMusicBrainzAlbumRespectsAKnownArtistID does not take a recording whose artist is another
// one than the artist ID already known for the listen.
func TestMusicBrainzAlbumRespectsAKnownArtistID(t *testing.T) {
	f := &mbFake{releases: map[string]any{albumA: album(albumA, mbAlbumTrack(recordingA, "One", "Artist", 200000))}}
	req := historical("One", "Artist", "Album")
	req.ReleaseMBID = albumA
	req.Prior = []Declaration{{Entity: "artist", Name: "Artist", Field: "musicbrainz_id", Value: albumB, Source: "other"}}
	require.Empty(t, recordingDeclared(f.provider(t).Lookup(t.Context(), req)))
}

// TestMusicBrainzAlbumNamesTheArtistOfAKnownRecording finds the track by the recording ID another
// source gave and takes the missing artist ID from its credit, without a search.
func TestMusicBrainzAlbumNamesTheArtistOfAKnownRecording(t *testing.T) {
	f := &mbFake{releases: map[string]any{albumA: album(albumA, mbAlbumTrack(recordingA, "Titled otherwise", "Artist", 200000))}}
	req := historical("One", "Artist", "Album")
	req.ReleaseMBID = albumA
	req.Prior = []Declaration{{Entity: "recording", Field: "musicbrainz_id", Value: recordingA, Source: "other"}}
	result := f.provider(t).Lookup(t.Context(), req)
	require.Empty(t, recordingDeclared(result), "the recording was already known")
	require.Len(t, result.Declarations, 1)
	require.Equal(t, mbArtistID, result.Declarations[0].Value)
	require.Equal(t, []string{"/ws/2/release/" + albumA}, f.paths)
}
