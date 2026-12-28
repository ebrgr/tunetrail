package webui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/stretchr/testify/require"
)

// TestEnrichmentNoticesKeepClockAndRestrictSettingsLink keeps the clock visible and limits the settings link to administrators.
func TestEnrichmentNoticesKeepClockAndRestrictSettingsLink(t *testing.T) {
	s := pageStore(t)
	enabled := true
	h, err := NewHandler(s, Options{Sessions: s, EnrichmentEnabled: func(context.Context) (bool, error) { return enabled, nil }})
	require.NoError(t, err)
	for _, role := range []string{"visitor", "user", "admin"} {
		var cookie *http.Cookie
		if role != "visitor" {
			_, err = s.SaveUser(t.Context(), db.SaveUserOpts{Username: role, Password: "test-password", Role: models.UserRole(role)})
			require.NoError(t, err)
			session, e := admin.Login(t.Context(), s, role, "test-password", false)
			require.NoError(t, e)
			cookie = &http.Cookie{Name: "tunetrail_session", Value: session.ID.String()}
		}
		for _, state := range []bool{true, false} {
			enabled = state
			for _, path := range []string{"/alpha?period=all_time&tz=UTC", "/alpha/chart/top/genres", "/alpha/chart/top/decades", "/alpha/chart/top/countries"} {
				request := httptest.NewRequest("GET", path, nil)
				if cookie != nil {
					request.AddCookie(cookie)
				}
				response := httptest.NewRecorder()
				h.ServeHTTP(response, request)
				require.Equal(t, 200, response.Code)
				body := response.Body.String()
				if strings.HasPrefix(path, "/alpha?") {
					clock := strings.SplitN(strings.SplitN(body, `class="listening-clock"`, 2)[1], "</div>", 2)[0]
					require.Equal(t, 24, strings.Count(clock, "<line x1="))
					require.Equal(t, state, strings.Contains(body, `class="metadata-graph"`))
				}
				index := strings.Index(body, `class="metadata-notice"`)
				require.Equal(t, !state, index >= 0)
				if !state {
					notice := strings.SplitN(body[index:], "</p>", 2)[0]
					require.Equal(t, role == "admin", strings.Contains(notice, "/admin/settings/enrichment"))
				}
			}
		}
	}
}
