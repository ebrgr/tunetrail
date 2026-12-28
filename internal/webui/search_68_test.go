package webui

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestSearchPageAndPreview68 lists many artists and albums on the full page, exact name first, while
// the instant preview keeps five of each kind.
func TestSearchPageAndPreview68(t *testing.T) {
	var seed strings.Builder
	for i := 100; i < 160; i++ {
		name := fmt.Sprintf("The Needle %d", i)
		if i == 159 {
			name = "NEEDLE"
		}
		fmt.Fprintf(&seed, `INSERT INTO artists(id) VALUES(%[1]d); INSERT INTO artist_aliases VALUES(%[1]d,'%[2]s','User',1);
			INSERT INTO releases(id,various_artists) VALUES(%[1]d,0); INSERT INTO release_aliases VALUES(%[1]d,'%[2]s','User',1);
			INSERT INTO artist_releases VALUES(%[1]d,%[1]d,1); INSERT INTO tracks(id,release_id,duration) VALUES(%[1]d,%[1]d,60);
			INSERT INTO track_aliases VALUES(%[1]d,'Song %[1]d','User',1); INSERT INTO artist_tracks VALUES(%[1]d,%[1]d,1);
			INSERT INTO listens(profile_id,track_id,listened_at) VALUES(1,%[1]d,%[1]d);`, i, name)
	}
	h, err := NewHandler(pageStoreWithCatalog(t, seed.String()), Options{})
	require.NoError(t, err)

	page := pageRequest(h, "/alpha/search?q=needle")
	require.Equal(t, http.StatusOK, page.Code)
	body := page.Body.String()
	for _, kind := range []string{"artist", "album"} {
		exact, partial := strings.Index(body, "/alpha/"+kind+"/159"), strings.Index(body, "/alpha/"+kind+"/100")
		require.Positive(t, exact, kind)
		require.Greater(t, partial, exact, kind)
		listed := 0
		for i := 100; i < 160; i++ {
			if strings.Contains(body, fmt.Sprintf(`/alpha/%s/%d"`, kind, i)) {
				listed++
			}
		}
		// Album rows also link their artist, so the artist count can only be higher.
		require.GreaterOrEqual(t, listed, 50, kind)
	}
	require.NotContains(t, pageRequest(h, "/beta/search?q=needle").Body.String(), "/beta/artist/159")

	r := httptest.NewRequest(http.MethodGet, "/alpha/search?q=needle&partial=1", nil)
	r.Header.Set("X-TuneTrail-Partial", "1")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	require.Equal(t, http.StatusOK, w.Code)
	preview := w.Body.String()
	require.Equal(t, 10, strings.Count(preview, `role="option"`), "five artists and five albums")
	first := preview[strings.Index(preview, `id="search-artists-0"`):]
	require.Contains(t, first[:strings.Index(first, "</li>")], `href="/alpha/artist/159"`)
}
