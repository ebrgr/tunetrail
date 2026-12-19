package reconciliation

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/testfixtures"
	"github.com/stretchr/testify/require"
)

// settle087 runs bounded local steps and the real receipt worker, without any metadata provider.
func settle087(t *testing.T, m Manager, s *sqlite.Sqlite, p int32) {
	t.Helper()
	for range 20 {
		active, err := m.Advance(t.Context(), p)
		require.NoError(t, err)
		for range 250 {
			found, err := s.ResolveNextIngest(t.Context(), nil)
			require.NoError(t, err)
			if !found {
				break
			}
		}
		if !active {
			return
		}
	}
	t.Fatal("synthetic import did not settle")
}

// TestSelectedAndFresh087 covers partial imports, remaining candidates, restart-safe files, fresh data and finalization.
func TestSelectedAndFresh087(t *testing.T) {
	ctx := t.Context()
	s, err := sqlite.NewInMemory()
	require.NoError(t, err)
	defer s.Close(ctx)
	testfixtures.Profile(t, s, 1, "fictional", "Fictional", 0)
	six, seven := fixtureZIP(t, 6), fixtureZIP(t, 7)
	created, listed, calls := 0, 0, 0
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		require.Equal(t, "Token synthetic-only", r.Header.Get("Authorization"))
		require.Empty(t, r.URL.RawQuery)
		switch {
		case r.URL.Path == "/validate-token":
			fmt.Fprint(w, `{"valid":true,"user_name":"fictional"}`)
		case r.URL.Path == "/export/list":
			listed++
			fmt.Fprint(w, `[{"export_id":99,"status":"completed","created":"2026-12-10T10:00:00Z","available_until":"2027-01-01T00:00:00Z"}]`)
		case r.URL.Path == "/export/":
			created++
			fmt.Fprintf(w, `{"export_id":%d,"status":"completed"}`, created)
		case r.URL.Path == fmt.Sprintf("/export/%d/download", created):
			w.Header().Set("Content-Type", "application/zip")
			body := six
			if created > 1 {
				body = seven
			}
			_, err := w.Write(body)
			require.NoError(t, err)
		default:
			t.Errorf("unexpected synthetic route %s", r.URL.Path)
			w.WriteHeader(500)
		}
	}))
	defer remote.Close()
	observed := &observedStore087{Store: s}
	m := Manager{Root: t.TempDir(), Client: Client{Base: remote.URL}, Store: observed}
	require.NoError(t, m.StartFresh(ctx, 1, "synthetic-only"))
	j, err := m.Load(ctx, 1)
	require.NoError(t, err)
	require.Len(t, j.Entries, 6)
	excluded := j.Entries[5].Key
	require.NoError(t, m.Exclude(ctx, 1, j.ID, []string{excluded}, false))
	j, err = m.Load(ctx, 1)
	require.NoError(t, err)
	consent, keys, err := SelectedConfirmation(j, []string{j.Entries[1].Key, j.Entries[0].Key})
	require.NoError(t, err)
	before := calls
	require.ErrorIs(t, m.Queue(ctx, 1, j.ID, consent, []string{j.Entries[2].Key}), ErrChanged)
	require.NoError(t, m.Queue(ctx, 1, j.ID, consent, keys))
	require.NoError(t, m.Queue(ctx, 1, j.ID, consent, keys))
	require.Equal(t, before, calls, "import confirmation makes no remote request")
	require.Zero(t, observed.admissions, "confirmation only publishes durable intent")
	_, err = os.Stat(filepath.Join(m.Root, "reconciliation", "1", "work.json"))
	require.NoError(t, err)
	// A fresh manager resumes only the confirmed two, while four other rows keep their dispositions.
	restarted := m
	settle087(t, restarted, s, 1)
	j, err = m.Load(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, "complete", j.Phase)
	require.Equal(t, 2, j.Imported)
	require.Equal(t, 2, j.Total)
	count := func(status string) int {
		n := 0
		for _, e := range j.Entries {
			if e.Status == status {
				n++
			}
		}
		return n
	}
	require.Equal(t, 3, count("new"))
	require.Equal(t, 1, count("excluded"))
	require.Equal(t, 2, count("accepted"))
	for _, e := range j.Entries {
		if e.Receipt != "" {
			require.Equal(t, "accepted", e.Status)
		}
	}
	// A new consultation must request new server data, even immediately after a completed export.
	require.NoError(t, m.StartFresh(ctx, 1, "synthetic-only"))
	j, err = m.Load(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, 2, created)
	require.Zero(t, listed, "fresh reads never select the previous recent export")
	require.Len(t, j.Entries, 7)
	require.Equal(t, 2, count("existing"))
	require.Equal(t, 4, count("new"))
	require.Equal(t, 1, count("excluded"))
	require.NoError(t, m.Queue(ctx, 1, j.ID, Confirmation(j), nil))
	settle087(t, m, s, 1)
	j, err = m.Load(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, 4, j.Imported)
	require.Equal(t, 4, j.Total)
	id := j.ID
	require.NoError(t, m.Finish(ctx, 1, id))
	empty, err := m.Load(ctx, 1)
	require.NoError(t, err)
	require.Empty(t, empty.ID)
	require.Empty(t, empty.Phase)
	require.NoError(t, m.StartFresh(ctx, 1, "synthetic-only"))
	j, err = m.Load(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, 3, created)
	require.Zero(t, count("new"))
	require.Equal(t, 6, count("existing"))
	require.Equal(t, 1, count("excluded"))
	for _, e := range j.Entries {
		require.Empty(t, e.Receipt, "new consultations have no stale pending receipt pointers")
	}
}

// TestWorkerStartup087 recreates an interrupted legacy marker, admits only local work and joins shutdown.
func TestWorkerStartup087(t *testing.T) {
	ctx := t.Context()
	s, err := sqlite.NewInMemory()
	require.NoError(t, err)
	defer s.Close(ctx)
	testfixtures.Profile(t, s, 1, "fictional", "Fictional", 0)
	m := Manager{Root: t.TempDir(), Store: s}
	j := Job{Version: 1, Profile: 1, ID: "fictional-restart", Account: "fictional", Phase: "importing", Total: 1, Digest: ingest.Digest([]byte("restart")), Entries: []Entry{{Key: "synthetic:1", Status: "new", Item: ingest.Item{ListenedAt: time.Unix(1700000000, 0), Snapshot: ingest.Snapshot{Artist: "Fictional artist", Title: "Fictional restart song", OwnerImport: true}}}}}
	require.NoError(t, WriteJSON(filepath.Join(m.Root, "reconciliation", "1", "job.json"), j))
	running, cancel := context.WithCancel(ctx)
	done := m.Run(running)
	require.Eventually(t, func() bool {
		job, err := m.Load(ctx, 1)
		if err != nil {
			return false
		}
		return job.Done == 1
	}, 3*time.Second, 10*time.Millisecond)
	// The application owns receipt resolution separately from the admission worker.
	found, err := s.ResolveNextIngest(ctx, nil)
	require.NoError(t, err)
	require.True(t, found)
	require.Eventually(t, func() bool {
		job, err := m.Load(ctx, 1)
		return err == nil && job.Phase == "complete" && job.Imported == 1
	}, 3*time.Second, 10*time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("worker did not join shutdown")
	}
}
