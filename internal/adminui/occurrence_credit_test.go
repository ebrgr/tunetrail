package adminui_test

import (
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/adminui"
	"github.com/ebrgr/tunetrail/internal/adminweb"
	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/stretchr/testify/require"
)

// TestStandaloneCreditLinkForm242 follows ordinary HTML forms without JavaScript.
func TestStandaloneCreditLinkForm242(t *testing.T) {
	configDir := t.TempDir()
	require.NoError(t, cfg.Load(func(key string) string {
		if key == cfg.CONFIG_DIR_ENV {
			return configDir
		}
		return ""
	}, "test"))
	s, err := sqlite.NewInMemory()
	require.NoError(t, err)
	t.Cleanup(func() { s.Close(t.Context()) })
	var users []*models.User
	var cookies []*http.Cookie
	for i, name := range []string{"root", "listener"} {
		role := models.UserRoleUser
		if i == 0 {
			role = models.UserRoleAdmin
		}
		user, err := s.SaveUser(t.Context(), db.SaveUserOpts{Username: name, Password: "test-password", Role: role})
		require.NoError(t, err)
		session, err := s.SaveSession(t.Context(), user.ID, time.Now().Add(time.Hour), false)
		require.NoError(t, err)
		user.SessionID = session.ID
		users = append(users, user)
		cookies = append(cookies, &http.Cookie{Name: adminweb.SessionCookie, Value: session.ID.String()})
	}
	profile, err := s.GetListeningProfile(t.Context(), "default")
	require.NoError(t, err)
	for _, q := range []string{
		`INSERT INTO artists(id) VALUES(10)`,
		`INSERT INTO artist_aliases VALUES(10,'Selected artist','Manual',1)`,
		`INSERT INTO recordings(id) VALUES(90)`,
		`INSERT INTO occurrences(id,recording_id,presented_title) VALUES(90,90,'Unreleased song')`,
		`INSERT INTO occurrence_credits VALUES(90,0,'Twin <script>',NULL)`,
		fmt.Sprintf(`INSERT INTO listens(profile_id,track_id,listened_at) VALUES(%d,90,100)`, profile.ID),
	} {
		require.NoError(t, s.Exec(q))
	}
	dir := os.Getenv("TUNETRAIL_LANGS_DIR")
	if dir == "" {
		dir = "../../langs"
	}
	languages, err := i18n.Load(dir)
	require.NoError(t, err)
	h, err := adminui.New(s, adminui.Options{ImageCache: imagecache.New(t.TempDir()), Languages: languages, DisableRateLimit: true, RequireSubmissionToken: true})
	require.NoError(t, err)
	base := "/default/manage/track/90"
	request := func(method, path string, form url.Values, cookie *http.Cookie, lang string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		req.Header.Set("Accept-Language", lang)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	page := request("GET", base+"/edit?artist_query=Selected", nil, cookies[0], "en")
	require.Equal(t, 200, page.Code, page.Body.String())
	require.Contains(t, page.Body.String(), `method="post" data-enhance action="`+base+`/credit-link"`)
	require.Contains(t, page.Body.String(), "Artist ID for Twin &lt;script&gt;")
	require.Contains(t, page.Body.String(), "Selected artist (ID 10)")
	require.NotContains(t, page.Body.String(), "<script>Twin")
	require.NotContains(t, page.Body.String(), `action="`+base+`/metadata"`)
	require.NotContains(t, page.Body.String(), `action="`+base+`/artist-add"`)
	pt := request("GET", base+"/edit", nil, cookies[0], "pt-BR")
	require.Equal(t, 200, pt.Code)
	require.Contains(t, pt.Body.String(), "ID do artista para Twin &lt;script&gt;")
	require.Contains(t, pt.Body.String(), "Ligar Twin &lt;script&gt;")
	field := func(rec *httptest.ResponseRecorder, name string) string {
		t.Helper()
		match := regexp.MustCompile(`name="` + name + `" value="([^"]*)"`).FindStringSubmatch(rec.Body.String())
		require.Len(t, match, 2)
		return html.UnescapeString(match[1])
	}
	values := url.Values{}
	for _, name := range []string{"csrf_token", "submission_token", "profile_id", "profile_slug", "return_to", "position", "credit_name"} {
		values.Set(name, field(page, name))
	}
	values.Set("artist_id", "10")
	require.Equal(t, 401, request("POST", base+"/credit-link", values, nil, "en").Code)
	require.Equal(t, 403, request("POST", base+"/credit-link", values, cookies[1], "en").Code)
	require.Equal(t, 403, request("GET", base+"/edit", nil, cookies[1], "en").Code)
	require.ErrorIs(t, admin.LinkOccurrenceCredit(t.Context(), s, users[1], 90, 0, "Twin <script>", 10), admin.ErrForbidden)
	bad := values.Encode()
	values.Set("csrf_token", "invalid")
	require.Equal(t, 403, request("POST", base+"/credit-link", values, cookies[0], "en").Code)
	values, err = url.ParseQuery(bad)
	require.NoError(t, err)
	require.Equal(t, 404, request("GET", base+"/credit-link", nil, cookies[0], "en").Code)
	result := request("POST", base+"/credit-link", values, cookies[0], "en")
	require.Equal(t, 303, result.Code, result.Body.String())
	require.Contains(t, result.Header().Get("Location"), "#artists")
	artists, err := s.GetArtistsForTrack(t.Context(), 90)
	require.NoError(t, err)
	require.Len(t, artists, 1)
	require.EqualValues(t, 10, artists[0].ID)
	require.Equal(t, 409, request("POST", base+"/credit-link", values, cookies[0], "en").Code)
	after := request("GET", base+"/edit", nil, cookies[0], "en")
	require.Equal(t, 200, after.Code)
	require.Contains(t, after.Body.String(), "Selected artist")
	require.NotContains(t, after.Body.String(), `/credit-link"`)
}
