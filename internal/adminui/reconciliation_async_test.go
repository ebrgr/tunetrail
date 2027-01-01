package adminui_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/adminui"
	"github.com/ebrgr/tunetrail/internal/adminweb"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/ebrgr/tunetrail/internal/reconciliation"
	"github.com/stretchr/testify/require"
)

type slowReconciliation087 struct {
	*sqlite.Sqlite
	entered, release chan struct{}
	once             sync.Once
}

// AdmitOccurrence models a slow local batch while the HTTP request must already have returned.
func (s *slowReconciliation087) AdmitOccurrence(ctx context.Context, b ingest.Batch) ([]ingest.Result, error) {
	s.once.Do(func() { close(s.entered) })
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.release:
	}
	return s.Sqlite.AdmitOccurrence(ctx, b)
}

// TestReconciliationBackgroundHTTP087 proves the POST does not wait for admission and browser cancellation cannot stop the durable job.
func TestReconciliationBackgroundHTTP087(t *testing.T) {
	ctx := t.Context()
	s, err := sqlite.NewInMemory()
	require.NoError(t, err)
	defer s.Close(ctx)
	_, err = s.SaveUser(ctx, db.SaveUserOpts{Username: "fictional-async", Password: "synthetic-password", Role: models.UserRoleAdmin})
	require.NoError(t, err)
	profiles, err := s.ListListeningProfiles(ctx)
	require.NoError(t, err)
	require.Len(t, profiles, 1)
	p := profiles[0]
	session, err := admin.Login(ctx, s, "fictional-async", "synthetic-password", false)
	require.NoError(t, err)
	root := t.TempDir()
	job := reconciliation.Job{Version: 1, Profile: p.ID, ID: "fictional-background", Account: "fictional", Phase: "ready", Updated: time.Now(), Digest: ingest.Digest([]byte("fictional-background")), Entries: []reconciliation.Entry{{Key: "fictional:1", Status: "new", Item: ingest.Item{ListenedAt: time.Unix(1700000000, 0), Snapshot: ingest.Snapshot{Artist: "Fictional artist", Title: "Fictional background song", OwnerImport: true}}}}}
	require.NoError(t, reconciliation.WriteJSON(filepath.Join(root, "reconciliation", "1", "job.json"), job))
	require.NoError(t, s.SetProfileRelay(ctx, p.ID, reconciliation.APIBase, "synthetic-placeholder"))
	store := &slowReconciliation087{Sqlite: s, entered: make(chan struct{}), release: make(chan struct{})}
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("import must not call remote API")
		w.WriteHeader(500)
	}))
	defer remote.Close()
	// Two channels prove that the POST raises the signal, not that the worker happened to look.
	pageWake, workerWake := make(chan struct{}, 1), make(chan struct{}, 1)
	h, err := adminui.New(store, adminui.Options{ImageCache: imagecache.New(t.TempDir()), ReconciliationWake: pageWake, DisableRateLimit: true, RequireSubmissionToken: true, ReconciliationRoot: root, ReconciliationClient: reconciliation.Client{Base: remote.URL}})
	require.NoError(t, err)
	cookie := &http.Cookie{Name: adminweb.SessionCookie, Value: session.ID.String()}
	get := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/account/reconciliation?confirm=1", nil)
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	preview := get()
	require.Equal(t, 200, preview.Code)
	value := func(name string) string {
		m := regexp.MustCompile(`name="` + name + `" value="([^"]*)"`).FindStringSubmatch(preview.Body.String())
		require.Len(t, m, 2)
		return m[1]
	}
	form := url.Values{"csrf_token": {value("csrf_token")}, "submission_token": {value("submission_token")}, "profile_slug": {p.Slug}, "job": {job.ID}, "consent": {value("consent")}}
	workerCtx, stop := context.WithCancel(ctx)
	m := reconciliation.Manager{Root: root, Store: store, Wake: workerWake}
	done := m.Run(workerCtx)
	defer func() {
		stop()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("background worker did not stop")
		}
	}()
	requestCtx, cancelBrowser := context.WithCancel(ctx)
	defer cancelBrowser()
	r := httptest.NewRequest("POST", "/admin/profile/1/reconciliation/import", strings.NewReader(form.Encode())).WithContext(requestCtx)
	r.AddCookie(cookie)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := make(chan *httptest.ResponseRecorder, 1)
	go func() { w := httptest.NewRecorder(); h.ServeHTTP(w, r); response <- w }()
	select {
	case w := <-response:
		require.Equal(t, 303, w.Code, w.Body.String())
	case <-time.After(2 * time.Second):
		t.Fatal("POST waited for the blocked admission worker")
	}
	select {
	case signal := <-pageWake:
		workerWake <- signal
	default:
		t.Fatal("the confirmed import did not wake the worker")
	}
	cancelBrowser()
	select {
	case <-store.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("background worker did not claim durable work")
	}
	close(store.release)
	require.Eventually(t, func() bool { j, e := m.Load(ctx, p.ID); return e == nil && j.Done == 1 }, 3*time.Second, 10*time.Millisecond)
	found, err := s.ResolveNextIngest(ctx, nil)
	require.NoError(t, err)
	require.True(t, found)
	require.Eventually(t, func() bool { j, e := m.Load(ctx, p.ID); return e == nil && j.Phase == "complete" && j.Imported == 1 }, 3*time.Second, 10*time.Millisecond)
	result := get()
	require.Equal(t, 200, result.Code)
	require.Empty(t, result.Header().Get("Refresh"))
	require.Contains(t, result.Body.String(), "Import completed: 1 listens")
	require.NotContains(t, result.Body.String(), "Received listens may still be awaiting")
}
