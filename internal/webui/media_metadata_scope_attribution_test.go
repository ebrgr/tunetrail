package webui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/stretchr/testify/require"
)

// TestMediaMetadataScopeAndAttribution keeps another profile's metadata private.
func TestMediaMetadataScopeAndAttribution(t *testing.T) {
	s := pageStore(t)
	for _, query := range []string{
		`INSERT INTO metadata_sources VALUES(101,'musicbrainz','test')`,
		`INSERT INTO descriptive_metadata(profile_id,occurrence_id,source_id,kind,value,observed_at) VALUES(1,1,101,'genre','Fictional Rock','2026'),(2,1,101,'genre','Private Jazz','2026')`,
	} {
		if err := s.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	h, err := NewHandler(s, Options{})
	if err != nil {
		t.Fatal(err)
	}
	body := pageRequest(h, "/alpha/track/1?tz=UTC").Body.String()
	if !strings.Contains(body, "Fictional Rock") || strings.Contains(body, "Private Jazz") || !strings.Contains(body, "CC BY-NC-SA 3.0") {
		t.Fatal("metadata scope or attribution missing")
	}
}

// TestMediaMetadataLocalizesCountriesSourcesAndDates checks localized countries, source names and distinct date fields.
func TestMediaMetadataLocalizesCountriesSourcesAndDates(t *testing.T) {
	s := pageStore(t)
	err := s.Exec(`INSERT INTO metadata_sources VALUES(101,'manual','test'),(102,'musicbrainz','test');
 INSERT INTO descriptive_metadata(profile_id,artist_id,source_id,kind,value,observed_at) VALUES(1,1,101,'artist_origin_country','BR','2026'),(1,1,102,'genre','Fictional Genre','2026');
 INSERT INTO descriptive_metadata(profile_id,release_id,source_id,kind,value,observed_at) VALUES(1,1,102,'tag','Fictional Tag','2026'),(1,1,102,'first_release_date','1985','2026'),(1,1,102,'release_date','2001-04','2026')`)
	require.NoError(t, err)
	catalog, err := i18n.Load("../../langs")
	require.NoError(t, err)
	h, err := NewHandler(s, Options{Languages: catalog})
	require.NoError(t, err)
	for path, expected := range map[string][]string{"/alpha/artist/1": {"Brasil", "Manual", "MusicBrainz", "CC BY-NC-SA 3.0"}, "/alpha/album/1": {"Fictional Tag", "1985", "2001-04", "Data do primeiro lançamento", "Data de lançamento"}} {
		request := httptest.NewRequest("GET", path, nil)
		request.AddCookie(&http.Cookie{Name: "tunetrail_language", Value: "pt-BR"})
		response := httptest.NewRecorder()
		h.ServeHTTP(response, request)
		require.Equal(t, 200, response.Code)
		for _, value := range expected {
			require.Contains(t, response.Body.String(), value)
		}
	}
}
