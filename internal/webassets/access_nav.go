package webassets

import (
	"fmt"
	"net/url"

	"github.com/ebrgr/tunetrail/internal/httpx"
	"github.com/ebrgr/tunetrail/internal/models"
)

// AccountDestination is the account document open to every authenticated session (ISSUE-125).
const AccountDestination = httpx.AccountDestination

// LoginDestination is the neutral sign-in document for every role (ISSUE-128).
const LoginDestination = httpx.LoginDestination

// NavLink describes a translated destination already authorized by the server.
type NavLink struct {
	URL, Label, Fallback, Icon string
	Current                    bool
}

// NavAccess is the permission-dependent part of the shared page navigation.
type NavAccess struct {
	Login, Account, ProfileSettings *NavLink
	AccountLinks, RootLinks         []NavLink
	SignOut                         *NavLink
	ManageListening, ManageCatalog  bool
	AdminBadge                      bool
}

// NavPermissions carries decisions from the destination's authorization policy.
type NavPermissions struct {
	Account, Catalog, Accounts, Server bool
	ManageProfile                      func(*models.ListeningProfile) bool
}

// AccessNavigation renders links using the caller's authorization decisions.
func AccessNavigation(actor *models.User, own, visited *models.ListeningProfile, section string, permissions NavPermissions) NavAccess {
	var nav NavAccess
	if !permissions.Account {
		nav.Login = &NavLink{LoginDestination, "ui.sign_in", "Sign in", "KeyRound", section == "login"}
		return nav
	}
	nav.Account = &NavLink{AccountDestination, "nav.my_account", "My account", "LockKeyhole", section == "account"}
	nav.AccountLinks = append(nav.AccountLinks, *nav.Account)
	// The confirmation page validates any requested return for the current actor.
	nav.SignOut = &NavLink{"/admin/sign-out", "nav.sign_out", "Sign out", "LogOut", section == "sign-out"}
	// ISSUE-126: there is no separate "My profile" entry; the profile is a tab of My account.
	if permissions.ManageProfile(visited) {
		nav.ManageListening = true
		// The own profile has a single address; only a root visiting another profile uses the context URL.
		isOwn := own != nil && visited.UserID == own.UserID
		nav.ProfileSettings = &NavLink{AccountTabURL(isOwn, visited.ID, TabAccount), "nav.profile_settings", "Profile settings", "UserRoundCog", section == "profiles"}
	}
	// ISSUE-083: ingestion health targets the visited profile when manageable, otherwise the actor's own profile.
	var health *NavLink
	healthProfile := own
	if visited != nil && permissions.ManageProfile(visited) {
		healthProfile = visited
	}
	if healthProfile != nil && permissions.ManageProfile(healthProfile) {
		health = &NavLink{fmt.Sprintf("/admin/health?profile=%d", healthProfile.ID), "nav.health", "Health", "HeartPulse", section == "health"}
	}
	nav.ManageCatalog = permissions.Catalog
	nav.AdminBadge = nav.ManageCatalog && visited != nil && visited.UserID == actor.ID
	if permissions.Accounts {
		nav.RootLinks = append(nav.RootLinks, NavLink{"/admin?section=profiles", "ui.manage_profiles", "Manage profiles", "UserRoundCog", section == "profiles"})
		// Root sees Health in the Administration group, above server configuration.
		if health != nil {
			nav.RootLinks = append(nav.RootLinks, *health)
			health = nil
		}
	}
	// Profile owners without root keep Health with their account links.
	if health != nil {
		nav.AccountLinks = append(nav.AccountLinks, *health)
	}
	if permissions.Server {
		// ISSUE-294: server logs belong to the administration group.
		nav.RootLinks = append(nav.RootLinks, NavLink{"/admin/logs", "nav.logs", "Logs", "ListChecks", section == "logs"})
		settings := "/admin/settings"
		if visited != nil {
			settings += fmt.Sprintf("?profile=%d", visited.ID)
		}
		nav.RootLinks = append(nav.RootLinks, NavLink{settings, "ui.server_configuration", "Server configuration", "Server", section == "settings"})
	}
	return nav
}

// LoginFor keeps a return destination only when the page supplies a safe read URL.
func (n *NavAccess) LoginFor(destination string) {
	if n.Login != nil && destination != "" && destination != "/" {
		n.Login.URL += "?next=" + url.QueryEscape(destination)
	}
}

// SignOutFor carries an allowlisted read URL to the confirmation page.
func (n *NavAccess) SignOutFor(destination string) {
	if n.SignOut != nil && destination != "" {
		n.SignOut.URL += "?return=" + url.QueryEscape(destination)
	}
}

// OwnProfile finds the canonical profile associated with the authenticated user.
func OwnProfile(actor *models.User, profiles []models.ListeningProfile) *models.ListeningProfile {
	for i := range profiles {
		if actor != nil && profiles[i].UserID == actor.ID {
			return &profiles[i]
		}
	}
	return nil
}

// Tabs of the shared account shell (ISSUE-126). One set serves the signed-in user's own
// account ("self") and a root operating another account ("context").
const (
	TabAccount        = "account"
	TabKeys           = "keys"
	TabHistory        = "history"
	TabRelay          = "relay"
	TabReconciliation = "reconciliation"
	// TabHome exists only on the session's own account (ISSUE-359).
	TabHome = "home"
)

// ISSUE-270: the metadata rules moved from the account tabs to the server configuration. The old tab
// address stays recognized only to redirect.
const (
	LegacyRulesPath = AccountDestination + "/rules"
	ServerRulesPath = "/admin/settings/rules"
)

// accountTabOrder is the visual order of the tabs.
var accountTabOrder = []struct{ Tab, Label, Fallback string }{
	{TabAccount, "account.tab.account", "Account"},
	{TabKeys, "account.tab.keys", "API keys"},
	{TabHistory, "account.tab.history", "History"},
	{TabRelay, "account.tab.relay", "Relay"},
	{TabReconciliation, "account.tab.reconciliation", "ListenBrainz reconciliation"},
	{TabHome, "account.tab.home", "Home page"},
}

// AccountTabURL returns the address of a tab. In self mode the target is the session's own
// profile, so the address never carries an ID; in context mode it is the administration URL.
func AccountTabURL(self bool, profileID int32, tab string) string {
	if self {
		if tab == TabAccount {
			return AccountDestination
		}
		return AccountDestination + "/" + tab
	}
	switch tab {
	case TabReconciliation:
		return fmt.Sprintf("/admin/profile/%d/reconciliation", profileID)
	case TabKeys:
		return fmt.Sprintf("/admin?section=keys&profile=%d", profileID)
	case TabHistory:
		return fmt.Sprintf("/admin?section=import&profile=%d", profileID)
	case TabRelay:
		return fmt.Sprintf("/admin?section=relay&profile=%d", profileID)
	}
	return fmt.Sprintf("/admin?profile=%d", profileID)
}

// TabFromSection maps the legacy /admin?section= values to a tab. It reports false for
// sections that are not tabs (for example an unknown value).
func TabFromSection(section string) (string, bool) {
	switch section {
	case "", "profiles", "account":
		// ISSUE-269: account and profile are one tab; both old sections lead to it.
		return TabAccount, true
	case "keys":
		return TabKeys, true
	case "import", "export":
		return TabHistory, true
	case "relay":
		return TabRelay, true
	}
	return "", false
}

// AccountTabs lists the tabs for a target profile, marking current. The caller decides
// the mode from the session, never from the request.
func AccountTabs(self bool, profileID int32, current string) []NavLink {
	tabs := make([]NavLink, 0, len(accountTabOrder))
	for _, t := range accountTabOrder {
		// Only the owner edits the Home page, so an operated account has no such tab (ISSUE-359).
		if !self && t.Tab == TabHome {
			continue
		}
		tabs = append(tabs, NavLink{URL: AccountTabURL(self, profileID, t.Tab), Label: t.Label, Fallback: t.Fallback, Current: t.Tab == current})
	}
	return tabs
}

// LegacyProfilePath was the Profile tab, which ISSUE-269 joined to the account document.
const LegacyProfilePath = AccountDestination + "/profile"

// IsAccountPath reports whether p is the account document or one of its own-profile tabs.
// These documents take no query and are valid login return targets (ISSUE-125, ISSUE-126).
func IsAccountPath(p string) bool { return httpx.IsAccountPath(p) }
