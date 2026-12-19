package webui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/stretchr/testify/require"
)

// TestMediaMetadataEntry248 keeps the edit link private and renders manual provenance in both languages.
func TestMediaMetadataEntry248(t *testing.T) {
	s := pageStore(t)
	require.NoError(t, s.Exec(`INSERT INTO metadata_sources(source,instance) VALUES('manual','local'),('musicbrainz','248');
 INSERT INTO descriptive_metadata(profile_id,occurrence_id,source_id,kind,value,observed_at)
 SELECT 1,1,id,'genre',CASE source WHEN 'manual' THEN 'Fictional Manual Jazz' ELSE 'Automatic Rock' END,'2026' FROM metadata_sources;`))
	owner := &models.User{ID: 1}
	stranger, err := s.SaveUser(t.Context(), db.SaveUserOpts{Username: "stranger248", Password: "fictional-password", Role: models.UserRoleUser})
	require.NoError(t, err)
	require.NoError(t, s.Exec(`UPDATE users SET status='active',role='user',password=(SELECT password FROM users WHERE id=?) WHERE id=1`, stranger.ID))
	root, err := s.SaveUser(t.Context(), db.SaveUserOpts{Username: "root248", Password: "fictional-password", Role: models.UserRoleAdmin})
	require.NoError(t, err)
	catalog, err := i18n.Load("../../langs")
	require.NoError(t, err)
	h, err := NewHandler(s, Options{Sessions: s, Languages: catalog})
	require.NoError(t, err)
	for _, actor := range []struct {
		name string
		id   int32
		edit bool
	}{{"visitor", 0, false}, {"owner", owner.ID, true}, {"other", stranger.ID, false}, {"admin", root.ID, true}} {
		cookie := ""
		if actor.id > 0 {
			session, e := s.SaveSession(t.Context(), actor.id, time.Now().Add(time.Hour), false)
			require.NoError(t, e)
			cookie = session.ID.String()
		}
		for _, lang := range []string{"en", "pt-BR"} {
			for _, kind := range []string{"track", "album", "artist"} {
				r := httptest.NewRequest("GET", "/alpha/"+kind+"/1", nil)
				r.AddCookie(&http.Cookie{Name: "tunetrail_language", Value: lang})
				if cookie != "" {
					r.AddCookie(&http.Cookie{Name: "tunetrail_session", Value: cookie})
				}
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				require.Equal(t, 200, w.Code, w.Body.String())
				require.Equal(t, actor.edit, strings.Contains(w.Body.String(), "data-media-metadata"), actor.name)
				if kind == "track" {
					require.Contains(t, w.Body.String(), "Fictional Manual Jazz")
					require.Contains(t, w.Body.String(), "Manual")
					require.NotContains(t, w.Body.String(), "Automatic Rock")
				}
				if actor.edit {
					label := "Edit metadata"
					if lang == "pt-BR" {
						label = "Editar metadados"
					}
					require.Contains(t, w.Body.String(), label)
				}
			}
		}
	}
	require.NoError(t, s.Exec(`UPDATE listening_profiles SET require_login=1 WHERE id=1`))
	require.Equal(t, 404, pageRequest(h, "/alpha/track/1").Code)
}
