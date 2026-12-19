package adminui

import (
	"regexp"
	"strings"

	"github.com/ebrgr/tunetrail/internal/httpx"
)

var routeSlug = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// IsPage delegates document recognition without moving authorization out of Handler.
func IsPage(path string) bool { return httpx.IsAdminPage(path) }

// IsAction identifies known POST endpoints, including profile-scoped descriptive edits, before body parsing.
func IsAction(path string) bool {
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
		return false
	}
	p := strings.Split(strings.Trim(path, "/"), "/")
	// Health mutations share the profile-authorized POST dispatcher.
	if isHealthAction(path) {
		return true
	}
	// ISSUE-294: the temporary log level is the only logs mutation.
	if path == logsLevelPath {
		return true
	}
	if path == "/admin/settings/enrichment/test/navidrome" || path == "/admin/settings/enrichment/test/musicbrainz" || path == "/admin/settings/enrichment/test/listenbrainz" {
		return true
	}
	if path == "/admin/redeem" || path == "/admin/login" || path == "/admin/logout" || path == "/admin/account/password" || path == "/admin/profile/create" || path == "/admin/settings/save" || path == "/admin/settings/subsonic/test" ||
		// ISSUE-270: the server-wide metadata rules.
		path == "/admin/settings/rules/save" || path == "/admin/settings/rules/active" || path == "/admin/settings/rules/move" || path == "/admin/settings/rules/delete" {
		return true
	}
	if len(p) >= 4 && p[0] == "admin" && p[1] == "profile" {
		if len(p) == 4 {
			switch p[3] {
			case "save", "home", "avatar", "avatar-clear", "delete", "import", "account-token", "account-role":
				return true
			}
		}
		if len(p) == 5 {
			switch p[3] + "/" + p[4] {
			case "keys/create", "relay/save", "relay/test", "relay/disable", "relay/remove", "reconciliation/start", "reconciliation/cancel", "reconciliation/finish", "reconciliation/fresh", "reconciliation/update", "reconciliation/import", "reconciliation/selection":
				return true
			}
		}
		return len(p) == 6 && p[3] == "keys" && (p[5] == "label" || p[5] == "revoke")
	}
	if len(p) == 5 && IsPage("/"+strings.Join(p[:4], "/")) {
		switch p[4] {
		case "alias-add", "alias-primary", "alias-delete", "metadata", "artist-add", "artist-remove", "credit-link", "primary-artist", "recording-mbid", "merge-undo", "listen-add", "listen-delete", "artwork", "artwork-refetch", "confirm", "descriptive":
			return true
		}
	}
	return false
}

// IsRoute is the shared document/action boundary, independent of authentication.
func IsRoute(method, path string) bool {
	if method == "GET" || method == "HEAD" {
		return IsPage(path)
	}
	return method == "POST" && IsAction(path)
}

// isHealthAction lists the health routes that can mutate ingestion state.
func isHealthAction(path string) bool {
	switch path {
	// Metadata edits share the profile-scoped Health authorization.
	case "/admin/health/metadata", "/admin/health/discard", "/admin/health/reprocess", "/admin/health/reprocess-all", "/admin/health/review", "/admin/health/review-setting", "/admin/health/review-batch", "/admin/health/reconsult", healthImagesAction:
		return true
	}
	return false
}

// reconciliationContextPath recognizes the account tab of an administrator-operated profile.
func reconciliationContextPath(path string) bool { return httpx.IsReconciliationContextPath(path) }
