package engine

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"

	"github.com/ebrgr/tunetrail/internal/enrichment"
	"github.com/stretchr/testify/require"
)

// absenceEngineSource stands in for a running enrichment provider in the engine tests.
type absenceEngineSource struct {
	instance string
}

func (p absenceEngineSource) Lookup(context.Context, enrichment.Request) enrichment.Result {
	return enrichment.Result{Status: enrichment.Absent}
}

func (p absenceEngineSource) Instance() string { return p.instance }

// TestAbsenceHealthPageListsAndReconsults exercises the real routes with production descriptors:
// the listing is profile-scoped, the reconsult action uses the session CSRF, and both languages
// render the section.
func TestAbsenceHealthPageListsAndReconsults(t *testing.T) {
	a := newProfileTestApp(t)
	registry := enrichment.NewRegistry()
	require.NoError(t, registry.Register(enrichment.SubsonicDescriptor, absenceEngineSource{"subsonic-instance"}))
	require.NoError(t, registry.Register(enrichment.MusicBrainzDescriptor, absenceEngineSource{"musicbrainz-instance"}))
	require.NoError(t, a.store.ConfigureEnrichmentProviders(t.Context(), registry))

	seedAbsenceEngineTrack := func(profile, occurrence int32, title string, withValue bool) {
		require.NoError(t, a.store.Exec(`INSERT INTO recordings(id) VALUES(?)`, occurrence))
		require.NoError(t, a.store.Exec(`INSERT INTO occurrences(id,recording_id,presented_title) VALUES(?,?,?)`, occurrence, occurrence, title))
		require.NoError(t, a.store.Exec(`INSERT INTO artists(id) VALUES(?)`, occurrence+100))
		require.NoError(t, a.store.Exec(`INSERT INTO artist_aliases VALUES(?1,?2,'fixture',1)`, occurrence+100, title+" artist"))
		require.NoError(t, a.store.Exec(`INSERT INTO occurrence_credits(occurrence_id,position,name,artist_id) VALUES(?1,0,?2,?3)`, occurrence, title+" artist", occurrence+100))
		require.NoError(t, a.store.Exec(`INSERT INTO listens(profile_id,track_id,listened_at,event_id,origin)
			VALUES(?1,?2,1700000000+?2,'event:'||?2,'listenbrainz_api')`, profile, occurrence))
		require.NoError(t, a.store.Exec(`INSERT INTO metadata_sources(source,instance) VALUES('navidrome-subsonic','subsonic-instance') ON CONFLICT(source,instance) DO NOTHING`))
		require.NoError(t, a.store.Exec(`INSERT INTO metadata_sources(source,instance) VALUES('musicbrainz-search','musicbrainz-instance') ON CONFLICT(source,instance) DO NOTHING`))
		require.NoError(t, a.store.Exec(`INSERT INTO enrichment_absences(profile_id,source_id,occurrence_id,partial)
			SELECT ?1,id,?2,0 FROM metadata_sources WHERE source='navidrome-subsonic' AND instance='subsonic-instance'`, profile, occurrence))
		require.NoError(t, a.store.Exec(`INSERT INTO enrichment_absences(profile_id,source_id,occurrence_id,partial)
			SELECT ?1,id,?2,0 FROM metadata_sources WHERE source='musicbrainz-search' AND instance='musicbrainz-instance'`, profile, occurrence))
		if withValue {
			require.NoError(t, a.store.Exec(`INSERT INTO descriptive_metadata(profile_id,occurrence_id,source_id,kind,value,observed_at)
				SELECT ?1,?2,id,'genre','Rock','2026-01-01T00:00:00Z' FROM metadata_sources WHERE source='musicbrainz-search' AND instance='musicbrainz-instance'`, profile, occurrence))
		}
	}
	seedAbsenceEngineTrack(1, 101, "Engine one", false)
	seedAbsenceEngineTrack(1, 102, "Engine valued", true)
	seedAbsenceEngineTrack(2, 201, "Engine two", false)
	// One accepted receipt links the profile-1 track so the reconsult can queue it.
	// Current receipts carry no writer mode, resolver variant or delivery policy.
	require.NoError(t, a.store.Exec(`INSERT INTO integrations(id,profile_id,source_type,created_at) VALUES('engine:source',1,'listenbrainz',0)`))
	require.NoError(t, a.store.Exec(`INSERT INTO ingest_events(receipt_id,profile_id,source_instance_id,schema_version,
		source_type,adapter_version,batch_id,item_ordinal,operation,received_at,time_precision,time_semantics,original_snapshot,
		snapshot_digest,digest_version,state,event_id,duplicate_decision,stored_reason_codes,stored_rule_version,stored_evidence,resolved_at,
		identity_status,occurrence_id,recording_id)
		SELECT 'engine:101',1,'engine:source',1,'listenbrainz','1','fixture',0,'single',1700000000,
		'second','start',json_object('title','Engine one'),'fixture','1','accepted',event_id,'different',
		json_array('fixture'),'fixture-rule','{}',1700000001,'resolved',track_id,recording_id
		FROM listens l JOIN occurrences o ON o.id=l.track_id WHERE l.profile_id=1 AND l.track_id=101`))

	ownerSession, err := a.store.SaveSession(t.Context(), 2, time.Now().Add(time.Hour), false)
	require.NoError(t, err)
	require.NoError(t, a.store.Exec(`UPDATE users SET status='active',password=(SELECT password FROM users WHERE id=1) WHERE id=2`))
	owner := *a
	owner.cookie = ownerSession.ID.String()

	const health = "/admin/health"
	rootPage := a.request(http.MethodGet, health+"?profile=1", "", "", true)
	require.Equal(t, http.StatusOK, rootPage.Code, rootPage.Body.String())
	body := rootPage.Body.String()
	require.Contains(t, body, "No identity or metadata answers: 1")
	require.Contains(t, body, "Engine one")
	require.Contains(t, body, "has none")
	require.Contains(t, body, "MusicBrainz:")
	require.Contains(t, body, "Engine valued", "a recorded value moves the item into partial coverage")
	require.Contains(t, body, "Found in part (1)")
	require.NotContains(t, body, "Engine two", "another profile's items stay out")
	require.Contains(t, body, `name="absence-track-101"`)

	ownerPage := owner.request(http.MethodGet, health+"?profile=2", "", "", true)
	require.Equal(t, http.StatusOK, ownerPage.Code)
	require.Contains(t, ownerPage.Body.String(), "Engine two")
	require.NotContains(t, ownerPage.Body.String(), "Engine one")

	// The same section renders in Portuguese with the same structure.
	ptRequest := func(path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.AddCookie(&http.Cookie{Name: "tunetrail_language", Value: "pt-BR"})
		r.AddCookie(&http.Cookie{Name: "tunetrail_session", Value: a.cookie})
		w := httptest.NewRecorder()
		a.router.ServeHTTP(w, r)
		return w
	}
	ptPage := ptRequest(health + "?profile=1")
	require.Equal(t, http.StatusOK, ptPage.Code)
	require.Contains(t, ptPage.Body.String(), "Respostas sem identificação ou metadados: 1")
	require.Contains(t, ptPage.Body.String(), "não tem")
	require.Contains(t, ptPage.Body.String(), "Encontrados em parte (1)")
	require.Contains(t, ptPage.Body.String(), "Reconsultar selecionados")

	csrf := regexp.MustCompile(`name="csrf_token" value="([^"]+)"`)
	token := csrf.FindStringSubmatch(body)
	require.Len(t, token, 2)
	form := url.Values{"csrf_token": {token[1]}, "absence-track-101": {"1"}, "absence-track-102": {"1"}}
	r := httptest.NewRequest(http.MethodPost, "/admin/health/reconsult?profile=1", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.AddCookie(&http.Cookie{Name: "tunetrail_session", Value: a.cookie})
	w := httptest.NewRecorder()
	a.router.ServeHTTP(w, r)
	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
	count, err := a.store.Count(`SELECT count(*) FROM enrichment_absences WHERE profile_id=1 AND occurrence_id IN (101,102)`)
	require.NoError(t, err)
	require.Equal(t, 0, count, "the chosen marks are gone")
	jobs, err := a.store.Count(`SELECT count(*) FROM enrichment_jobs WHERE receipt_id='engine:101' AND state='pending'`)
	require.NoError(t, err)
	require.Equal(t, 1, jobs, "one listen of the chosen entity is queued")

	// A cross-profile reconsult is refused and touches nothing.
	form = url.Values{"csrf_token": {token[1]}, "absence-track-201": {"1"}}
	r = httptest.NewRequest(http.MethodPost, "/admin/health/reconsult?profile=1", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.AddCookie(&http.Cookie{Name: "tunetrail_session", Value: a.cookie})
	w = httptest.NewRecorder()
	a.router.ServeHTTP(w, r)
	require.Equal(t, http.StatusSeeOther, w.Code)
	other, err := a.store.Count(`SELECT count(*) FROM enrichment_absences WHERE profile_id=2 AND occurrence_id=201`)
	require.NoError(t, err)
	require.Equal(t, 2, other, "profile 2 marks stay intact")

	// The batch limit rejects oversized submissions before any change.
	oversized := url.Values{"csrf_token": {token[1]}}
	for i := 1; i <= 26; i++ {
		oversized.Set(fmt.Sprintf("absence-track-%d", i), "1")
	}
	r = httptest.NewRequest(http.MethodPost, "/admin/health/reconsult?profile=1", strings.NewReader(oversized.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.AddCookie(&http.Cookie{Name: "tunetrail_session", Value: a.cookie})
	w = httptest.NewRecorder()
	a.router.ServeHTTP(w, r)
	require.Equal(t, http.StatusBadRequest, w.Code)
}

// TestMetadataReview265Authorization exercises the real GET/POST fallback without JavaScript.
func TestMetadataReview265Authorization(t *testing.T) {
	a := newProfileTestApp(t)
	require.NoError(t, a.store.Exec(`INSERT INTO recordings(id) VALUES(701),(702);
 INSERT INTO occurrences(id,recording_id,presented_title) VALUES(701,701,'Fictional North'),(702,702,'Fictional South');
 INSERT INTO listens(profile_id,track_id,listened_at,event_id) VALUES(1,701,1700000000,'review-one'),(2,702,1700000000,'review-two');
 UPDATE users SET status='active',password=(SELECT password FROM users WHERE id=1) WHERE id=2`))
	// A collaboration still exposes each artist label only once.
	for i := 0; i < 10; i++ {
		require.NoError(t, a.store.Exec(`INSERT INTO artists(id) VALUES(?)`, 800+i))
		require.NoError(t, a.store.Exec(`INSERT INTO artist_aliases VALUES(?,?,'fixture',1)`, 800+i, fmt.Sprintf("Fictional Guest %d", i)))
		require.NoError(t, a.store.Exec(`INSERT INTO occurrence_credits(occurrence_id,position,name,artist_id) VALUES(702,?,?,?)`, i, fmt.Sprintf("Fictional Guest %d", i), 800+i))
	}
	session, err := a.store.SaveSession(t.Context(), 2, time.Now().Add(time.Hour), false)
	require.NoError(t, err)
	owner := *a
	owner.cookie = session.ID.String()
	path := "/admin/health?profile=2&metadata_review=track:702"
	page := owner.request(http.MethodGet, path, "", "", true)
	require.Equal(t, 200, page.Code, page.Body.String())
	require.Contains(t, page.Body.String(), `id="metadata-review-title">Fictional South`)
	require.Contains(t, page.Body.String(), `name="track:702:first_recording_date"`)
	require.Contains(t, page.Body.String(), `name="artist:800:genre"`)
	require.NotContains(t, page.Body.String(), "Fictional North")
	csrf := regexp.MustCompile(`name="csrf_token" value="([^"]+)"`).FindStringSubmatch(page.Body.String())
	require.Len(t, csrf, 2)
	post := func(values url.Values) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/admin/health/metadata?profile=2", strings.NewReader(values.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(&http.Cookie{Name: "tunetrail_session", Value: owner.cookie})
		w := httptest.NewRecorder()
		a.router.ServeHTTP(w, r)
		return w
	}
	values := url.Values{"csrf_token": {csrf[1]}, "item": {"track:702"}, "artist:800:genre": {"Fictional Ambient"}, "track:702:first_recording_date": {"2004"}}
	for _, field := range regexp.MustCompile(`(?:textarea name|input type="hidden" name)="([^"]+)"`).FindAllStringSubmatch(page.Body.String(), -1) {
		if strings.Contains(field[1], ":") {
			if _, exists := values[field[1]]; !exists {
				values.Set(field[1], "")
			}
		}
	}
	require.Less(t, len(values), 32)
	require.Equal(t, 303, post(values).Code)
	page = owner.request(http.MethodGet, path, "", "", true)
	require.Contains(t, page.Body.String(), "Fictional Ambient")
	require.Contains(t, page.Body.String(), `value="2004"`)
	foreign := owner.request(http.MethodGet, "/admin/health?profile=2&metadata_review=track:701", "", "", true)
	require.Equal(t, 404, foreign.Code)
	forbidden := owner.request(http.MethodGet, "/admin/health?profile=1&metadata_review=track:701", "", "", true)
	require.Contains(t, []int{403, 404}, forbidden.Code)
	values.Set("item", "track:701")
	require.Equal(t, 404, post(values).Code)
	values.Set("item", "track:702")
	values.Set("track:701:tag", "Foreign")
	require.Equal(t, 404, post(values).Code)
	values.Del("track:701:tag")
	values.Del("csrf_token")
	require.Equal(t, 403, post(values).Code)
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.AddCookie(&http.Cookie{Name: "tunetrail_session", Value: owner.cookie})
	r.AddCookie(&http.Cookie{Name: "tunetrail_language", Value: "pt-BR"})
	w := httptest.NewRecorder()
	a.router.ServeHTTP(w, r)
	require.Equal(t, 200, w.Code)
	require.Contains(t, w.Body.String(), `id="metadata-review-title">Fictional South`)
	require.Contains(t, w.Body.String(), ">Salvar</button>")
	require.Contains(t, w.Body.String(), "Separe por vírgula")
	require.NotContains(t, strings.SplitN(strings.SplitN(w.Body.String(), `<form class="metadata-review-form"`, 2)[1], `</form>`, 2)[0], "<textarea")
}

// metadataReviewForm265 submits the actual fallback HTML, including its original-value markers.
func metadataReviewForm265(t *testing.T, body string) url.Values {
	t.Helper()
	form := strings.SplitN(strings.SplitN(body, `<form class="metadata-review-form"`, 2)[1], `</form>`, 2)[0]
	values := url.Values{}
	for _, match := range regexp.MustCompile(`<input [^>]*name="([^"]+)"[^>]*value="([^"]*)"`).FindAllStringSubmatch(form, -1) {
		values.Set(match[1], html.UnescapeString(match[2]))
	}
	for _, match := range regexp.MustCompile(`(?s)<textarea name="([^"]+)"[^>]*>(.*?)</textarea>`).FindAllStringSubmatch(form, -1) {
		values.Set(match[1], html.UnescapeString(match[2]))
	}
	return values
}

// TestReview265SavesOnlyEditedFields proves that prefills never silently become manual overrides.
func TestReview265SavesOnlyEditedFields(t *testing.T) {
	a := newProfileTestApp(t)
	require.NoError(t, a.store.Exec(`INSERT INTO recordings(id) VALUES(711);
 INSERT INTO occurrences(id,recording_id,presented_title) VALUES(711,711,'Fictional Sunset');
 INSERT INTO artists(id) VALUES(711);
 INSERT INTO artist_aliases VALUES(711,'Fictional Ensemble','fixture',1);
 INSERT INTO occurrence_credits(occurrence_id,position,name,artist_id) VALUES(711,0,'Fictional Ensemble',711);
 INSERT INTO listens(profile_id,track_id,listened_at,event_id) VALUES(1,711,1700000000,'review-prefill');
 INSERT INTO metadata_sources(id,source,instance) VALUES(711,'navidrome-subsonic','fixture'),(712,'musicbrainz-search','fixture'),(713,'manual','local');
 INSERT INTO descriptive_metadata(profile_id,artist_id,source_id,kind,value,observed_at) VALUES
 (1,711,711,'genre','Rock','2026'),(1,711,712,'genre','MPB','2026'),
 (1,711,712,'tag','Mood','2026'),(1,711,713,'tag','Personal','2026');
 INSERT INTO descriptive_metadata(profile_id,occurrence_id,source_id,kind,value,observed_at) VALUES(1,711,711,'recording_year','2004','2026');
 INSERT INTO metadata_values(profile_id,artist_id,event_id,kind,value,instance,source,observed_at)
 VALUES(1,711,'review-prefill','tag','Personal','local','manual','2026');`))
	path := "/admin/health?profile=1&metadata_review=track:711"
	get := func() url.Values {
		page := a.request(http.MethodGet, path, "", "", true)
		require.Equal(t, 200, page.Code)
		return metadataReviewForm265(t, page.Body.String())
	}
	post := func(values url.Values) int {
		r := httptest.NewRequest(http.MethodPost, "/admin/health/metadata?profile=1", strings.NewReader(values.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(&http.Cookie{Name: "tunetrail_session", Value: a.cookie})
		w := httptest.NewRecorder()
		a.router.ServeHTTP(w, r)
		return w.Code
	}
	manualCount := func() int {
		count, err := a.store.Count(`SELECT count(*) FROM descriptive_metadata d JOIN metadata_sources s ON s.id=d.source_id WHERE d.profile_id=1 AND s.source='manual'`)
		require.NoError(t, err)
		return count
	}
	values := get()
	require.Equal(t, "Rock", values.Get("artist:711:genre"))
	require.Equal(t, "Personal", values.Get("artist:711:tag"))
	require.Equal(t, "2004", values.Get("track:711:first_recording_date"))
	require.Equal(t, 303, post(values))
	require.Equal(t, 1, manualCount(), "saving an untouched prefill must not copy automatic metadata")
	require.NoError(t, a.store.Exec(`UPDATE descriptive_metadata SET value='Remote Rock' WHERE source_id=711 AND kind='genre'`))
	require.Equal(t, 303, post(values))
	require.Equal(t, 1, manualCount(), "a provider update after GET is not a user edit")
	values = get()
	values.Set("artist:711:genre", " User Jazz ; MPB,user jazz,, ;mpb ")
	require.Equal(t, 303, post(values))
	require.Equal(t, 3, manualCount())
	values = get()
	require.Equal(t, "User Jazz, MPB", values.Get("artist:711:genre"))
	values.Set("artist:711:tag", "")
	require.Equal(t, 303, post(values))
	require.Equal(t, 2, manualCount())
	require.Equal(t, "Mood", get().Get("artist:711:tag"))
	values = get()
	values.Set("track:999:genre", "Foreign")
	values.Set("original:track:999:genre", db.MetadataReviewFingerprint("genre", "Foreign"))
	require.Equal(t, 404, post(values))
}
