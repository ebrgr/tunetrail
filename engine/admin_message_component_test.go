package engine

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestAdminTemplatesUseSharedMessageComponent keeps every administration template on admin/message: no template
// but messages.html may hand-write a role=alert/status message, and the old classes are gone.
func TestAdminTemplatesUseSharedMessageComponent(t *testing.T) {
	files, err := filepath.Glob("../assets/templates/admin/*.html")
	require.NoError(t, err)
	require.NotEmpty(t, files)
	handWritten := regexp.MustCompile(`<p[^>]*role="(alert|status)"`)
	for _, f := range files {
		raw, err := os.ReadFile(f)
		require.NoError(t, err)
		for line := range strings.SplitSeq(string(raw), "\n") {
			// Screen-reader-only live regions are announcers, not messages.
			if handWritten.MatchString(line) && !strings.Contains(line, "sr-only") && !strings.HasSuffix(f, "messages.html") {
				t.Errorf("%s: hand-written message: %s", filepath.Base(f), strings.TrimSpace(line))
			}
			if strings.Contains(string(raw), "account-message") || strings.Contains(string(raw), "account-error") {
				t.Errorf("%s: obsolete message class", filepath.Base(f))
				break
			}
		}
	}
}

// TestAccountCardMessagesExposeAccessibleErrorAndSuccess renders an error and a notice through the account cards and checks
// the role, the id and the field link.
func TestAccountCardMessagesExposeAccessibleErrorAndSuccess(t *testing.T) {
	a := taskApp139(t)
	cookie := users128(t, a, "listener")
	bad := accountPost125(t, a, cookie, "password", url.Values{"current_password": {"test-password"}, "password": {"first-password"}, "confirm_password": {"another-one"}}, nil)
	require.Equal(t, 400, bad.Code)
	body := bad.Body.String()
	require.Contains(t, body, `id="account-password-error" class="message message-error" role="alert" data-section-message`)
	require.Contains(t, body, "The password and confirmation do not match.")
	require.Contains(t, body, `aria-describedby="account-password-warning account-password-error"`)
	// The success notice is a status, not an alert. ISSUE-269: a new username reloads the whole page.
	page := taskRequest139(a, "GET", "/account", cookie, nil, nil)
	own := profileOf126(t, a, "listener")
	ok := taskRequest139(a, "POST", fmt.Sprintf("/admin/profile/%d/save", own), cookie, url.Values{"csrf_token": {taskField139(t, page, "csrf_token")},
		"submission_token": {taskField139(t, page, "submission_token")}, "profile_slug": {taskField139(t, page, "profile_slug")},
		"display_name": {"Listener"}, "slug": {"listener2"}}, nil)
	require.Equal(t, 303, ok.Code)
	page = taskRequest139(a, "GET", "/account", cookie, nil, nil)
	require.Contains(t, page.Body.String(), `class="message message-success" role="status"`)
	require.NotContains(t, page.Body.String(), `class="message message-error"`)
}
