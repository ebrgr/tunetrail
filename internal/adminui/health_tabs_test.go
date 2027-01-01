package adminui_test

import (
	"context"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/adminui"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/enrichment"
	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/stretchr/testify/require"
)

type healthMetadataSource324 struct{}

// Lookup keeps the production provider descriptor active without making network calls.
func (healthMetadataSource324) Lookup(context.Context, enrichment.Request) enrichment.Result {
	return enrichment.Result{Status: enrichment.Absent}
}

// Instance matches the fixture's profile-scoped absence and failure marks.
func (healthMetadataSource324) Instance() string { return "health324" }

// TestHealthMetadataRows324 renders every affected list through production queries and templates,
// then follows each native GET and saves a manual value through the real CSRF-protected route.
func TestHealthMetadataRows324(t *testing.T) {
	ctx := t.Context()
	s, err := sqlite.NewInMemory()
	require.NoError(t, err)
	t.Cleanup(func() { s.Close(context.Background()) })
	_, err = s.SaveUser(ctx, db.SaveUserOpts{Username: "admin", Password: "original-password", Role: models.UserRoleAdmin})
	require.NoError(t, err)
	_, err = s.SaveUser(ctx, db.SaveUserOpts{Username: "owner", Password: "original-password", Role: models.UserRoleUser})
	require.NoError(t, err)
	registry := enrichment.NewRegistry()
	require.NoError(t, registry.Register(enrichment.MusicBrainzDescriptor, healthMetadataSource324{}))
	require.NoError(t, s.ConfigureEnrichmentProviders(ctx, registry))
	require.NoError(t, s.Exec(`INSERT INTO recordings(id) VALUES(901),(902),(903),(904);
		INSERT INTO occurrences(id,recording_id,presented_title) VALUES
		(901,901,'Absent row'),(902,902,'Partial row'),(903,903,'Failed provider row'),(904,904,'Foreign row');
		INSERT INTO listens(profile_id,track_id,listened_at,event_id) VALUES
		(1,901,1700000000,'health324-one'),(1,902,1700000100,'health324-two'),
		(1,903,1700000200,'health324-three'),(2,904,1700000300,'health324-foreign');
		INSERT INTO metadata_sources(source,instance) VALUES('musicbrainz-search','health324');
		INSERT INTO enrichment_absences(profile_id,source_id,occurrence_id,partial)
		SELECT 1,id,901,0 FROM metadata_sources WHERE source='musicbrainz-search';
		INSERT INTO enrichment_absences(profile_id,source_id,occurrence_id,partial)
		SELECT 1,id,902,0 FROM metadata_sources WHERE source='musicbrainz-search';
		INSERT INTO metadata_values(profile_id,recording_id,occurrence_id,event_id,kind,value,instance,source,observed_at)
		VALUES(1,902,902,'health324-two','genre','Ambient','local','manual','2026');
		INSERT INTO integrations(id,profile_id,source_type,created_at) VALUES('health324',1,'listenbrainz',0),('foreign324',2,'listenbrainz',0);`))
	now := time.Now().Unix()
	for _, row := range []struct {
		receipt, snapshot   string
		profile, occurrence int
	}{
		{"missing324", `{"title":"Missing metadata row","client":"missing"}`, 1, 901},
		{"partial324", `{"title":"Incomplete metadata row","artist":"Artist","client":"partial"}`, 1, 902},
		{"failed324", `{"title":"Failed provider row","artist":"Artist","release":"Album","client":"provider"}`, 1, 903},
		{"unidentified324", `{"title":"Unidentified row","client":"unidentified"}`, 1, 0},
		{"foreign324", `{"title":"Foreign row","client":"foreign"}`, 2, 904},
	} {
		source := "health324"
		if row.profile == 2 {
			source = "foreign324"
		}
		require.NoError(t, s.Exec(`INSERT INTO ingest_events(receipt_id,profile_id,source_instance_id,schema_version,
			source_type,adapter_version,batch_id,item_ordinal,operation,received_at,listened_at,time_precision,
			time_semantics,original_snapshot,snapshot_digest,digest_version,occurrence_id,recording_id)
			VALUES(?,?,?,1,'listenbrainz','1',?,0,'single',?,1700000000,'second','start',?,'fixture','1',nullif(?,0),nullif(?,0))`,
			row.receipt, row.profile, source, row.receipt, now, row.snapshot, row.occurrence, row.occurrence), row.receipt)
	}
	require.NoError(t, s.Exec(`INSERT INTO enrichment_jobs(receipt_id) VALUES('failed324');
		INSERT INTO enrichment_provider_runs(receipt_id,provider,chain,state,instance,finished_at)
		VALUES('failed324','musicbrainz','identity','failed','health324',?);
		INSERT INTO ingest_events(receipt_id,profile_id,source_instance_id,schema_version,source_type,adapter_version,
		batch_id,item_ordinal,operation,received_at,listened_at,time_precision,time_semantics,original_snapshot,snapshot_digest,
		digest_version,state,identity_status,occurrence_id,recording_id)
		VALUES('review324',1,'health324',1,'listenbrainz','1','review324',0,'single',?,1700000000,'second','start',
		'{"title":"Review row","artist":"Artist","client":"review"}','fixture','1','pending_duplicate','resolved',901,901)`, now, now))
	catalog, err := i18n.Load("../../langs")
	require.NoError(t, err)
	h, err := adminui.New(s, adminui.Options{ImageCache: imagecache.New(t.TempDir()), Languages: catalog, DisableRateLimit: true})
	require.NoError(t, err)
	var cookie *http.Cookie
	call := func(method, path, language string, values url.Values) *httptest.ResponseRecorder {
		t.Helper()
		var body io.Reader
		if values != nil {
			body = strings.NewReader(values.Encode())
		}
		r := httptest.NewRequest(method, path, body)
		if values != nil {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if cookie != nil {
			r.AddCookie(cookie)
		}
		if language != "" {
			r.AddCookie(&http.Cookie{Name: "tunetrail_language", Value: language})
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	csrf := func(body string) string {
		t.Helper()
		match := regexp.MustCompile(`name="csrf_token" value="([^"]+)"`).FindStringSubmatch(body)
		require.Len(t, match, 2)
		return match[1]
	}
	login := call("GET", "/login", "", nil)
	cookie = login.Result().Cookies()[0]
	logged := call("POST", "/admin/login", "", url.Values{"csrf_token": {csrf(login.Body.String())}, "username": {"admin"}, "password": {"original-password"}})
	require.Equal(t, 303, logged.Code)
	for _, c := range logged.Result().Cookies() {
		if c.MaxAge >= 0 && c.Value != "" {
			cookie = c
		}
	}

	for _, lang := range []string{"en", "pt-BR"} {
		t.Run(lang, func(t *testing.T) {
			w := call("GET", "/admin/health?profile=1&tab=metadata", lang, nil)
			require.Equal(t, 200, w.Code, w.Body.String())
			body := w.Body.String()
			require.NotContains(t, body, ">REVIEW</button>")
			require.NotContains(t, body, "Foreign row")
			label := "Review metadata"
			if lang == "pt-BR" {
				label = "Revisar metadados"
			}
			// Each category must actually contain its fixture before checking its action.
			for _, name := range []string{"Absent row", "Partial row", "Failed provider row"} {
				require.Contains(t, body, name)
			}
			rows := regexp.MustCompile(`(?s)<div class="ingestion-absence-row">(.*?)</div>`).FindAllStringSubmatch(body, -1)
			require.Len(t, rows, 3)
			for _, row := range rows {
				require.Contains(t, row[1], `class="admin-button account-action metadata-review-open"`)
				require.Contains(t, row[1], label)
				link := regexp.MustCompile(`data-review-url="([^"]+)"`).FindStringSubmatch(row[1])
				require.Len(t, link, 2)
				opened := call("GET", html.UnescapeString(link[1]), lang, nil)
				require.Equal(t, 200, opened.Code)
				require.Contains(t, opened.Body.String(), `name="item" value="track:`)
			}
			for _, receipt := range []string{"missing324", "partial324", "unidentified324", "review324"} {
				// These buttons are rendered in receipts and review rows, not only in absences.
				require.Contains(t, body, fmt.Sprintf(`name="metadata_receipt" value="%s"`, receipt))
				opened := call("GET", "/admin/health?profile=1&tab=metadata&metadata_receipt="+receipt, lang, nil)
				require.Equal(t, 200, opened.Code, opened.Body.String())
				if receipt == "unidentified324" {
					require.NotContains(t, opened.Body.String(), `action="/admin/health/metadata?`)
				} else {
					require.Contains(t, opened.Body.String(), `name="item" value="track:`)
				}
			}
			// Assert within the owning row, since the same receipt can also appear in Inbox.
			reviews := regexp.MustCompile(`(?s)<section[^>]+aria-labelledby="health-review">(.*?)</section>`).FindStringSubmatch(body)
			require.Len(t, reviews, 2)
			require.Contains(t, reviews[1], `name="metadata_receipt" value="review324"`)
			examples := regexp.MustCompile(`(?s)<div\s+class="health-receipt-example">(.*?)</form>\s*</div>`).FindAllStringSubmatch(body, -1)
			require.NotEmpty(t, examples)
			for _, example := range examples {
				require.Contains(t, example[1], `class="metadata-review-open account-action"`)
				require.Contains(t, example[1], label)
			}
			for _, tab := range []string{"quality", "reviews", "metadata", "deliveries"} {
				w = call("GET", "/admin/health?profile=1&tab="+tab, lang, nil)
				require.Regexp(t, fmt.Sprintf(`tab=%s"\s+aria-current="page"`, tab), w.Body.String())
				require.Contains(t, w.Body.String(), fmt.Sprintf(`data-health-panel="%s" data-active="true"`, tab))
			}
		})
	}
	for query, tab := range map[string]string{"review_page=1": "reviews", "absence_page=1": "metadata", "source_page=1": "deliveries", "discard_page=1": "deliveries", "days=7": "deliveries", "tab=unknown": "quality"} {
		w := call("GET", "/admin/health?profile=1&"+query, "", nil)
		require.Equal(t, 200, w.Code)
		require.Contains(t, w.Body.String(), fmt.Sprintf(`data-health-panel="%s" data-active="true"`, tab))
	}
	for _, path := range []string{"/admin/health?profile=1&metadata_receipt=foreign324", "/admin/health?profile=1&metadata_review=track:904"} {
		require.Equal(t, 404, call("GET", path, "", nil).Code)
	}
	page := call("GET", "/admin/health?profile=1&metadata_review=track:901", "", nil)
	w := call("POST", "/admin/health/metadata?profile=1", "", url.Values{"csrf_token": {csrf(page.Body.String())}, "item": {"track:901"}, "track:901:first_recording_date": {"2001"}})
	require.Equal(t, 303, w.Code, w.Body.String())
	require.Equal(t, "/admin/health?profile=1&tab=metadata#health-absences", w.Header().Get("Location"))
	for _, action := range []struct {
		path, destination string
		values            url.Values
	}{
		{"review-setting", "reviews#health-review", url.Values{"enabled": {"1"}}},
		{"reprocess-all", "reviews#health-failures", url.Values{"profile": {"1"}}},
		{"reconsult", "metadata#health-absences", url.Values{"absence-track-901": {"1"}}},
	} {
		action.values.Set("csrf_token", csrf(page.Body.String()))
		result := call("POST", "/admin/health/"+action.path+"?profile=1", "", action.values)
		require.Equal(t, 303, result.Code, result.Body.String())
		require.Equal(t, "/admin/health?profile=1&tab="+action.destination, result.Header().Get("Location"))
	}
	session, err := s.SaveSession(ctx, 2, time.Now().Add(time.Hour), false)
	require.NoError(t, err)
	cookie = &http.Cookie{Name: "tunetrail_session", Value: session.ID.String()}
	require.Contains(t, []int{403, 404}, call("GET", "/admin/health?profile=1&metadata_receipt=missing324", "", nil).Code)
	require.Equal(t, 404, call("GET", "/admin/health?profile=2&metadata_receipt=missing324", "", nil).Code)
	require.Equal(t, 200, call("GET", "/admin/health?profile=2&metadata_receipt=foreign324", "", nil).Code)
}
