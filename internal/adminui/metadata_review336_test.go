package adminui_test

import (
	"context"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/adminui"
	"github.com/ebrgr/tunetrail/internal/adminweb"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/enrichment"
	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/stretchr/testify/require"
)

type metadataSearch336 struct{ calls []string }

// Lookup keeps this fixture registered without using an external service.
func (*metadataSearch336) Lookup(context.Context, enrichment.Request) enrichment.Result {
	return enrichment.Result{Status: enrichment.Absent}
}

// Instance identifies the simulated service.
func (*metadataSearch336) Instance() string { return "metadata336" }

// SupportsMetadataSearch mirrors the entity coverage of MusicBrainz.
func (*metadataSearch336) SupportsMetadataSearch(string) bool { return true }

// SearchMetadata returns editable suggestions and records the exact user query.
func (p *metadataSearch336) SearchMetadata(_ context.Context, req enrichment.Request, text string) enrichment.Result {
	p.calls = append(p.calls, text)
	if text == "ambiguous" {
		return enrichment.Result{Status: enrichment.Ambiguous}
	}
	target := req.MetadataTargets[0]
	kind, value := "first_recording_date", "1970-02"
	if target.Entity == "artist" {
		kind, value = "genre", "Suggested genre"
	}
	if target.Entity == "release" {
		kind, value = "release_date", "1965"
	}
	return enrichment.Result{Status: enrichment.Found, Declarations: []enrichment.Declaration{{Entity: target.Entity, Name: target.Name, Field: kind, Value: value, Source: "musicbrainz-search"}}}
}

// TestMetadataReview336 follows native forms in health and all three media editors.
func TestMetadataReview336(t *testing.T) {
	s, err := sqlite.NewInMemory()
	require.NoError(t, err)
	t.Cleanup(func() { s.Close(context.Background()) })
	user, err := s.SaveUser(t.Context(), db.SaveUserOpts{Username: "admin", Password: "original-password", Role: models.UserRoleAdmin})
	require.NoError(t, err)
	session, err := s.SaveSession(t.Context(), user.ID, time.Now().Add(time.Hour), false)
	require.NoError(t, err)
	p := &metadataSearch336{}
	registry := enrichment.NewRegistry()
	require.NoError(t, registry.Register(enrichment.MusicBrainzDescriptor, p))
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), registry))
	require.NoError(t, s.Exec(`INSERT INTO artists(id) VALUES(901);
 INSERT INTO artist_aliases VALUES(901,'Example Artist','fixture',1);
 INSERT INTO releases(id) VALUES(901);
 INSERT INTO release_aliases VALUES(901,'Example Album','fixture',1);
 INSERT INTO tracks(id,release_id,duration) VALUES(901,901,180);
 INSERT INTO track_aliases VALUES(901,'Example Track','fixture',1);
 INSERT INTO occurrence_credits VALUES(901,0,'Example Artist',901);
 INSERT INTO listens(profile_id,track_id,listened_at) VALUES(1,901,1700000000);
 INSERT INTO metadata_sources(id,source,instance) VALUES(901,'fixture','fixture'),(902,'musicbrainz-search','test'),(903,'manual','local'),(904,'navidrome-subsonic','test');
 INSERT INTO descriptive_metadata(profile_id,occurrence_id,source_id,kind,value,observed_at) VALUES
 (1,901,901,'genre','Hidden track genre','2026'),(1,901,901,'tag','Hidden track tag','2026'),
 (1,901,901,'recording_year','2000','2026'),(1,901,901,'first_recording_date','1980-05-01','2026');
 INSERT INTO descriptive_metadata(profile_id,release_id,source_id,kind,value,observed_at) VALUES
 (1,901,901,'genre','Hidden album genre','2026'),(1,901,901,'tag','Hidden album tag','2026'),
 (1,901,901,'release_date','2001','2026'),(1,901,901,'first_release_date','1981','2026');
 INSERT INTO descriptive_metadata(profile_id,artist_id,source_id,kind,value,observed_at) VALUES
 (1,901,902,'genre','Artist genre','2026'),(1,901,903,'artist_origin_country','BR','2026');
 UPDATE descriptive_metadata SET source_id=904 WHERE occurrence_id=901 AND kind IN ('recording_year','first_recording_date');`))
	catalog, err := i18n.Load("../../langs")
	require.NoError(t, err)
	h, err := adminui.New(s, adminui.Options{ImageCache: imagecache.New(t.TempDir()), Languages: catalog, DisableRateLimit: true, RequireSubmissionToken: true})
	require.NoError(t, err)
	call := func(method, path, lang string, values url.Values) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(values.Encode()))
		if values != nil {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		r.AddCookie(&http.Cookie{Name: adminweb.SessionCookie, Value: session.ID.String()})
		r.AddCookie(&http.Cookie{Name: "tunetrail_language", Value: lang})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	formValues := func(body, class string) url.Values {
		t.Helper()
		form := regexp.MustCompile(`(?s)<form class="` + class + `"[^>]*>(.*?)</form>`).FindStringSubmatch(body)
		require.Len(t, form, 2, body)
		values := url.Values{}
		for _, match := range regexp.MustCompile(`<input[^>]*name="([^"]+)" value="([^"]*)"`).FindAllStringSubmatch(form[1], -1) {
			values.Set(html.UnescapeString(match[1]), html.UnescapeString(match[2]))
		}
		return values
	}
	for _, lang := range []string{"en", "pt-BR"} {
		for _, entry := range []struct {
			kind, path, action string
			fields             int
		}{
			{"track", "/admin/health?profile=1&tab=metadata&metadata_review=track:901", "/admin/health/metadata?profile=1", 5},
			{"track", "/default/manage/track/901/descriptive", "/default/manage/track/901/descriptive", 5},
			{"release", "/default/manage/album/901/descriptive", "/default/manage/album/901/descriptive", 1},
			{"artist", "/default/manage/artist/901/descriptive", "/default/manage/artist/901/descriptive", 3},
		} {
			t.Run(lang+entry.path, func(t *testing.T) {
				page := call("GET", entry.path, lang, nil)
				require.Equal(t, 200, page.Code, page.Body.String())
				body := page.Body.String()
				// The saved overview remains above search, fields and the persistent footer.
				summaryStart := strings.Index(body, `class="account-card metadata-overview"`)
				searchStart := strings.Index(body, `class="account-card metadata-search"`)
				fieldsStart := strings.Index(body, `class="metadata-review-editor"`)
				footerStart := strings.Index(body, `class="metadata-review-actions"`)
				require.Positive(t, summaryStart)
				require.Greater(t, searchStart, summaryStart)
				require.Greater(t, fieldsStart, searchStart)
				require.Greater(t, footerStart, fieldsStart)
				summary := body[summaryStart:searchStart]
				require.Contains(t, summary, `class="metadata-source"`)
				if entry.kind != "release" {
					require.Contains(t, summary, "MusicBrainz")
					require.Contains(t, summary, `class="metadata-missing"`)
					missing, manual := "Not found", "Manual"
					if lang == "pt-BR" {
						missing, manual = "Não encontrado", "Manual"
					}
					require.Contains(t, summary, missing)
					require.Contains(t, summary, manual)
				}
				if entry.kind == "track" {
					require.Contains(t, summary, "Navidrome")
				}
				require.Contains(t, body, `form="metadata-save"`)
				require.Contains(t, body, `class="metadata-results-content"`)
				values := formValues(body, "metadata-review-form")
				require.Len(t, regexp.MustCompile(`type="text" name="(?:track|release|artist):`).FindAllString(body, -1), entry.fields)
				require.NotContains(t, body, "Hidden track")
				require.NotContains(t, body, "Hidden album")
				for _, level := range []string{"track", "release"} {
					for _, kind := range []string{"genre", "tag"} {
						require.NotContains(t, body, `name="`+level+`:901:`+kind+`"`)
					}
				}
				require.NotContains(t, body, `name="track:901:recording_year"`)
				require.NotContains(t, body, `name="release:901:first_release_date"`)
				if entry.kind == "track" {
					require.Equal(t, "1980-05-01", values.Get("track:901:first_recording_date"))
					require.Equal(t, "1981", values.Get("release:901:release_date"))
				}
				require.Contains(t, body, `<select name="provider">`)
				require.Contains(t, body, `>MusicBrainz</option>`)
				require.Contains(t, body, `name="query"`)
				if lang == "pt-BR" {
					require.Contains(t, body, ">Buscar</button>")
				} else {
					require.Contains(t, body, ">Search</button>")
				}
				search := formValues(body, "metadata-search-form metadata-review-form")
				search.Set("provider", "musicbrainz")
				search.Set("query", "edited query "+entry.kind)
				searched := call("POST", entry.action, lang, search)
				require.Equal(t, 200, searched.Code, searched.Body.String())
				require.Equal(t, "edited query "+entry.kind, p.calls[len(p.calls)-1])
				require.Contains(t, searched.Body.String(), `role="status"`)
				resultStart := strings.Index(searched.Body.String(), `class="account-card metadata-search-results"`)
				require.Positive(t, resultStart)
				results := searched.Body.String()[resultStart:]
				require.Contains(t, results, "MusicBrainz")
				// Searching fills the editor but preserves the saved value/source in the top overview.
				searchedSummary := searched.Body.String()[strings.Index(searched.Body.String(), `class="account-card metadata-overview"`):strings.Index(searched.Body.String(), `class="account-card metadata-search"`)]
				require.NotContains(t, searchedSummary, "1970-02")
				require.NotContains(t, searchedSummary, "Suggested genre")
				// A search does not persist anything until the owner submits Save.
				current, err := s.MetadataReview(t.Context(), 1, db.EnrichmentAbsenceRef{Kind: db.EnrichmentAbsenceKind(entry.kind), ID: 901})
				require.NoError(t, err)
				for _, field := range current.Fields {
					require.NotEqual(t, "Suggested genre", field.Value)
					require.NotEqual(t, "1970-02", field.Value)
					require.NotEqual(t, "1965", field.Value)
				}
				save := formValues(searched.Body.String(), "metadata-review-form")
				saved := call("POST", entry.action, lang, save)
				require.Equal(t, 303, saved.Code, saved.Body.String())
				// Restore the fixture for the next entry while retaining automatic observations.
				ref := db.EnrichmentAbsenceRef{Kind: db.EnrichmentAbsenceKind(entry.kind), ID: 901}
				kind := "first_recording_date"
				if entry.kind == "artist" {
					kind = "genre"
				}
				if entry.kind == "release" {
					kind = "release_date"
				}
				require.NoError(t, s.SaveManualMetadata(t.Context(), 1, ref, []db.MetadataReviewField{{Entity: ref, Kind: kind}}))
			})
		}
	}
	// Legacy track/album values remain available to their public readers, never the dialog.
	for _, level := range []string{"track", "album"} {
		values, err := s.DescriptiveValues(db.WithProfile(t.Context(), 1), level, 901)
		require.NoError(t, err)
		require.Contains(t, values, db.DescriptiveValue{Kind: "genre", Value: "Hidden " + level + " genre", Source: "fixture"})
	}
	page := call("GET", "/default/manage/track/901/descriptive", "en", nil)
	forged := formValues(page.Body.String(), "metadata-review-form")
	forged.Set("track:901:genre", "Forbidden edit")
	require.Equal(t, 404, call("POST", "/default/manage/track/901/descriptive", "en", forged).Code)
	// Ambiguous answers retain the current effective value.
	ambiguous, err := s.SearchMetadataReview(t.Context(), 1, db.EnrichmentAbsenceRef{Kind: db.EnrichmentAbsenceTrack, ID: 901}, "musicbrainz", "ambiguous")
	require.NoError(t, err)
	require.Equal(t, "ambiguous", ambiguous.SearchStatus)
	for _, field := range ambiguous.Fields {
		if field.Kind == "first_recording_date" {
			require.Equal(t, "1980-05-01", field.Value)
		}
	}
	// Cross-profile and unavailable-provider requests fail before reaching the service.
	_, err = s.SearchMetadataReview(t.Context(), 2, db.EnrichmentAbsenceRef{Kind: db.EnrichmentAbsenceTrack, ID: 901}, "musicbrainz", "query")
	require.ErrorIs(t, err, db.ErrNotFound)
	_, err = s.SearchMetadataReview(t.Context(), 1, db.EnrichmentAbsenceRef{Kind: db.EnrichmentAbsenceTrack, ID: 901}, "unknown", "query")
	require.ErrorIs(t, err, db.ErrInvalidInput)
	require.NoError(t, s.SetEnrichmentProvider(t.Context(), "musicbrainz", false, 100))
	_, err = s.SearchMetadataReview(t.Context(), 1, db.EnrichmentAbsenceRef{Kind: db.EnrichmentAbsenceTrack, ID: 901}, "musicbrainz", "query")
	require.ErrorIs(t, err, db.ErrInvalidInput)
}
