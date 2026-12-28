package webui

import (
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestCountryFlagURLs212 allows only recognized local assets and serves the versioned SVG.
func TestCountryFlagURLs212(t *testing.T) {
	s := pageStore(t)
	_, err := NewHandler(s, Options{})
	require.NoError(t, err)
	for _, code := range []string{"BR", "br", "US", "GB"} {
		url := countryFlagURL(code)
		require.True(t, strings.HasPrefix(url, "/web-assets/flag-icons/4x3/"))
		require.Contains(t, url, "?v=")
		response := httptest.NewRecorder()
		Assets().ServeHTTP(response, httptest.NewRequest("GET", strings.TrimPrefix(url, "/web-assets"), nil))
		require.Equal(t, 200, response.Code)
		require.Contains(t, response.Header().Get("Content-Type"), "image/svg+xml")
		require.Contains(t, response.Body.String(), "<svg")
	}
	for _, code := range []string{"", "ZZ", "XX", "EU", "USA", "../../br", "https://example.com/br.svg"} {
		require.Empty(t, countryFlagURL(code), code)
	}
}

// TestCountryFlagRendering212 keeps names visible and references only the flag actually present in the data.
func TestCountryFlagRendering212(t *testing.T) {
	s := pageStore(t)
	require.NoError(t, s.Exec(`INSERT INTO metadata_sources VALUES(101,'manual','test');
 INSERT INTO descriptive_metadata(profile_id,artist_id,source_id,kind,value,observed_at) VALUES(1,1,101,'artist_origin_country','BR','2026'),(1,1,101,'artist_origin_country','ZZ','2026')`))
	h, err := NewHandler(s, Options{})
	require.NoError(t, err)
	flags := regexp.MustCompile(`/web-assets/flag-icons/4x3/[^"?]+\.svg`)
	for _, path := range []string{"/alpha?period=all_time", "/alpha/chart/top/countries?period=all_time", "/alpha/artist/1"} {
		response := pageRequest(h, path)
		require.Equal(t, 200, response.Code)
		body := response.Body.String()
		require.Contains(t, body, "Brazil")
		require.Contains(t, body, `alt="" loading="lazy" decoding="async"`)
		matches := flags.FindAllString(body, -1)
		require.NotEmpty(t, matches)
		for _, match := range matches {
			require.Equal(t, "/web-assets/flag-icons/4x3/br.svg", match)
		}
	}
}
