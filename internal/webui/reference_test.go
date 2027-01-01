package webui

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/webassets"

	"github.com/ebrgr/tunetrail/internal/adminui"
	"github.com/ebrgr/tunetrail/internal/adminweb"
	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/enrichment"
	feedbackview "github.com/ebrgr/tunetrail/internal/feedback"
	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/memkv"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/ebrgr/tunetrail/internal/reconciliation"
	"github.com/ebrgr/tunetrail/internal/version"
)

// referenceStore fixes the interest clock seam without changing production aggregation.
type referenceStore struct{ *sqlite.Sqlite }

func (s referenceStore) GetInterest(ctx context.Context, o db.GetInterestOpts) ([]db.InterestBucket, error) {
	buckets, err := s.Sqlite.GetInterest(ctx, o)
	if err != nil {
		return nil, err
	}
	var count int64
	for _, b := range buckets {
		count += b.ListenCount
	}
	return []db.InterestBucket{{BucketStart: time.Date(2024, 5, 1, 0, 0, 0, 0, time.UTC), BucketEnd: time.Date(2024, 6, 1, 12, 0, 0, 0, time.UTC), ListenCount: count}}, nil
}

// softwareReferenceStore354 keeps the full reference surface while exposing both
// Others labels and all seven chart colors, without changing stored fixture listens.
type softwareReferenceStore354 struct {
	referenceStore
	names int
}

// ClientDistribution reuses the label-test counts in the full reference handler.
func (s softwareReferenceStore354) ClientDistribution(ctx context.Context, tf db.Timeframe) ([]db.ClientCount, error) {
	return (softwareCountStore354{names: s.names, missing: true}).ClientDistribution(ctx, tf)
}

// referenceSettings supplies a fictitious, stable server-settings snapshot.
type referenceSettings struct{}

// TOMLKey returns the managed configuration location.
func (referenceSettings) TOMLKey(name string) (string, bool) { return cfg.TOMLKey(name) }

// CurrentName returns the current environment alias.
func (referenceSettings) CurrentName(name string) string { return cfg.CurrentName(name) }

// ValidateSubsonicDraft validates a connection draft without publishing it.
func (referenceSettings) ValidateSubsonicDraft(raw, params string) (string, error) {
	return cfg.ValidateSubsonicDraft(raw, params)
}

// EnrichmentSettings converts managed values into registry settings.
func (referenceSettings) EnrichmentSettings(values map[string]string) []cfg.EnrichmentProviderSetting {
	return cfg.EnrichmentSettings(values)
}

func (referenceSettings) Read(context.Context) (cfg.SettingsSnapshot, error) {
	// The presentation fixture includes the enabled default without reading operational settings.
	values := map[string]string{cfg.ENABLE_STRUCTURED_LOGGING_ENV: "false", cfg.SHOW_NEWS_ENV: "true", cfg.CHECK_UPDATES_ENV: "true", "TUNETRAIL_ENRICHMENT_ENABLED": "true", "TUNETRAIL_ENRICHMENT_HISTORY_ENABLED": "true"}
	for _, source := range []string{"NAVIDROME", "MUSICBRAINZ", "LISTENBRAINZ"} {
		prefix := "TUNETRAIL_ENRICHMENT_" + source
		values[prefix+"_ENABLED"] = "true"
		values[prefix+"_PRIORITY"] = "100"
		values[prefix+"_RATE"] = "1"
		values[prefix+"_PER_MINUTE"] = "60"
		values[prefix+"_TIMEOUT"] = "5"
	}
	return cfg.SettingsSnapshot{Revision: strings.Repeat("a", 64), Saved: values, Effective: values, Active: values, Origins: map[string]cfg.Origin{}, SavedOrigins: map[string]cfg.Origin{}}, nil
}
func (referenceSettings) Save(context.Context, string, map[string]string) (cfg.SettingsSnapshot, error) {
	return referenceSettings{}.Read(context.Background())
}

// TestUIReference exports isolated handlers and hashes flag assets instead of duplicating the vendored package.
func TestUIReference(t *testing.T) {
	out := os.Getenv("TUNETRAIL_UI_REFERENCE")
	if out == "" {
		t.Skip("set TUNETRAIL_UI_REFERENCE to an empty output directory")
	}
	// Freeze the fixture presentation version so product release bumps do not rewrite the baseline.
	previousVersion := version.Current
	version.Current = "0.10"
	t.Cleanup(func() { version.Current = previousVersion })
	// Make exports the developer .env; never let operational configuration enter this fixture.
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if (strings.HasPrefix(key, "TUNETRAIL_") || strings.HasPrefix(key, "KOITO_")) && key != "TUNETRAIL_UI_REFERENCE" && key != "TUNETRAIL_WEB_DIR" && key != "TUNETRAIL_LANGS_DIR" {
			t.Setenv(key, "")
		}
	}
	if err := os.Mkdir(out, 0755); err != nil {
		t.Fatal(err)
	}
	write := func(name string, data []byte) {
		t.Helper()
		p := filepath.Join(out, name)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0644); err != nil {
			t.Fatal(err)
		}
	}
	s := pageStoreWithCatalog(t, "")
	now := time.Date(2024, 6, 1, 12, 0, 0, 0, time.UTC)
	if err := s.Exec(`DELETE FROM listens; INSERT INTO listens(profile_id,track_id,listened_at,event_id,origin,client) VALUES(1,1,1714564800,'fixture-1','listenbrainz_api','spotify'),(1,2,1714564800,'fixture-2','legacy',''),(2,1,1714564800,'fixture-3','legacy','navidrome'),(2,3,1714564800,'fixture-4','legacy','')`); err != nil {
		t.Fatal(err)
	}
	if err := s.Exec(`UPDATE listening_profiles SET display_name='Fictional Alpha' WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	_, err := s.SaveUser(context.Background(), db.SaveUserOpts{Username: "reference-admin", Password: "fictional-password", Role: models.UserRoleAdmin})
	if err != nil {
		t.Fatal(err)
	}
	// Descriptive fixtures are fictional and remain isolated to the reference database.
	if err := s.Exec(`INSERT INTO metadata_sources VALUES(101,'manual','fixture'),(102,'musicbrainz','fixture');
 INSERT INTO descriptive_metadata(profile_id,occurrence_id,source_id,kind,value,observed_at) VALUES(1,1,102,'genre','Rock','2024'),(1,1,101,'recording_year','1985','2024'),(1,2,101,'genre','Rock','2024'),(1,2,101,'genre','Jazz','2024'),(1,2,101,'genre','Ambient','2024'),(1,2,101,'genre','Electronic','2024'),(1,2,101,'genre','Folk','2024'),(1,2,101,'recording_year','2021','2024');
 INSERT INTO descriptive_metadata(profile_id,release_id,source_id,kind,value,observed_at) VALUES(1,1,102,'tag','Instrumental','2024'),(1,1,102,'first_release_date','1985-03','2024'),(1,1,102,'release_date','2001-04-12','2024');
 INSERT INTO descriptive_metadata(profile_id,artist_id,source_id,kind,value,observed_at) VALUES(1,1,101,'artist_origin_country','BR','2024'),(1,1,102,'genre','Alternative','2024')`); err != nil {
		t.Fatal(err)
	}
	// Extra fictional counts expose four distinct legend positions and tied lower bars in captures.
	if err := s.Exec(`INSERT INTO tracks(id,release_id,duration) VALUES(4,1,180),(5,1,180);
 INSERT INTO track_aliases VALUES(4,'Fictional Dawn','User',1),(5,'Fictional Dusk','User',1);
 INSERT INTO artist_tracks VALUES(1,4,1),(1,5,1);
 INSERT INTO listens(profile_id,track_id,listened_at,event_id,client) VALUES(1,4,1714564801,'fixture-41','Navidrome'),(1,4,1714564802,'fixture-42','Navidrome'),(1,4,1714564803,'fixture-43','Navidrome'),(1,4,1714564804,'fixture-44','Navidrome'),(1,5,1714564805,'fixture-51','Navibeat'),(1,5,1714564806,'fixture-52','Navibeat'),(1,5,1714564807,'fixture-53','Navibeat');
 INSERT INTO descriptive_metadata(profile_id,occurrence_id,source_id,kind,value,observed_at) VALUES(1,4,101,'genre','Synth-pop','2024'),(1,5,101,'genre','Post-rock','2024'),(1,4,101,'recording_year','1995','2024'),(1,5,101,'recording_year','2005','2024')`); err != nil {
		t.Fatal(err)
	}
	// Preserve the reference slug and show its protected entry in the public directory.
	if err := s.Exec(`UPDATE listening_profiles SET slug='user-1',require_login=1 WHERE display_name='reference-admin'`); err != nil {
		t.Fatal(err)
	}
	// ISSUE-264: fictional secondary artists and releases expose both result columns.
	if err := s.Exec(`INSERT INTO artists(id) VALUES(3),(4);
INSERT INTO artist_aliases VALUES(3,'Fictional Tide','fixture',1),(4,'Fictional Clouds','fixture',1);
INSERT INTO releases(id) VALUES(3),(4);
INSERT INTO release_aliases VALUES(3,'Paper Horizon','fixture',1),(4,'Quiet Lanterns','fixture',1);
INSERT INTO artist_releases VALUES(3,3,1),(4,4,1);
INSERT INTO tracks(id,release_id,duration) VALUES(6,3,180),(7,4,180);
INSERT INTO track_aliases VALUES(6,'Fictional Echoes','fixture',1),(7,'A fictional title beyond the horizon and across the quiet sea','fixture',1);
INSERT INTO artist_tracks VALUES(3,6,1),(4,7,1);
INSERT INTO listens(profile_id,track_id,listened_at,event_id,client) VALUES(1,3,1714564808,'fixture-31',''),(1,6,1714564809,'fixture-61','Plexamp'),(1,7,1714564810,'fixture-71','listenbrainz');
INSERT INTO descriptive_metadata(profile_id,artist_id,source_id,kind,value,observed_at) VALUES(1,3,101,'artist_origin_country','PT','2024'),(1,4,101,'artist_origin_country','JP','2024');`); err != nil {
		t.Fatal(err)
	}
	live, err := NewHandler(referenceStore{s}, Options{AutomaticNews: true, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	// The production preview clock is intentionally not injectable. Its test fixture pins calendar cells.
	previewTemplates, err := loadTemplates("/preview-assets")
	if err != nil {
		t.Fatal(err)
	}
	preview := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := makePage(r)
		p.Cells = nil
		today := time.Date(2024, 6, 1, 0, 0, 0, 0, time.FixedZone("America/Sao_Paulo", -3*3600))
		start := today.AddDate(0, 0, -int(today.Weekday())-35*7)
		for i := range 36 * 7 {
			date := start.AddDate(0, 0, i)
			count := activityCount(date)
			p.Cells = append(p.Cells, Cell{date.Format("02/01/2006") + fmt.Sprintf(" %d plays", count), count, fmt.Sprintf("%.3f", 0.1+float64(count)/100*0.9), date.After(today), i / 7})
		}
		if err := previewTemplates.ExecuteTemplate(w, "page/preview", p); err != nil {
			t.Error(err)
		}
	})
	reconciliationRoot := t.TempDir()
	admin, err := adminui.New(s, adminui.Options{AutomaticNews: true, ReconciliationRoot: reconciliationRoot, DisableRateLimit: true, Settings: referenceSettings{}, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	type entry struct {
		Name, Route string
		Status      int
	}
	var entries []entry
	playbackRevision := regexp.MustCompile(`data-now-playing="v[0-9a-f-]+\.[0-9]+"`)
	volatile := regexp.MustCompile(`(name="(?:csrf_token|submission_token|plan)" value=")[^"]*(")`)
	// Only volatile form tokens and playback revisions are masked; card content retains all bytes.
	save := func(name, route string, h http.Handler, cookie *http.Cookie) {
		t.Helper()
		r := httptest.NewRequest("GET", route, nil)
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", route, w.Code, w.Body.String())
		}
		body := volatile.ReplaceAllString(w.Body.String(), `${1}REFERENCE_TOKEN${2}`)
		body = playbackRevision.ReplaceAllString(body, `data-now-playing="REFERENCE_PLAYBACK"`)
		write(name+".html", []byte(body))
		entries = append(entries, entry{name, route, w.Code})
	}
	for name, route := range map[string]string{"profiles": "/", "home": "/alpha?period=all_time&tz=UTC", "genres": "/alpha/chart/top/genres?period=all_time&tz=UTC", "decades": "/alpha/chart/top/decades?period=all_time&tz=UTC", "countries": "/alpha/chart/top/countries?period=all_time&tz=UTC", "artists": "/alpha/chart/top/artists?period=all_time&tz=UTC", "albums": "/alpha/chart/top/albums?period=all_time&tz=UTC", "tracks": "/alpha/chart/top/tracks?period=all_time&tz=UTC", "listens": "/alpha/listens?period=all_time&tz=UTC", "artist": "/alpha/artist/1?tz=UTC", "album": "/alpha/album/1?tz=UTC", "track": "/alpha/track/1?tz=UTC", "rewind": "/alpha/rewind?year=2024&month=5&tz=UTC", "rewind-year": "/alpha/rewind?year=2024&tz=UTC", "empty": "/empty?tz=UTC",
		"obsessions": "/alpha/obsessions?period=all_time&tz=UTC"} { // ISSUE-367
		save("public/"+name, route, live, nil)
	}
	catalog, localeErr := i18n.Load("../../langs")
	if localeErr != nil {
		t.Fatal(localeErr)
	}
	localized, localeErr := NewHandler(referenceStore{s}, Options{AutomaticNews: true, Languages: catalog, Now: func() time.Time { return now }})
	if localeErr != nil {
		t.Fatal(localeErr)
	}
	languageCookie := &http.Cookie{Name: "tunetrail_language", Value: "pt-BR"}
	// ISSUE-368: the covers and sessions views of the history page.
	for _, fixture := range []struct{ name, path string }{
		{"listens-covers", "/alpha/listens?period=all_time&tz=UTC&view=covers"},
		{"listens-sessions", "/alpha/listens?period=all_time&tz=UTC&view=sessions"},
	} {
		save("public/"+fixture.name, fixture.path, localized, nil)
		save("public/"+fixture.name+"-pt-BR", fixture.path, localized, languageCookie)
	}
	// ISSUE-303: populated and empty milestone references use fictional historical totals.
	milestoneFacts := &milestoneStore303{Sqlite: s, facts: db.HistoricalStats{
		ListenCount: 1248, TrackCount: 386, AlbumCount: 48, ArtistCount: 72,
		SecondsListened: 4236 * 60, DaysActive: 46, LongestStreak: 9,
		FirstUnix: 1704067200, HasFirst: true,
	}}
	milestonePages, err := NewHandler(milestoneFacts, Options{AutomaticNews: true, Languages: catalog, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	for _, fixture := range []struct{ name, path string }{
		{"home-milestones", "/alpha?period=month&tz=UTC"},
		{"milestones", "/alpha/milestones?tz=UTC"},
		{"milestones-empty", "/empty/milestones?tz=UTC"},
	} {
		save("public/"+fixture.name, fixture.path, milestonePages, nil)
		save("public/"+fixture.name+"-pt-BR", fixture.path, milestonePages, languageCookie)
	}
	// ISSUE-354: dedicated software fixtures pin singular/plural across all text surfaces.
	for _, names := range []int{6, 7} {
		software, err := NewHandler(softwareReferenceStore354{referenceStore{s}, names}, Options{AutomaticNews: true, Languages: catalog, Now: func() time.Time { return now }})
		if err != nil {
			t.Fatal(err)
		}
		name := fmt.Sprintf("public/home-software-%d", names)
		save(name, "/alpha?period=all_time&tz=UTC", software, nil)
		save(name+"-pt-BR", "/alpha?period=all_time&tz=UTC", software, languageCookie)
	}

	for name, route := range map[string]string{"home": "/alpha?period=all_time&tz=America%2FSao_Paulo", "artist": "/alpha/artist/1", "album": "/alpha/album/1", "track": "/alpha/track/1", "artists": "/alpha/chart/top/artists?period=all_time", "albums": "/alpha/chart/top/albums?period=all_time", "tracks": "/alpha/chart/top/tracks?period=all_time", "genres": "/alpha/chart/top/genres?period=all_time", "decades": "/alpha/chart/top/decades?period=all_time", "countries": "/alpha/chart/top/countries?period=all_time",
		"obsessions": "/alpha/obsessions?period=all_time"} { // ISSUE-367
		save("public/"+name+"-pt-BR", route, localized, languageCookie)
	}
	// Export localized rewind states for fictional screenshot coverage.
	save("public/rewind-pt-BR", "/alpha/rewind?year=2024&month=5&tz=UTC", localized, languageCookie)
	save("public/rewind-year-pt-BR", "/alpha/rewind?year=2024&tz=UTC", localized, languageCookie)
	// Pin December separately so the partial annual choice is covered without moving other fixtures.
	december, err := NewHandler(referenceStore{s}, Options{AutomaticNews: true, Languages: catalog, Now: func() time.Time {
		return time.Date(2024, 12, 1, 0, 0, 0, 0, time.UTC)
	}})
	if err != nil {
		t.Fatal(err)
	}
	save("public/rewind-december", "/alpha/rewind?year=2024&tz=UTC", december, nil)
	save("public/rewind-december-pt-BR", "/alpha/rewind?year=2024&tz=UTC", december, languageCookie)
	// Exercise compact rankings with durations and the empty-period presentation.
	save("public/rewind-time", "/alpha/rewind?year=2024&month=5&tz=UTC&show_time=1", live, nil)
	save("public/rewind-time-pt-BR", "/alpha/rewind?year=2024&month=5&tz=UTC&show_time=1", localized, languageCookie)
	save("public/rewind-empty", "/empty/rewind?year=2024&month=5&tz=UTC", live, nil)
	save("public/rewind-empty-pt-BR", "/empty/rewind?year=2024&month=5&tz=UTC", localized, languageCookie)
	// The comparison captures add a small previous period without changing other fixtures.
	if err := s.Exec(`INSERT INTO listens(profile_id,track_id,listened_at,event_id,duration_played) VALUES
 (1,1,1713614400,'facts-previous-1',180),(1,1,1713614401,'facts-previous-2',180),(1,1,1713614402,'facts-previous-3',180)`); err != nil {
		t.Fatal(err)
	}
	save("public/home-period", "/alpha?period=month&tz=UTC", live, nil)
	save("public/home-period-pt-BR", "/alpha?period=month&tz=America%2FSao_Paulo", localized, languageCookie)
	if err := s.Exec(`DELETE FROM listens WHERE event_id LIKE 'facts-previous-%'`); err != nil {
		t.Fatal(err)
	}
	// ISSUE-093: temporary April plays make May rankings show every kind of movement.
	if err := s.Exec(`INSERT INTO listens(profile_id,track_id,listened_at,event_id) VALUES
 (1,5,1713614400,'rank-previous-1'),(1,5,1713614401,'rank-previous-2'),(1,5,1713614402,'rank-previous-3'),
 (1,4,1713614403,'rank-previous-4'),(1,4,1713614404,'rank-previous-5'),(1,6,1713614405,'rank-previous-6')`); err != nil {
		t.Fatal(err)
	}
	save("public/tracks-compare", "/alpha/chart/top/tracks?year=2024&month=5&tz=UTC", live, nil)
	save("public/tracks-compare-pt-BR", "/alpha/chart/top/tracks?year=2024&month=5&tz=UTC", localized, languageCookie)
	if err := s.Exec(`DELETE FROM listens WHERE event_id LIKE 'rank-previous-%'`); err != nil {
		t.Fatal(err)
	}
	// Export actual empty, disabled and page-two handlers for no-JavaScript visual checks.
	disabled, err := NewHandler(referenceStore{s}, Options{AutomaticNews: true, Languages: catalog, Now: func() time.Time { return now }, EnrichmentEnabled: func(context.Context) (bool, error) { return false, nil }})
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"artists", "albums", "tracks", "genres", "decades", "countries"} {
		save("public/empty-"+kind+"-pt-BR", "/empty/chart/top/"+kind+"?period=all_time", localized, languageCookie)
		save("public/disabled-"+kind+"-pt-BR", "/alpha/chart/top/"+kind+"?period=all_time", disabled, languageCookie)
	}
	save("public/tracks-page2-pt-BR", "/alpha/chart/top/tracks?period=all_time&limit=1&page=2", localized, languageCookie)
	save("public/tracks-release-pt-BR", "/alpha/chart/top/tracks?period=all_time&group_by=release", localized, languageCookie)
	// Preview calendar cells use the same fixed date as the public fixture.
	save("preview/profiles", "/", preview, nil)
	save("preview/home", "/demo?period=all_time", preview, nil)
	r := httptest.NewRequest("GET", "/admin", nil)
	w := httptest.NewRecorder()
	admin.ServeHTTP(w, r)
	csrf := regexp.MustCompile(`name="csrf_token" value="([^"]+)"`).FindStringSubmatch(w.Body.String())
	if len(csrf) != 2 {
		t.Fatal("login csrf missing")
	}
	save("admin/login", "/admin", admin, nil)
	form := url.Values{"csrf_token": {csrf[1]}, "username": {"reference-admin"}, "password": {"fictional-password"}, "next": {"/admin"}}
	r = httptest.NewRequest("POST", "/admin/login", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range w.Result().Cookies() {
		r.AddCookie(c)
	}
	w = httptest.NewRecorder()
	admin.ServeHTTP(w, r)
	if w.Code != 303 {
		t.Fatalf("fictional login: %d", w.Code)
	}
	var session *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == adminweb.SessionCookie && c.Value != "" && c.MaxAge >= 0 {
			session = c
		}
	}
	if session == nil {
		t.Fatal("session missing")
	}
	for name, route := range map[string]string{"profiles": "/admin?profile=1", "account": "/account", "sign-out": "/admin/sign-out", "settings": "/admin/settings", "artist": "/alpha/manage/artist/1", "album": "/alpha/manage/album/1", "track": "/alpha/manage/track/1", "image": "/alpha/manage/album/1/image", "merge": "/alpha/manage/track/1/review?action=merge&to=2", "delete": "/admin/profile/1/delete-review"} {
		save("admin/"+name, route, admin, session)
	}
	// Export populated health diagnostics and provenance using fixed timestamps.
	if err := s.SetProfileRelay(t.Context(), 1, "https://fixture.invalid", "fixture-only"); err != nil {
		t.Fatal(err)
	}
	if err := s.Exec(`UPDATE relay_destinations SET awaiting_approval=0 WHERE profile_id=1;
		INSERT INTO integrations(id,profile_id,source_type,display_name,created_at)
		VALUES('reference-source',1,'listenbrainz','Fictional player',0);
		INSERT INTO ingest_events(receipt_id,profile_id,source_instance_id,schema_version,source_type,adapter_version,batch_id,
			item_ordinal,operation,received_at,time_precision,time_semantics,original_snapshot,snapshot_digest,digest_version,
			duplicate_decision,stored_reason_codes,stored_rule_version,stored_evidence,state)
		VALUES('reference-receipt',1,'reference-source',1,'listenbrainz','1','reference',0,'single',1714564800,'second','start',
			'{"client":"Fictional client"}','reference','1','review','["ambiguous_time_candidate"]',
			'occurrence-v1','{"delta_seconds":3,"recording_mbid_match":true}','pending_identity');
		INSERT INTO ingest_events(receipt_id,profile_id,source_instance_id,schema_version,source_type,adapter_version,batch_id,
			item_ordinal,operation,received_at,time_precision,time_semantics,original_snapshot,snapshot_digest,digest_version,
			state,attempt_count,parked_at,park_reason)
		VALUES('f0000000-0000-4000-8000-000000000173',1,'reference-source',1,'listenbrainz','1','reference-failed',0,'single',
			1714564800,'second','start','{"client":"Fictional client"}','reference','1','retryable',5,
			1714565700,'retry_exhausted');
		INSERT INTO integrations(id,profile_id,source_type,created_at)
		VALUES('relay:1',1,'listenbrainz-relay',0);
		INSERT INTO ingest_events(receipt_id,profile_id,source_instance_id,schema_version,source_type,adapter_version,batch_id,
			item_ordinal,operation,received_at,time_precision,time_semantics,original_snapshot,snapshot_digest,digest_version,
			state,duplicate_decision,stored_reason_codes,stored_rule_version,event_id,occurrence_id,recording_id,identity_status)
		SELECT 'reference-active',l.profile_id,'reference-source',1,'listenbrainz','1','reference-2',0,'single',1714564860,'second','start',
			'{"client":"Fictional client"}','reference','1','accepted','different','["no_candidate"]','active-v1',
			l.event_id,l.track_id,o.recording_id,'resolved'
		FROM listens l JOIN occurrences o ON o.id=l.track_id WHERE l.profile_id=1 AND l.track_id=1;
		INSERT INTO outbox(id,profile_id,destination_id,event_id,operation,delivery_key,state,created_at,attempt_count,result,format_version)
		SELECT 'reference-delivery',profile_id,'relay:1',event_id,'listen','reference','failed',1714564860,3,'{"reason":"item_rejected"}',1
		FROM ingest_events WHERE receipt_id='reference-active';
		INSERT INTO ingest_events(receipt_id,profile_id,source_instance_id,schema_version,source_type,adapter_version,batch_id,
			item_ordinal,operation,received_at,listened_at,time_precision,time_semantics,original_snapshot,snapshot_digest,digest_version,
			state,duplicate_decision,stored_reason_codes,stored_rule_version,stored_evidence,resolution_version,identity_status,occurrence_id,recording_id)
		SELECT 'f0000000-0000-4000-8000-000000000181',profile_id,source_instance_id,1,'listenbrainz','1','reference-review',
			0,'single',1714564920,1714564800,'second','start','{}','reference','1','pending_duplicate',
			'review','["legacy_identity_collision"]','active-v1',json_object('candidate_event_id',event_id),1,'resolved',occurrence_id,recording_id
		FROM ingest_events WHERE receipt_id='reference-active'`); err != nil {
		t.Fatal(err)
	}
	// Use two credentials with the same client and fixed receiving times within the window.
	if err := s.Exec(`INSERT INTO api_keys(id,key,profile_id,created_at,label)
		VALUES(1841,'fixture-living-room-token',1,0,'Living room'),(1842,'fixture-phone-token',1,0,'Phone');
		INSERT INTO ingest_events(receipt_id,profile_id,source_instance_id,schema_version,source_type,adapter_version,batch_id,
			item_ordinal,operation,received_at,time_precision,time_semantics,original_snapshot,snapshot_digest,digest_version,api_key_id,state)
		VALUES('inbox-missing',1,'reference-source',1,'listenbrainz','1','inbox-missing',0,'single',1717241400,
			'second','start','{"title":"Morning radio","client":"Fictional player"}','reference','1',1841,'received'),
		      ('inbox-incomplete',1,'reference-source',1,'listenbrainz','1','inbox-incomplete',0,'single',1717241700,
			'second','start','{"title":"Evening song","artist":"Example artist","client":"Fictional player"}','reference','1',1842,'received')`); err != nil {
		t.Fatal(err)
	}

	// Regenerate historical progress and provider controls on isolated fictional data.
	registry := enrichment.NewRegistry()
	for _, descriptor := range []enrichment.Descriptor{enrichment.SubsonicDescriptor, enrichment.MusicBrainzDescriptor, enrichment.ListenBrainzDescriptor} {
		if err := registry.Register(descriptor, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.ConfigureEnrichmentProviders(t.Context(), registry); err != nil {
		t.Fatal(err)
	}
	if err := s.Exec(`INSERT INTO enrichment_jobs(receipt_id,state) VALUES('reference-active','failed');
 INSERT INTO enrichment_provider_runs(receipt_id,provider,chain,state,finished_at) VALUES('reference-active','musicbrainz','metadata','failed',1714564860)`); err != nil {
		t.Fatal(err)
	}
	save("admin/ingest-health", "/admin/health?profile=1", admin, session)
	save("admin/settings-enrichment", "/admin/settings/enrichment", admin, session)
	localizedAdmin, err := adminui.New(s, adminui.Options{AutomaticNews: true, ReconciliationRoot: reconciliationRoot, Languages: catalog, DisableRateLimit: true, Settings: referenceSettings{}, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	portuguese := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.AddCookie(languageCookie)
		localizedAdmin.ServeHTTP(w, r)
	})
	save("admin/ingest-health-pt-BR", "/admin/health?profile=1", portuguese, session)
	save("admin/settings-enrichment-pt-BR", "/admin/settings/enrichment", portuguese, session)
	// Export every shared-tab destination in both languages with fictional authenticated accounts.
	for _, locale := range []struct {
		suffix  string
		handler http.Handler
	}{{"", localizedAdmin}, {"-pt-BR", portuguese}} {
		// ISSUE-270: the rules left the account tabs; they are exported with the server sections below.
		for _, tab := range []string{"account", "keys", "history", "relay", "reconciliation"} {
			save("admin/account-"+tab+locale.suffix, webassets.AccountTabURL(true, 1, tab), locale.handler, session)
			save("admin/operated-"+tab+locale.suffix, webassets.AccountTabURL(false, 1, tab), locale.handler, session)
		}
		// ISSUE-359: the Home page tab exists only on the own account.
		save("admin/account-home"+locale.suffix, webassets.AccountTabURL(true, 1, webassets.TabHome), locale.handler, session)
		for _, section := range adminweb.ServerSettingsSections {
			if section.ID == "enrichment" {
				continue // Already exported with the populated health fixtures above.
			}
			save("admin/settings-"+section.ID+locale.suffix, "/admin/settings/"+section.ID, locale.handler, session)
		}
	}

	// Export REVIEW and signed-in media on fictional data with stable event IDs in management links.
	for _, kind := range []string{"track", "album", "artist"} {
		save("admin/metadata-"+kind+"-pt-BR", "/alpha/manage/"+kind+"/1/descriptive", portuguese, session)
	}
	signedMedia, err := NewHandler(referenceStore{s}, Options{AutomaticNews: true, Languages: catalog, Sessions: s, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	portugueseMedia := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { r.AddCookie(languageCookie); signedMedia.ServeHTTP(w, r) })
	for _, kind := range []string{"track", "album", "artist"} {
		save("public/metadata-"+kind+"-pt-BR", "/alpha/"+kind+"/1", portugueseMedia, session)
	}

	// Favorites and listening menus use the same fixed clock as every HTML comparison.
	save("public/favorites-empty", "/alpha/favorites", live, nil)
	feedbackCatalog, err := feedbackview.FeedbackCatalog(db.WithProfile(t.Context(), 1), s)
	if err != nil {
		t.Fatal(err)
	}
	for _, track := range feedbackCatalog {
		if track.OccurrenceID == 1 || strings.Contains(fmt.Sprint(track.Metadata["track_name"]), "beyond the horizon") {
			f := db.RecordingFeedback{RecordingMBID: track.RecordingMBID, Score: 1, Created: 1714564800}
			if f.RecordingMBID == "" {
				f.RecordingMSID = track.RecordingMSID
			}
			if err := s.SetRecordingFeedback(db.WithProfile(t.Context(), 1), f, false); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := s.SetRecordingFeedback(db.WithProfile(t.Context(), 1), db.RecordingFeedback{RecordingMBID: "00000000-0000-4000-8000-000000000099", Score: 1, Created: 1714564801}, false); err != nil {
		t.Fatal(err)
	}
	save("public/listens-favorites", "/alpha/listens?period=all_time&tz=UTC", signedMedia, session)
	save("public/listens-favorites-pt-BR", "/alpha/listens?period=all_time&tz=UTC", portugueseMedia, session)
	save("public/home-favorites", "/alpha?period=all_time&tz=UTC", signedMedia, session)
	save("public/tracks-favorites", "/alpha/chart/top/tracks?period=all_time&tz=UTC", signedMedia, session)
	save("public/favorites", "/alpha/favorites", live, nil)
	save("public/favorites-pt-BR", "/alpha/favorites", localized, languageCookie)
	save("public/track-favorite", "/alpha/track/1", signedMedia, session)
	save("public/track-favorite-pt-BR", "/alpha/track/1", portugueseMedia, session)
	if err := s.Exec(`DELETE FROM recording_feedback WHERE profile_id=1`); err != nil {
		t.Fatal(err)
	}

	save("admin/listen", "/alpha/manage/track/1/listen?listen_at=1714564800&tz=UTC", admin, session)
	// ISSUE-261: export category independence, conservative undated evidence and a UTC cutoff window.
	if err := s.Exec(`DELETE FROM listens;
 INSERT INTO recordings(id) VALUES(900);
 INSERT INTO occurrences(id,recording_id,presented_title) VALUES(900,900,'A fictional standalone discovery with a deliberately long title');
 INSERT INTO occurrence_credits(occurrence_id,position,name,artist_id) VALUES(900,0,'Fictional Artist',1);
 INSERT INTO listens(profile_id,track_id,listened_at,duration_played) VALUES(1,900,1714564800,180);`); err != nil {
		t.Fatal(err)
	}
	save("public/rewind-no-album", "/alpha/rewind?year=2024&month=5&tz=UTC", live, nil)
	save("public/rewind-no-album-pt-BR", "/alpha/rewind?year=2024&month=5&tz=UTC", localized, languageCookie)
	if err := s.Exec(`INSERT INTO listens(profile_id,track_id,listened_at) VALUES(1,900,0)`); err != nil {
		t.Fatal(err)
	}
	save("public/rewind-zero-new", "/alpha/rewind?year=2024&month=5&tz=UTC", live, nil)
	if err := s.Exec(`DELETE FROM listens; INSERT INTO listens(profile_id,track_id,listened_at) VALUES(1,1,31535999),(1,900,31536000)`); err != nil {
		t.Fatal(err)
	}
	save("public/rewind-cutoff", "/alpha/rewind?year=1971&month=1&tz=Etc%2FGMT-14", live, nil)
	// ISSUE-087: export the real reconciliation handler with fictional volume and no network client.
	rootProfile, err := s.GetListeningProfileByID(t.Context(), 4)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetProfileRelay(t.Context(), rootProfile.ID, reconciliation.APIBase, "fictional-reconciliation-token"); err != nil {
		t.Fatal(err)
	}
	job := reconciliation.Job{Version: 1, Profile: rootProfile.ID, ID: "fictional-reconciliation", Account: "fictional-listenbrainz", Phase: "ready", Updated: now, Digest: ingest.Digest([]byte("fictional reconciliation"))}
	for i := range 1646 {
		client := "Spotify"
		if i > 0 && i < 187 || i >= 1626 {
			client = "Navidrome"
		}
		item := ingest.Item{Ordinal: i, ListenedAt: now.AddDate(0, 0, -i/245).Add(-time.Duration(i%245) * 4 * time.Minute), Snapshot: ingest.Snapshot{Artist: "Fictional reconciliation artist", Title: fmt.Sprintf("Fictional listen %04d", i), Client: client, SkipCacheImage: true, OwnerImport: true}}
		// Preserve raw declared service and sender in the synthetic real-handler reference.
		if client == "Spotify" {
			item.Snapshot.Client = "listenbrainz"
			item.Snapshot.MusicService = "spotify.com"
			item.Snapshot.SubmissionClient = "listenbrainz"
			if i%3 == 0 {
				item.Snapshot.MediaPlayer = "Spotify"
				item.Snapshot.SubmissionClient = "Pano Scrobbler"
			}
		} else {
			item.Snapshot.Client = "navidrome"
			item.Snapshot.SubmissionClient = "navidrome"
		}
		job.Entries = append(job.Entries, reconciliation.Entry{Item: item, Key: fmt.Sprintf("fixture-listen-%04d", i), Status: "new"})
	}
	initial := make([]ingest.Item, 187)
	for i := range initial {
		initial[i] = job.Entries[i].Item
	}
	if _, err := s.AdmitOccurrence(t.Context(), ingest.Batch{ProfileID: rootProfile.ID, Source: "file", Operation: "import", FileFormat: "listenbrainz", FileDigest: ingest.Digest([]byte("fictional previous import")), ReceivedAt: now, Items: initial}); err != nil {
		t.Fatal(err)
	}
	for range len(initial) + 10 {
		found, err := s.ResolveNextIngest(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if !found {
			break
		}
	}
	jobFile := filepath.Join(reconciliationRoot, "reconciliation", "4", "job.json")
	if err := reconciliation.WriteJSON(jobFile, job); err != nil {
		t.Fatal(err)
	}
	for _, locale := range []struct {
		suffix  string
		handler http.Handler
	}{{"", localizedAdmin}, {"-pt-BR", portuguese}} {
		for name, route := range map[string]string{"list": "/account/reconciliation", "page-30": "/account/reconciliation?page=30", "confirmation": "/account/reconciliation?confirm=1", "filtered": "/account/reconciliation?origin=Navidrome", "selected-page": "/account/reconciliation?select=page"} {
			save("admin/reconciliation-"+name+locale.suffix, route, locale.handler, session)
		}
	}

	// Render selected confirmation through its real no-script POST action with synthetic form tokens.
	selectedReference := func(handler http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			preview := httptest.NewRecorder()
			handler.ServeHTTP(preview, r)
			field := func(name string) string {
				m := regexp.MustCompile(`name="` + name + `" value="([^"]*)"`).FindStringSubmatch(preview.Body.String())
				if len(m) != 2 {
					t.Fatalf("missing %s", name)
				}
				return m[1]
			}
			form := url.Values{"csrf_token": {field("csrf_token")}, "submission_token": {field("submission_token")}, "profile_slug": {rootProfile.Slug}, "job": {job.ID}, "import-selected": {"1"}, "pick-187": {job.Entries[187].Key}, "pick-188": {job.Entries[188].Key}}
			post := httptest.NewRequest("POST", fmt.Sprintf("/admin/profile/%d/reconciliation/selection", rootProfile.ID), strings.NewReader(form.Encode()))
			post.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			for _, cookie := range r.Cookies() {
				post.AddCookie(cookie)
			}
			handler.ServeHTTP(w, post)
		})
	}
	save("admin/reconciliation-selected-confirmation", "/account/reconciliation", selectedReference(localizedAdmin), session)
	save("admin/reconciliation-selected-confirmation-pt-BR", "/account/reconciliation", selectedReference(portuguese), session)
	// Cover exclusion, waiting, failure and durable ingestion outcomes without contacting an API.
	uncertain := job
	uncertain.Entries = append([]reconciliation.Entry(nil), job.Entries...)
	uncertain.Entries[187].Receipt = "fictional-uncertain-receipt"
	if err := reconciliation.WriteJSON(jobFile, uncertain); err != nil {
		t.Fatal(err)
	}
	save("admin/reconciliation-ambiguous", "/account/reconciliation?mode=ambiguous", localizedAdmin, session)
	save("admin/reconciliation-ambiguous-pt-BR", "/account/reconciliation?mode=ambiguous", portuguese, session)
	if err := reconciliation.WriteJSON(jobFile, job); err != nil {
		t.Fatal(err)
	}
	excluded := map[string]bool{}
	for i := 187; i < 190; i++ {
		excluded[job.Entries[i].Key] = true
	}
	choiceFile := filepath.Join(reconciliationRoot, "reconciliation", "4", "excluded-"+ingest.Digest([]byte(job.Account))+".json")
	if err := reconciliation.WriteJSON(choiceFile, reconciliation.Choices{Version: 1, Keys: excluded}); err != nil {
		t.Fatal(err)
	}
	for _, locale := range []struct {
		suffix  string
		handler http.Handler
	}{{"", localizedAdmin}, {"-pt-BR", portuguese}} {
		save("admin/reconciliation-excluded"+locale.suffix, "/account/reconciliation?mode=excluded", locale.handler, session)
		save("admin/reconciliation-confirmation-excluded"+locale.suffix, "/account/reconciliation?confirm=1", locale.handler, session)
	}
	for _, phase := range []string{"waiting", "requesting", "failed"} {
		state := job
		state.Phase = phase
		if phase == "failed" {
			state.Error = "export_format"
		}
		state.Entries = nil
		if err := reconciliation.WriteJSON(jobFile, state); err != nil {
			t.Fatal(err)
		}
		save("admin/reconciliation-"+phase, "/account/reconciliation", localizedAdmin, session)
		save("admin/reconciliation-"+phase+"-pt-BR", "/account/reconciliation", portuguese, session)
	}
	if err := reconciliation.WriteJSON(jobFile, job); err != nil {
		t.Fatal(err)
	}

	// Exercise the production durable worker for a partial run, then the remaining whole snapshot.
	manager := reconciliation.Manager{Root: reconciliationRoot, Store: s, Now: func() time.Time { return now }}
	current, err := manager.Load(t.Context(), rootProfile.ID)
	if err != nil {
		t.Fatal(err)
	}
	var selected []string
	for _, entry := range current.Entries {
		if entry.Status == "new" && len(selected) < 50 {
			selected = append(selected, entry.Key)
		}
	}
	consent, selected, err := reconciliation.SelectedConfirmation(current, selected)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Queue(t.Context(), rootProfile.ID, current.ID, consent, selected); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Advance(t.Context(), rootProfile.ID); err != nil {
		t.Fatal(err)
	}
	for range 50 {
		if _, err := s.ResolveNextIngest(t.Context(), nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := manager.Advance(t.Context(), rootProfile.ID); err != nil {
		t.Fatal(err)
	}
	save("admin/reconciliation-partial-result", "/account/reconciliation", localizedAdmin, session)
	save("admin/reconciliation-partial-result-pt-BR", "/account/reconciliation", portuguese, session)
	current, err = manager.Load(t.Context(), rootProfile.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Queue(t.Context(), rootProfile.ID, current.ID, reconciliation.Confirmation(current), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Advance(t.Context(), rootProfile.ID); err != nil {
		t.Fatal(err)
	}
	for range 100 {
		if _, err := s.ResolveNextIngest(t.Context(), nil); err != nil {
			t.Fatal(err)
		}
	}
	save("admin/reconciliation-progress", "/account/reconciliation", localizedAdmin, session)
	save("admin/reconciliation-progress-pt-BR", "/account/reconciliation", portuguese, session)
	for range 20 {
		active, err := manager.Advance(t.Context(), rootProfile.ID)
		if err != nil {
			t.Fatal(err)
		}
		for range 250 {
			found, err := s.ResolveNextIngest(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			if !found {
				break
			}
		}
		if !active {
			break
		}
	}
	save("admin/reconciliation-result", "/account/reconciliation", localizedAdmin, session)
	save("admin/reconciliation-result-pt-BR", "/account/reconciliation", portuguese, session)
	if err := manager.Finish(t.Context(), rootProfile.ID, current.ID); err != nil {
		t.Fatal(err)
	}
	save("admin/reconciliation-finished", "/account/reconciliation", localizedAdmin, session)
	save("admin/reconciliation-finished-pt-BR", "/account/reconciliation", portuguese, session)

	// ISSUE-356: pin full and optional-field-free cards in both supported languages.
	memkv.Store.Set("now-playing:1", listening.NowPlayingEntry{TrackID: 1, StartedAt: now,
		Metadata: listening.SubmittedMetadata{TrackMeta: json.RawMessage(`{"release_name":"Shared Album","additional_info":{"duration":330}}`)}}, time.Hour)
	t.Cleanup(func() { memkv.Store.Delete("now-playing:1") })
	save("public/home-playing", "/alpha?period=all_time&tz=UTC", live, nil)
	save("public/home-playing-pt-BR", "/alpha?period=all_time&tz=UTC", localized, languageCookie)
	if err := s.Exec(`UPDATE tracks SET duration=0 WHERE id=2; UPDATE occurrences SET release_id=NULL WHERE legacy_track_id=2`); err != nil {
		t.Fatal(err)
	}
	memkv.Store.Set("now-playing:1", listening.NowPlayingEntry{TrackID: 2, StartedAt: now}, time.Hour)
	save("public/home-playing-minimal", "/alpha?period=all_time&tz=UTC", live, nil)
	save("public/home-playing-minimal-pt-BR", "/alpha?period=all_time&tz=UTC", localized, languageCookie)
	memkv.Store.Delete("now-playing:1")

	flagDigests := map[string]string{}
	if err := fs.WalkDir(files, "static", func(p string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if d.IsDir() {
			return nil
		}
		b, e := files.ReadFile(p)
		if e != nil {
			return e
		}
		snapshot, err := webassets.Current()
		if err != nil {
			return err
		}
		if asset, ok := snapshot.Asset(strings.TrimPrefix(p, "static/")); ok {
			b, err = io.ReadAll(asset.Reader())
			if err != nil {
				return err
			}
		}
		// Preserve byte-level verification of every flag and its license without storing two copies.
		if strings.HasPrefix(p, "static/flag-icons/") {
			flagDigests[strings.TrimPrefix(p, "static/")] = fmt.Sprintf("%x", sha256.Sum256(b))
			return nil
		}
		write("web-assets/"+strings.TrimPrefix(p, "static/"), b)
		if strings.HasPrefix(p, "static/public/") {
			write(strings.TrimPrefix(p, "static/"), b)
		}
		write("preview-assets/"+strings.TrimPrefix(p, "static/"), b)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	digests, err := json.MarshalIndent(flagDigests, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	write("flag-icons.sha256.json", digests)
	avatar, err := files.ReadFile("static/avatar.webp")
	if err != nil {
		t.Fatal(err)
	}
	write("image/preview-photo/128x128.webp", avatar)
	mux := http.NewServeMux()
	bindAssets(mux)
	for _, route := range []string{"/preview-assets/themes.css", "/preview-assets/themes.json", "/preview-assets/cover/0.svg", "/preview-assets/cover/1.svg", "/preview-assets/cover/2.svg", "/preview-assets/cover/3.svg", "/preview-assets/cover/4.svg"} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", route, nil))
		if w.Code != 200 {
			t.Fatal(route)
		}
		write(strings.TrimPrefix(route, "/"), w.Body.Bytes())
		if strings.HasSuffix(route, ".css") {
			write("web-assets/themes.css", w.Body.Bytes())
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
	data, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	write("routes.json", data)
}

// TestPageNavKind keeps public pages on dialogs and the preview on its feature dialog (ISSUE-122).
func TestPageNavKind(t *testing.T) {
	if (Page{Live: true}).Nav().Kind != "live" || (Page{}).Nav().Kind != "preview" {
		t.Fatal("unexpected nav kind")
	}
	nav := LivePage{Page: Page{Live: true, Profile: &Profile{Name: "Mara", Slug: "mara", Icon: "music"}}}.Nav()
	if nav.Profile == nil || nav.Profile.Name != "Mara" || nav.Profile.Icon != "music" {
		t.Fatalf("profile: %+v", nav.Profile)
	}
}
