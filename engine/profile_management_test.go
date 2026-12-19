package engine

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/stretchr/testify/require"
)

func (a *profileTestApp) adminUpload(t *testing.T, method, url string, fields map[string]string, field, name string, data []byte, admin bool) *httptest.ResponseRecorder {
	t.Helper()
	// Render an authenticated form and keep all protection fields ahead of the file.
	if admin {
		var id int32
		_, err := fmt.Sscanf(url, "/admin/profile/%d/", &id)
		require.NoError(t, err)
		p, err := a.store.GetListeningProfileByID(t.Context(), id)
		require.NoError(t, err)
		page := taskRequest139(a, "GET", "/account/history", a.cookie, nil, nil)
		copied := map[string]string{}
		for k, v := range fields {
			copied[k] = v
		}
		copied["csrf_token"] = taskField139(t, page, "csrf_token")
		copied["submission_token"] = taskField139(t, page, "submission_token")
		copied["profile_slug"] = p.Slug
		copied["profile_name"] = p.DisplayName
		copied["confirm"] = "1"
		fields = copied
	}
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if token, ok := fields["csrf_token"]; ok {
		require.NoError(t, writer.WriteField("csrf_token", token))
	}
	for k, v := range fields {
		if k != "csrf_token" {
			require.NoError(t, writer.WriteField(k, v))
		}
	}
	if field != "" {
		part, err := writer.CreateFormFile(field, name)
		require.NoError(t, err)
		_, err = part.Write(data)
		require.NoError(t, err)
	}
	require.NoError(t, writer.Close())
	r := httptest.NewRequest(method, "http://koito.test"+url, &body)
	r.Header.Set("Content-Type", writer.FormDataContentType())
	if admin {
		r.AddCookie(&http.Cookie{Name: "tunetrail_session", Value: a.cookie})
	}
	w := httptest.NewRecorder()
	a.router.ServeHTTP(w, r)
	return w
}

func TestProfileManagementAtomicInitialKey(t *testing.T) {
	a := newProfileTestApp(t)
	// Force the second insert to fail: the profile must roll back too.
	_, err := a.store.CreateListeningProfile(context.Background(), "Rollback", "rollback", "", "first-key")
	require.Error(t, err)
	_, err = a.store.GetListeningProfile(context.Background(), "rollback")
	require.ErrorIs(t, err, db.ErrNotFound)
}

// TestProfileImportUpload verifies imported counts through scoped TuneTrail statistics.
func TestProfileImportUpload(t *testing.T) {
	a := newProfileTestApp(t)
	data := []byte(`{"scrobbles":[{"time":1700000000,"track":{"artists":["Uploaded Artist"],"title":"Uploaded Track","album":{"albumtitle":"Uploaded Album"}}}]}`)
	prefix := "/admin/profile/2/import"
	require.Equal(t, 401, a.adminUpload(t, "POST", prefix, map[string]string{"format": "maloja"}, "file", "../../evil.json", data, false).Code)
	require.Equal(t, 400, a.adminUpload(t, "POST", prefix, map[string]string{"format": "wrong"}, "file", "test.json", data, true).Code)
	w := a.adminUpload(t, "POST", prefix, map[string]string{"format": "maloja"}, "file", "../../evil.json", data, true)
	require.Equal(t, 303, w.Code, w.Body.String())
	resolveFixtureHistory(t, a)
	require.Equal(t, float64(1), getJSON(t, a, "/apis/tunetrail/v1/profiles/second/stats")["listen_count"])
	require.Equal(t, float64(0), getJSON(t, a, "/apis/tunetrail/v1/profiles/default/stats")["listen_count"])
	completeDir := filepath.Join(cfg.ConfigDir(), "import_complete", "2")
	entries, err := os.ReadDir(completeDir)
	require.NoError(t, err)
	found := false
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), "-maloja.json") {
			found = true
			t.Cleanup(func() { _ = os.Remove(filepath.Join(completeDir, entry.Name())) })
		}
	}
	require.True(t, found)
	// An uploaded Koito file with an empty artist list returns 400, not a panic.
	w = a.adminUpload(t, "POST", prefix, map[string]string{"format": "koito"}, "file", "bad.json", []byte(`{"version":"1","listens":[{"artists":[]}]}`), true)
	require.Equal(t, 400, w.Code, w.Body.String())
	pending, err := os.ReadDir(filepath.Join(cfg.ConfigDir(), "import", "2"))
	if !os.IsNotExist(err) {
		require.NoError(t, err)
	}
	for _, entry := range pending {
		require.False(t, strings.HasSuffix(entry.Name(), "-koito.json"))
	}
	// Other-origin cookie requests cannot upload or create profiles.
	req := httptest.NewRequest("POST", "http://koito.test/admin/profile/create", io.NopCloser(strings.NewReader(`{}`)))
	req.Header.Set("Origin", "http://external.test")
	req.AddCookie(&http.Cookie{Name: "tunetrail_session", Value: a.cookie})
	res := httptest.NewRecorder()
	a.router.ServeHTTP(res, req)
	require.Equal(t, 403, res.Code)
}
