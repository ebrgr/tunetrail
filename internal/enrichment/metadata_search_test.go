package enrichment

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/ingest"

	"github.com/stretchr/testify/require"
)

// TestMetadataSearch336 verifies editable queries, unique matches and descriptive-only results.
func TestMetadataSearch336(t *testing.T) {
	for _, entity := range []string{"recording", "release", "artist"} {
		for _, count := range []int{0, 1, 2} {
			t.Run(fmt.Sprintf("%s/%d", entity, count), func(t *testing.T) {
				calls := 0
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls++
					if r.URL.Path == "/ws/2/"+entity {
						require.Equal(t, `Edited Artist Title`, r.URL.Query().Get("query"))
						require.Equal(t, "2", r.URL.Query().Get("limit"))
						rows := "[]"
						if count > 0 {
							rows = fmt.Sprintf(`[{"id":%q}]`, recordingA)
						}
						plural := entity + "s"
						if entity == "release" {
							plural = "releases"
						}
						_, err := fmt.Fprintf(w, `{"count":%d,%q:%s}`, count, plural, rows)
						require.NoError(t, err)
						return
					}
					require.True(t, strings.HasSuffix(r.URL.Path, recordingA))
					_, err := fmt.Fprintf(w, `{"id":%q,"genres":[{"name":"Jazz","count":2}],"first-release-date":"1980","date":"2000","country":"BR"}`, recordingA)
					require.NoError(t, err)
				}))
				defer server.Close()
				p := newMusicBrainz(t, server.URL, "test", &mbCountingBudget{client: server.Client()})
				result := p.SearchMetadata(t.Context(), Request{MetadataTargets: []MetadataTarget{{Entity: entity, Name: "Selected item"}}}, "Edited Artist Title")
				switch count {
				case 0:
					require.Equal(t, Absent, result.Status)
					require.Equal(t, 1, calls)
				case 2:
					require.Equal(t, Ambiguous, result.Status)
					require.Equal(t, 1, calls)
				default:
					require.Equal(t, Found, result.Status)
					require.Equal(t, 2, calls)
					require.NotEmpty(t, result.Declarations)
					for _, d := range result.Declarations {
						require.NotEqual(t, "musicbrainz_id", d.Field)
						require.Equal(t, "Selected item", d.Name)
					}
				}
			})
		}
	}
}

// TestNavidromeMetadataSearch336 sends the edited text and keeps the existing song-match safeguards.
func TestNavidromeMetadataSearch336(t *testing.T) {
	for _, artist := range []string{"Artist", "Other Artist"} {
		t.Run(artist, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				require.NoError(t, r.ParseForm())
				song := fmt.Sprintf(`{"id":"song336","title":"Title","artist":%q,"album":"Album","duration":200,"mediaType":"song","year":1985}`, artist)
				if strings.HasSuffix(r.URL.Path, "/search3") {
					require.Equal(t, "Edited search text", r.Form.Get("query"))
					_, err := fmt.Fprintf(w, `{"subsonic-response":{"status":"ok","searchResult3":{"song":[%s]}}}`, song)
					require.NoError(t, err)
				} else {
					require.True(t, strings.HasSuffix(r.URL.Path, "/getSong"))
					_, err := fmt.Fprintf(w, `{"subsonic-response":{"status":"ok","song":%s}}`, song)
					require.NoError(t, err)
				}
			}))
			defer server.Close()
			p, err := NewSubsonic(server.URL, "u=user&t=secret&s=salt", "test", time.Second, time.Nanosecond)
			require.NoError(t, err)
			result := p.SearchMetadata(t.Context(), Request{Snapshot: ingest.Snapshot{Title: "Title", Artist: "Artist", Release: "Album", DurationMS: 200000}}, "Edited search text")
			if artist == "Artist" {
				require.Equal(t, Found, result.Status)
				require.NotEmpty(t, result.Declarations)
				require.Equal(t, "recording_year", result.Declarations[0].Field)
				require.Equal(t, "1985", result.Declarations[0].Value)
			} else {
				require.Equal(t, Absent, result.Status)
				require.Empty(t, result.Declarations)
			}
		})
	}
}

// TestMusicBrainzSearchPrefill336 translates the native artist/title text into the service's fields.
func TestMusicBrainzSearchPrefill336(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, `recording:"Edited Title" AND artist:"Artist"`, r.URL.Query().Get("query"))
		_, err := fmt.Fprint(w, `{"count":0,"recordings":[]}`)
		require.NoError(t, err)
	}))
	defer server.Close()
	p := newMusicBrainz(t, server.URL, "test", &mbCountingBudget{client: server.Client()})
	result := p.SearchMetadata(t.Context(), Request{Snapshot: ingest.Snapshot{Artist: "Artist", Title: "Original Title"}, MetadataTargets: []MetadataTarget{{Entity: "recording"}}}, "Artist Edited Title")
	require.Equal(t, Absent, result.Status)
}
