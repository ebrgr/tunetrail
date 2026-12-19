package adminui_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"sort"
	"testing"
	"time"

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

// TestReconciliationList20000 measures the real authenticated GET using synthetic durable state and SQLite.
func TestReconciliationList20000(t *testing.T) {
	ctx := t.Context()
	s, err := sqlite.NewInMemory()
	require.NoError(t, err)
	defer s.Close(ctx)
	_, err = s.SaveUser(ctx, db.SaveUserOpts{Username: "fictional-volume", Password: "synthetic-password", Role: models.UserRoleAdmin})
	require.NoError(t, err)
	profiles, err := s.ListListeningProfiles(ctx)
	require.NoError(t, err)
	require.Len(t, profiles, 1)
	p := profiles[0]
	session, err := admin.Login(ctx, s, "fictional-volume", "synthetic-password", false)
	require.NoError(t, err)
	root := t.TempDir()
	now := time.Unix(1800000000, 0)
	job := reconciliation.Job{Version: 1, Profile: p.ID, ID: "fictional-volume", Account: "fictional-volume", Phase: "ready", Updated: now, Digest: ingest.Digest([]byte("fictional-volume"))}
	for n := range 20000 {
		info := ingest.Snapshot{Artist: "Fictional volume artist", Title: fmt.Sprintf("Fictional track %d", n), Client: "listenbrainz", SubmissionClient: "listenbrainz", MusicService: "spotify.com"}
		job.Entries = append(job.Entries, reconciliation.Entry{Key: fmt.Sprintf("fictional:%d", n), Item: ingest.Item{Ordinal: n, Snapshot: info, ListenedAt: time.Unix(1700000000+int64(n)*240, 0)}})
	}
	// A local backlog of 2,000 matching receipts exercises indexed DB lookups as well as empty ranges.
	for start := 0; start < 2000; start += 200 {
		items := make([]ingest.Item, 200)
		for i := range items {
			items[i] = job.Entries[start+i].Item
		}
		_, err = s.AdmitOccurrence(ctx, ingest.Batch{ProfileID: p.ID, Source: "file", Operation: "import", ReceivedAt: now, FileFormat: "listenbrainz", FileDigest: job.Digest, Items: items})
		require.NoError(t, err)
	}
	require.NoError(t, reconciliation.WriteJSON(filepath.Join(root, "reconciliation", fmt.Sprint(p.ID), "job.json"), job))
	require.NoError(t, s.SetProfileRelay(ctx, p.ID, reconciliation.APIBase, "synthetic-placeholder"))
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("GET must not contact remote API")
		w.WriteHeader(500)
	}))
	defer remote.Close()
	h, err := adminui.New(s, adminui.Options{DisableRateLimit: true, ReconciliationRoot: root, ReconciliationClient: reconciliation.Client{Base: remote.URL}, Now: func() time.Time { return now }})
	require.NoError(t, err)
	var durations []time.Duration
	var allocated []uint64
	for i := range 5 {
		now = now.Add(time.Minute)
		r := httptest.NewRequest("GET", "/account/reconciliation?page=201&origin=sPoTiFy.CoM", nil)
		r.AddCookie(&http.Cookie{Name: adminweb.SessionCookie, Value: session.ID.String()})
		w := httptest.NewRecorder()
		runtime.GC()
		var a, b runtime.MemStats
		runtime.ReadMemStats(&a)
		start := time.Now()
		h.ServeHTTP(w, r)
		elapsed := time.Since(start)
		runtime.ReadMemStats(&b)
		require.Equal(t, 200, w.Code, w.Body.String())
		require.Contains(t, w.Body.String(), "Spotify")
		require.Contains(t, w.Body.String(), "Page 201 / 360")
		require.NotContains(t, w.Body.String(), "synthetic-placeholder")
		durations = append(durations, elapsed)
		allocated = append(allocated, b.TotalAlloc-a.TotalAlloc)
		t.Logf("GET 20,000 entries (2,000 local receipts), run %d: %s; allocated %.2f MiB; HTML %d bytes", i+1, elapsed, float64(b.TotalAlloc-a.TotalAlloc)/(1<<20), w.Body.Len())
	}
	sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
	sort.Slice(allocated, func(i, j int) bool { return allocated[i] < allocated[j] })
	t.Logf("median %s; min %s; max %s; median allocated %.2f MiB", durations[2], durations[0], durations[4], float64(allocated[2])/(1<<20))
}
