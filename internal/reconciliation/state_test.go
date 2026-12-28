package reconciliation

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/testfixtures"
	"github.com/stretchr/testify/require"
)

// TestRememberedExclusions087 tests restart, backup/restore, account isolation and idempotent admission.
func TestRememberedExclusions087(t *testing.T) {
	ctx := t.Context()
	s, err := sqlite.NewInMemory()
	require.NoError(t, err)
	defer s.Close(ctx)
	testfixtures.Profile(t, s, 1, "fixture", "Fictional profile", 0)
	testfixtures.Profile(t, s, 2, "other", "Other profile", 0)
	archive := fixtureZIP(t, 60)
	account := "fictional-one"
	calls := 0
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		require.Equal(t, "Token fake-not-a-real-token", r.Header.Get("Authorization"))
		require.Empty(t, r.URL.RawQuery)
		switch r.URL.Path {
		case "/validate-token":
			fmt.Fprintf(w, `{"valid":true,"user_name":%q}`, account)
		case "/export/list":
			fmt.Fprint(w, `[]`)
		case "/export/":
			fmt.Fprint(w, `{"export_id":1,"status":"completed"}`)
		case "/export/1/download":
			w.Header().Set("Content-Type", "application/zip")
			_, err := w.Write(archive)
			require.NoError(t, err)
		default:
			t.Errorf("unexpected route %s", r.URL.Path)
			w.WriteHeader(500)
		}
	}))
	defer remote.Close()
	now := time.Now()
	m := Manager{Root: t.TempDir(), Client: Client{Base: remote.URL}, Store: s, Now: func() time.Time { return now }}
	require.NoError(t, m.Start(ctx, 1, "fake-not-a-real-token"))
	j, err := m.Load(ctx, 1)
	require.NoError(t, err)
	require.Len(t, j.Entries, 60)
	require.Equal(t, "ready", j.Phase)
	before := calls
	_, err = m.Load(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, before, calls, "GET preview performs no remote work")
	require.NoError(t, m.Exclude(ctx, 1, j.ID, []string{j.Entries[0].Key, j.Entries[1].Key}, false))
	restarted := m
	j, err = restarted.Load(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, "excluded", j.Entries[0].Status)
	// A backup includes the full private directory, including per-account choices.
	backup := t.TempDir()

	require.NoError(t, filepath.WalkDir(m.Root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(m.Root, path)
		if err != nil {
			return err
		}
		dest := filepath.Join(backup, rel)
		if d.IsDir() {
			return os.MkdirAll(dest, 0700)
		}
		data, err := os.ReadFile(path) //nolint:gosec // the test owns the temporary folder
		if err != nil {
			return err
		}
		return os.WriteFile(dest, data, 0600)
	}))
	restored := m
	restored.Root = backup
	saved, err := restored.Load(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, "excluded", saved.Entries[1].Status)
	oldID := j.ID
	require.NoError(t, m.Start(ctx, 1, "fake-not-a-real-token"))
	j, err = m.Load(ctx, 1)
	require.NoError(t, err)
	require.NotEqual(t, oldID, j.ID)
	require.Equal(t, "excluded", j.Entries[0].Status)
	require.ErrorIs(t, m.Update(ctx, 1, "fake-not-a-real-token", oldID, "stale"), ErrChanged)
	consent := Confirmation(j)
	require.NoError(t, m.Update(ctx, 1, "fake-not-a-real-token", j.ID, consent))
	require.NoError(t, m.Update(ctx, 1, "fake-not-a-real-token", j.ID, consent), "a retry after a lost final response returns the completed operation")
	_, err = m.Advance(ctx, 1)
	require.NoError(t, err)
	// Resolve with no external provider: these synthetic standalone items need no lookup.
	for range 58 {
		ok, err := s.ResolveNextIngest(ctx, nil)
		require.NoError(t, err)
		require.True(t, ok)
	}
	_, err = m.Advance(ctx, 1)
	require.NoError(t, err)
	j, err = m.Load(ctx, 1)
	require.NoError(t, err)
	accepted := 0
	for _, e := range j.Entries {
		if e.Status == "accepted" {
			accepted++
		}
	}
	require.Equal(t, 58, accepted)
	require.NoError(t, m.Exclude(ctx, 1, j.ID, []string{j.Entries[0].Key}, true))
	j, err = m.Load(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, "ready", j.Phase)
	require.Equal(t, "new", j.Entries[0].Status)
	require.NoError(t, m.Update(ctx, 1, "fake-not-a-real-token", j.ID, Confirmation(j)))
	_, err = m.Advance(ctx, 1)
	require.NoError(t, err)
	_, err = s.ResolveNextIngest(ctx, nil)
	require.NoError(t, err)
	_, err = m.Advance(ctx, 1)
	require.NoError(t, err)
	// Token rotation to another validated account does not inherit prior exclusions.
	account = "fictional-two"
	require.NoError(t, m.Start(ctx, 2, "fake-not-a-real-token"))
	other, err := m.Load(ctx, 2)
	require.NoError(t, err)
	require.Equal(t, "new", other.Entries[1].Status)
	require.NoError(t, m.Start(ctx, 1, "fake-not-a-real-token"))
	rotated, err := m.Load(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, "new", rotated.Entries[1].Status, "another account does not inherit the previous account's exclusion")
	require.NoError(t, filepath.WalkDir(m.Root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		require.Equal(t, os.FileMode(0600), info.Mode().Perm())
		raw, err := os.ReadFile(path) //nolint:gosec // the test owns the temporary folder
		if err != nil {
			return err
		}
		require.NotContains(t, string(raw), "fake-not-a-real-token")
		return nil
	}))
	require.NoError(t, RemoveProfile(ctx, m.Root, 1, func() error { return s.DeleteListeningProfile(ctx, 1, "Fictional profile", 59) }))
	_, err = os.Stat(filepath.Join(m.Root, "reconciliation", "1"))
	require.True(t, os.IsNotExist(err))
	_, err = m.Load(ctx, 1)
	require.Error(t, err, "deleted profiles cannot recreate private state")

}

// TestCorruptAndLinkedState087 refuses unsafe choices instead of silently forgetting them.
func TestCorruptAndLinkedState087(t *testing.T) {
	root := t.TempDir()
	ctx := t.Context()
	require.NoError(t, WithProfile(ctx, root, 1, func(dir string) error {
		require.NoError(t, privateDir(dir))
		return os.WriteFile(filepath.Join(dir, "job.json"), []byte("{broken"), 0600)
	}))
	require.NoError(t, WithProfile(ctx, root, 1, func(dir string) error { _, err := readJob(dir); require.Error(t, err); return nil }))
	external := t.TempDir()
	require.NoError(t, os.Symlink(external, filepath.Join(root, "reconciliation", "2")))
	require.Error(t, WithProfile(ctx, root, 2, func(string) error { t.Fatal("symlink followed"); return nil }))
	var value map[string]any
	target := filepath.Join(root, "state")
	require.NoError(t, os.WriteFile(target, []byte(`{} {}`), 0600))
	require.Error(t, ReadJSON(target, &value))
	raw, err := json.Marshal(Choices{Version: 1, Keys: map[string]bool{strings.Repeat("a", 64) + ":1": true}})
	require.NoError(t, err)
	require.NotEmpty(t, raw)
}
