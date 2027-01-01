package engine

import (
	"bytes"
	"image"
	"image/png"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/reconciliation"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestDeleteProfileStaysInItsInstallation162 deletes the same profile ID in one of two servers that
// run side by side. Its cover and its remembered reconciliation choices must leave that server's
// folder together, and the other server must keep both. A refused deletion must remove nothing.
func TestDeleteProfileStaysInItsInstallation162(t *testing.T) {
	a, b := newInstallation158(t), newInstallation158(t)
	choices := func(i *installation158) string {
		return filepath.Join(i.root, "reconciliation", "2", "excluded-fictional.json")
	}
	var picture bytes.Buffer
	require.NoError(t, png.Encode(&picture, image.NewRGBA(image.Rect(0, 0, 16, 16))))
	for _, i := range []*installation158{a, b} {
		identity, err := admin.Authenticate(t.Context(), i.store, uuid.MustParse(i.cookie))
		require.NoError(t, err)
		_, err = admin.SetAvatar(t.Context(), i.store, i.cache, identity.User, 2, "second", "", bytes.NewReader(picture.Bytes()), nil)
		require.NoError(t, err)
		require.Len(t, i.covers(t), 1)
		require.NoError(t, os.MkdirAll(filepath.Dir(choices(i)), 0700))
		require.NoError(t, reconciliation.WriteJSON(choices(i), reconciliation.Choices{Version: 1, Keys: map[string]bool{"fictional": true}}))
		require.FileExists(t, choices(i))
	}
	remove := func(listens string) int {
		t.Helper()
		page := taskRequest139(a.profileTestApp, http.MethodGet, "/admin?profile=2", a.cookie, nil, nil)
		require.Equal(t, 200, page.Code, page.Body.String())
		form := url.Values{"csrf_token": {taskField139(t, page, "csrf_token")}, "submission_token": {taskField139(t, page, "submission_token")},
			"profile_slug": {"second"}, "display_name": {"Second"}, "listen_count": {listens}, "confirm": {"1"}}
		return taskRequest139(a.profileTestApp, http.MethodPost, "/admin/profile/2/delete", a.cookie, form, nil).Code
	}

	require.Equal(t, 409, remove("7"), "the count of listens is wrong")
	require.Len(t, a.covers(t), 1)
	require.FileExists(t, choices(a))

	require.Equal(t, 303, remove("0"))
	require.Empty(t, a.covers(t))
	require.NoDirExists(t, filepath.Dir(choices(a)))
	require.Len(t, b.covers(t), 1)
	require.FileExists(t, choices(b))
}
