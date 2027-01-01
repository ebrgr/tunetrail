package adminui_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/adminui"
	"github.com/ebrgr/tunetrail/internal/adminweb"
	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/stretchr/testify/require"
)

// TestMergeSearch68 offers the exact name among more than fifty partial matches as a merge destination.
func TestMergeSearch68(t *testing.T) {
	require.NoError(t, cfg.Load(func(string) string { return "" }, "test"))
	s, err := sqlite.NewInMemory()
	require.NoError(t, err)
	t.Cleanup(func() { s.Close(t.Context()) })
	user, err := s.SaveUser(t.Context(), db.SaveUserOpts{Username: "root", Password: "test-password", Role: models.UserRoleAdmin})
	require.NoError(t, err)
	session, err := s.SaveSession(t.Context(), user.ID, time.Now().Add(time.Hour), false)
	require.NoError(t, err)
	for i := 100; i < 160; i++ {
		name := fmt.Sprintf("The Needle %d", i)
		if i == 159 {
			name = "NEEDLE"
		}
		require.NoError(t, s.Exec(fmt.Sprintf(`INSERT INTO artists(id) VALUES(%[1]d); INSERT INTO artist_aliases VALUES(%[1]d,'%[2]s','User',1);
			INSERT INTO releases(id,various_artists) VALUES(%[1]d,0); INSERT INTO release_aliases VALUES(%[1]d,'%[2]s','User',1);
			INSERT INTO artist_releases VALUES(%[1]d,%[1]d,1)`, i, name)))
	}
	languages, err := i18n.Load("../../langs")
	require.NoError(t, err)
	h, err := adminui.New(s, adminui.Options{ImageCache: imagecache.New(t.TempDir()), Languages: languages, DisableRateLimit: true})
	require.NoError(t, err)
	for _, kind := range []string{"artist", "album"} {
		t.Run(kind, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/default/manage/"+kind+"/100/merge?merge_query=needle", nil)
			r.AddCookie(&http.Cookie{Name: adminweb.SessionCookie, Value: session.ID.String()})
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			require.Equal(t, http.StatusOK, w.Code)
			body := w.Body.String()
			// The entity being merged is one of the fifty rows and is never its own destination.
			require.Equal(t, 49, strings.Count(body, `class="manage-result"`))
			require.NotContains(t, body, "action=merge&amp;to=100\"")
			first := body[strings.Index(body, `class="manage-result"`):]
			require.Contains(t, first[:strings.Index(first, "</a>")], "action=merge&amp;to=159\"")
		})
	}
}
