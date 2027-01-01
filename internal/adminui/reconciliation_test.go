package adminui_test

import (
	"archive/zip"
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/adminui"
	"github.com/ebrgr/tunetrail/internal/adminweb"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/ebrgr/tunetrail/internal/reconciliation"
	"github.com/stretchr/testify/require"
)

// TestReconciliationAccountJourney087 uses only httptest, an in-memory store and synthetic exports.
func TestReconciliationAccountJourney087(t *testing.T) {
	ctx := t.Context()
	s, err := sqlite.NewInMemory()
	require.NoError(t, err)
	defer s.Close(ctx)
	root, err := s.SaveUser(ctx, db.SaveUserOpts{Username: "fictional-root", Password: "synthetic-password", Role: models.UserRoleAdmin})
	require.NoError(t, err)
	owner, err := s.SaveUser(ctx, db.SaveUserOpts{Username: "fictional-owner", Password: "synthetic-password"})
	require.NoError(t, err)
	profiles, err := s.ListListeningProfiles(ctx)
	require.NoError(t, err)
	var rootP, ownerP models.ListeningProfile
	for _, p := range profiles {
		if p.UserID == root.ID {
			rootP = p
		}
		if p.UserID == owner.ID {
			ownerP = p
		}
	}
	require.Positive(t, rootP.ID)
	require.Positive(t, ownerP.ID)
	rootSession, err := admin.Login(ctx, s, "fictional-root", "synthetic-password", false)
	require.NoError(t, err)
	ownerSession, err := admin.Login(ctx, s, "fictional-owner", "synthetic-password", false)
	require.NoError(t, err)
	rootCookie := &http.Cookie{Name: adminweb.SessionCookie, Value: rootSession.ID.String()}
	ownerCookie := &http.Cookie{Name: adminweb.SessionCookie, Value: ownerSession.ID.String()}
	var zipData bytes.Buffer
	z := zip.NewWriter(&zipData)
	f, err := z.Create("listens/2024/01.jsonl")
	require.NoError(t, err)
	for i := range 61 {
		info := `{"music_service":"spotify.com","submission_client":"listenbrainz","spotify_id":"fictional-track"}`
		switch i % 5 {
		case 1:
			info = `{"media_player":"sPoTiFy","submission_client":"Pano Scrobbler"}`
		case 2:
			info = `{"music_service_name":"SPOTIFY","submission_client":"Web Scrobbler"}`
		case 3:
			info = `{"music_service":"SPOTIFY.COM","submission_client":"multi-scrobbler"}`
		case 4:
			info = `{"media_player":"Spotify","submission_client":"ListenBrainz Android"}`
		}
		_, err = fmt.Fprintf(f, "{\"listened_at\":%d,\"track_metadata\":{\"artist_name\":\"Fictional artist\",\"track_name\":\"Fictional song %d\",\"additional_info\":%s}}\n", 1700000000+i, i, info)
		require.NoError(t, err)
	}
	require.NoError(t, z.Close())
	remoteCalls := 0
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		remoteCalls++
		require.Equal(t, "Token synthetic-placeholder", r.Header.Get("Authorization"))
		require.Empty(t, r.URL.RawQuery)
		switch r.URL.Path {
		case "/validate-token":
			fmt.Fprint(w, `{"valid":true,"user_name":"fictional-lb"}`)
		case "/export/list":
			fmt.Fprint(w, `[]`)
		case "/export/":
			fmt.Fprint(w, `{"export_id":12,"status":"completed"}`)
		case "/export/12/download":
			w.Header().Set("Content-Type", "application/zip")
			_, err := w.Write(zipData.Bytes())
			require.NoError(t, err)
		default:
			t.Errorf("unexpected remote route %s", r.URL.Path)
			w.WriteHeader(500)
		}
	}))
	defer remote.Close()
	catalog, err := i18n.Load("../../langs")
	require.NoError(t, err)
	privateRoot := t.TempDir()
	// UTC matches what JSON reads back in any host time zone (ISSUE-322).
	now := time.Unix(1800000000, 0).UTC()
	h, err := adminui.New(s, adminui.Options{ImageCache: imagecache.New(t.TempDir()), Languages: catalog, DisableRateLimit: true, RequireSubmissionToken: true, ReconciliationRoot: privateRoot, ReconciliationClient: reconciliation.Client{Base: remote.URL}, Now: func() time.Time { return now }})
	require.NoError(t, err)
	request := func(method, path string, form url.Values, cookie *http.Cookie) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		if form != nil {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if cookie != nil {
			r.AddCookie(cookie)
		}
		r.AddCookie(&http.Cookie{Name: "tunetrail_language", Value: "pt-BR"})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		require.Contains(t, w.Header().Get("Cache-Control"), "no-store")
		return w
	}
	field := func(w *httptest.ResponseRecorder, name string) string {
		t.Helper()
		m := regexp.MustCompile(`name="` + name + `" value="([^"]*)"`).FindStringSubmatch(w.Body.String())
		require.Len(t, m, 2, w.Body.String())
		return m[1]
	}
	post := func(op, page string, values url.Values, cookie *http.Cookie) *httptest.ResponseRecorder {
		t.Helper()
		v := request("GET", page, nil, cookie)
		require.Equal(t, 200, v.Code, v.Body.String())
		values.Set("csrf_token", field(v, "csrf_token"))
		values.Set("submission_token", field(v, "submission_token"))
		values.Set("profile_slug", rootP.Slug)
		return request("POST", fmt.Sprintf("/admin/profile/%d/reconciliation/%s", rootP.ID, op), values, cookie)
	}
	page := request("GET", "/account/reconciliation", nil, rootCookie)
	require.Equal(t, 200, page.Code)
	require.Contains(t, page.Body.String(), "Conciliação Listenbrainz")
	require.Contains(t, page.Body.String(), "/account/relay?return=reconciliation")
	require.Zero(t, remoteCalls)
	// A user cannot inspect or mutate another account's reconciliation.
	denied := request("GET", fmt.Sprintf("/admin/profile/%d/reconciliation", rootP.ID), nil, ownerCookie)
	require.Equal(t, 403, denied.Code)
	denied = request("POST", fmt.Sprintf("/admin/profile/%d/reconciliation/start", rootP.ID), url.Values{}, ownerCookie)
	require.Equal(t, 403, denied.Code)
	require.Zero(t, remoteCalls)
	// The normal relay save retains its enabled behavior and returns to the requested tab.
	relay := request("GET", "/account/relay?return=reconciliation", nil, rootCookie)
	saved := request("POST", fmt.Sprintf("/admin/profile/%d/relay/save", rootP.ID), url.Values{"csrf_token": {field(relay, "csrf_token")}, "submission_token": {field(relay, "submission_token")}, "profile_slug": {rootP.Slug}, "url": {reconciliation.APIBase}, "token": {"synthetic-placeholder"}, "reconcile_return": {"1"}}, rootCookie)
	require.Equal(t, 303, saved.Code, saved.Body.String())
	require.Equal(t, "/account/reconciliation", saved.Header().Get("Location"))
	require.Zero(t, remoteCalls)
	missingCSRF := request("POST", fmt.Sprintf("/admin/profile/%d/reconciliation/start", rootP.ID), url.Values{"profile_slug": {rootP.Slug}}, rootCookie)
	require.Equal(t, 403, missingCSRF.Code)
	started := post("start", "/account/reconciliation", url.Values{}, rootCookie)
	require.Equal(t, 303, started.Code, started.Body.String())
	page = request("GET", "/account/reconciliation?page=2", nil, rootCookie)
	require.Equal(t, 200, page.Code, page.Body.String())
	require.Contains(t, page.Body.String(), "61 resultados")
	require.Contains(t, page.Body.String(), "Página 2 / 2")
	require.NotContains(t, page.Body.String(), "synthetic-placeholder")
	// Pagination, filters and confirmation each renew the local review timestamp, with no network.
	beforeCalls := remoteCalls
	for _, route := range []string{"/account/reconciliation?page=2", "/account/reconciliation?origin=SPOTIFY.COM", "/account/reconciliation?confirm=1"} {
		now = now.Add(31 * time.Minute)
		reviewed := request("GET", route, nil, rootCookie)
		require.Equal(t, 200, reviewed.Code, reviewed.Body.String())
		var saved reconciliation.Job
		require.NoError(t, reconciliation.ReadJSON(filepath.Join(privateRoot, "reconciliation", fmt.Sprint(rootP.ID), "job.json"), &saved))
		require.Equal(t, now, saved.Updated)
	}
	require.Equal(t, beforeCalls, remoteCalls)
	require.Contains(t, page.Body.String(), "Spotify · via listenbrainz")
	require.Contains(t, page.Body.String(), "Spotify · via Pano Scrobbler")
	require.Equal(t, 1, strings.Count(page.Body.String(), `<option value="Spotify"`))
	// Excluding one visible row persists when the next page/filter is loaded.
	picks := regexp.MustCompile(`name="pick-\d+" value="([^"]+)"`).FindStringSubmatch(page.Body.String())
	require.Len(t, picks, 2)
	excluded := post("selection", "/account/reconciliation?page=2", url.Values{"job": {field(page, "job")}, "exclude": {picks[1]}}, rootCookie)
	require.Equal(t, 303, excluded.Code, excluded.Body.String())

	manager := reconciliation.Manager{Root: privateRoot, Store: s, Now: func() time.Time { return now }}
	// Select-all is a GET-rendered checkbox state, scoped to this page and reset on pagination.
	checked := request("GET", "/account/reconciliation?page=2&select=page", nil, rootCookie)
	require.Equal(t, 200, checked.Code)
	require.Equal(t, 10, len(regexp.MustCompile(`name="pick-[^"]+"[^>]+checked`).FindAllString(checked.Body.String(), -1)))
	pickRows := regexp.MustCompile(`name="pick-\d+" value="([^"]+)"`).FindAllStringSubmatch(checked.Body.String(), -1)
	require.Len(t, pickRows, 10)
	chosen := url.Values{"job": {field(checked, "job")}, "import-selected": {"1"}, "pick-0": {pickRows[0][1]}, "pick-1": {pickRows[1][1]}}
	confirmation := post("selection", "/account/reconciliation?page=2", chosen, rootCookie)
	require.Equal(t, 200, confirmation.Code, confirmation.Body.String())
	require.Contains(t, confirmation.Body.String(), "Importar selecionadas (2)")
	chosen.Set("csrf_token", field(confirmation, "csrf_token"))
	chosen.Set("submission_token", field(confirmation, "submission_token"))
	chosen.Set("profile_slug", rootP.Slug)
	chosen.Set("consent", field(confirmation, "consent"))
	beforeCalls = remoteCalls
	imported := request("POST", fmt.Sprintf("/admin/profile/%d/reconciliation/import", rootP.ID), chosen, rootCookie)
	require.Equal(t, 303, imported.Code, imported.Body.String())
	require.Equal(t, beforeCalls, remoteCalls, "confirming import uses no remote API")
	running := request("GET", "/account/reconciliation", nil, rootCookie)
	require.Equal(t, "2; url=/account/reconciliation", running.Header().Get("Refresh"))
	require.Contains(t, running.Body.String(), "Importação em segundo plano")
	_, err = manager.Advance(ctx, rootP.ID)
	require.NoError(t, err)
	for range 2 {
		found, e := s.ResolveNextIngest(ctx, nil)
		require.NoError(t, e)
		require.True(t, found)
	}
	_, err = manager.Advance(ctx, rootP.ID)
	require.NoError(t, err)
	partial := request("GET", "/account/reconciliation", nil, rootCookie)
	require.Empty(t, partial.Header().Get("Refresh"))
	require.Contains(t, partial.Body.String(), "Importação concluída: 2 escutas")
	require.Contains(t, partial.Body.String(), "Para importar (58)")
	require.NotContains(t, partial.Body.String(), "Escutas recebidas ainda podem")
	// Imported rows cannot be candidates or ambiguous/pending rows in the same consultation.
	for _, route := range []string{"/account/reconciliation", "/account/reconciliation?mode=ambiguous", "/account/reconciliation?mode=excluded"} {
		page := request("GET", route, nil, rootCookie)
		require.NotContains(t, page.Body.String(), "Fictional song 9")
		require.NotContains(t, page.Body.String(), "Fictional song 8")
	}
	confirmation = request("GET", "/account/reconciliation?origin=NoSuchClient&confirm=1", nil, rootCookie)
	require.Equal(t, 200, confirmation.Code)
	require.Contains(t, confirmation.Body.String(), "Importar todos (58)")
	imported = post("import", "/account/reconciliation?confirm=1", url.Values{"job": {field(confirmation, "job")}, "consent": {field(confirmation, "consent")}}, rootCookie)
	require.Equal(t, 303, imported.Code, imported.Body.String())
	_, err = manager.Advance(ctx, rootP.ID)
	require.NoError(t, err)
	for range 58 {
		found, e := s.ResolveNextIngest(ctx, nil)
		require.NoError(t, e)
		require.True(t, found)
	}
	_, err = manager.Advance(ctx, rootP.ID)
	require.NoError(t, err)
	result := request("GET", "/account/reconciliation", nil, rootCookie)
	require.Contains(t, result.Body.String(), "Importação concluída: 58 escutas")
	require.Contains(t, result.Body.String(), "Finalizar importação")
	require.Contains(t, result.Body.String(), "Ler novamente do ListenBrainz")
	require.NotContains(t, result.Body.String(), "Escutas recebidas ainda podem")
	require.Empty(t, result.Header().Get("Refresh"))
	finished := post("finish", "/account/reconciliation", url.Values{"job": {field(result, "job")}}, rootCookie)
	require.Equal(t, 303, finished.Code, finished.Body.String())
	initial := request("GET", "/account/reconciliation", nil, rootCookie)
	require.NotContains(t, initial.Body.String(), "Importação concluída:")
	require.Contains(t, initial.Body.String(), "Consultar ListenBrainz")
	fresh := post("fresh", "/account/reconciliation", url.Values{}, rootCookie)
	require.Equal(t, 303, fresh.Code, fresh.Body.String())
	reread := request("GET", "/account/reconciliation", nil, rootCookie)
	require.Contains(t, reread.Body.String(), "Para importar (0)")
	require.Contains(t, reread.Body.String(), "Não importar (1)")
	require.NotContains(t, reread.Body.String(), "Fictional song 9")
	require.NotContains(t, reread.Body.String(), "Fictional song 8")

	// Cancellation is offered and authorized for both stalled preparation phases.

	job, err := manager.Load(ctx, rootP.ID)
	require.NoError(t, err)
	for _, phase := range []string{"waiting", "requesting"} {
		job.Phase = phase
		require.NoError(t, reconciliation.WriteJSON(filepath.Join(privateRoot, "reconciliation", fmt.Sprint(rootP.ID), "job.json"), job))
		waiting := request("GET", "/account/reconciliation", nil, rootCookie)
		require.Contains(t, waiting.Body.String(), "Cancelar esta consulta")
		beforeCalls = remoteCalls
		cancel := post("cancel", "/account/reconciliation", url.Values{"job": {job.ID}}, rootCookie)
		require.Equal(t, 303, cancel.Code, cancel.Body.String())
		require.Equal(t, beforeCalls, remoteCalls)
		failed := request("GET", "/account/reconciliation", nil, rootCookie)
		require.Contains(t, failed.Body.String(), "Consulta cancelada localmente")
		require.Contains(t, failed.Body.String(), `reconciliation/fresh`)
	}
	// The operated context shares the tab but resolves its target independently of the session owner.
	operated := request("GET", fmt.Sprintf("/admin/profile/%d/reconciliation", ownerP.ID), nil, rootCookie)
	require.Equal(t, 200, operated.Code)
	require.Contains(t, operated.Body.String(), "fictional-owner")
	require.NotContains(t, result.Body.String(), "Token synthetic-placeholder")
}
