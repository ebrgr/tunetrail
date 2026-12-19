package adminui

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/adminweb"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/ebrgr/tunetrail/internal/webassets"
)

// accountRow is one entry of the root accounts list (ISSUE-126).
type accountRow struct {
	Profile models.ListeningProfile
	Account db.AccountDetails
	Avatar  webassets.NavProfile
	Own     bool
}

// cardTab names the tab whose data a swappable profile card needs.
var cardTab = map[string]string{
	"profile-identity": webassets.TabAccount,
	"profile-avatar":   webassets.TabAccount,
	"profile-keys":     webassets.TabKeys,
	"profile-relay":    webassets.TabRelay,
	"account-role":     webassets.TabAccount,
	"profile-home":     webassets.TabHome,
}

// operationTab maps a profile POST operation to the tab it belongs to, so that the redirect
// after a successful action lands where the user was working.
func operationTab(operation string) string {
	switch {
	case strings.HasPrefix(operation, "keys/"):
		return webassets.TabKeys
	case strings.HasPrefix(operation, "relay/"):
		return webassets.TabRelay
	case operation == "home":
		return webassets.TabHome
	case operation == "import":
		return webassets.TabHistory
	}
	return webassets.TabAccount
}

// operationCard maps an operation to the card that a script may swap; "" means a full page.
func operationCard(operation string) string {
	switch {
	case operation == "save":
		return "profile-identity"
	case operation == "avatar" || operation == "avatar-clear":
		return "profile-avatar"
	case strings.HasPrefix(operation, "keys/"):
		return "profile-keys"
	case strings.HasPrefix(operation, "relay/"):
		return "profile-relay"
	case operation == "home":
		return "profile-home"
	case operation == "account-role":
		return "account-role"
	}
	return ""
}

// ownProfile resolves the profile of the signed-in user from the session, never from the request.
func (h *Handler) ownProfile(ctx context.Context, user *models.User) (*models.ListeningProfile, error) {
	profiles, err := h.store.ListListeningProfiles(ctx)
	if err != nil {
		return nil, err
	}
	own := webassets.OwnProfile(user, profiles)
	if own == nil {
		return nil, db.ErrNotFound
	}
	return own, nil
}

// accountTab serves /account and /account/<tab> for the session's own profile (ISSUE-126). The target is
// derived from the session, so these documents never read an ID or slug from the request.
func (h *Handler) accountTab(w http.ResponseWriter, r *http.Request) {
	identity, err := adminweb.SessionIdentity(r, h.store)
	if errors.Is(err, admin.ErrUnauthorized) {
		h.loginPage(w, r, "")
		return
	}
	if err != nil {
		h.fail(w, err)
		return
	}
	if err := admin.AuthorizeAction(identity.User, admin.ManageAccount, nil); err != nil {
		h.failForSession(w, r, identity, err)
		return
	}
	tab := webassets.TabAccount
	if r.URL.Path != webassets.AccountDestination {
		tab = strings.TrimPrefix(r.URL.Path, "/account/")
	}
	// ISSUE-270: the rules left the account; the old address leads administrators to the server section
	// and everyone else to their account.
	if r.URL.Path == webassets.LegacyRulesPath {
		target := webassets.AccountDestination
		if admin.AuthorizeAction(identity.User, admin.ManageServer, nil) == nil {
			target = webassets.ServerRulesPath
		}
		http.Redirect(w, r, target, http.StatusSeeOther)
		return
	}
	// Only reconciliation filters and the scoped relay return accept account query parameters.
	if len(r.URL.Query()) != 0 && tab != webassets.TabReconciliation && !(tab == webassets.TabRelay && r.URL.Query().Get("return") == "reconciliation" && len(r.URL.Query()) == 1 && len(r.URL.Query()["return"]) == 1) {
		h.fail(w, db.ErrInvalidInput)
		return
	}
	// ISSUE-269: the Profile tab is part of the account document.
	if r.URL.Path == webassets.LegacyProfilePath {
		http.Redirect(w, r, webassets.AccountDestination, http.StatusSeeOther)
		return
	}
	own, err := h.ownProfile(r.Context(), identity.User)
	if err == nil {
		// The same policy as every profile action decides before anything is loaded.
		_, err = admin.AuthorizeProfile(r.Context(), h.store, identity.User, own.ID)
	}
	if err != nil {
		h.fail(w, err)
		return
	}
	h.renderProfileTab(w, r, identity, own, tab, true, accountState{}, http.StatusOK, "")
}

// homeSection is one box of the Home page tab (ISSUE-359).
type homeSection struct {
	Key, Label, Fallback string
	Shown                bool
}

// homeSectionChoices reuses the Home headings as box labels, in storage order.
func homeSectionChoices(hidden string) []homeSection {
	labels := map[string][2]string{
		models.HomePeriodComparison: {"home.period_comparison", "Period comparison"},
		models.HomePeriodFacts:      {"home.period_facts", "Period facts"},
		models.HomeQuickFacts:       {"home.quick_facts", "Quick Facts"},
		models.HomeHours:            {"ui.listening_hours", "Listening hours"},
		models.HomeFingerprint:      {"fingerprint.title", "Listening fingerprint"},
		models.HomeMetadata:         {"account.home.metadata", "Genres, decades and countries"},
		models.HomeSoftware:         {"software.title", "Reported software"},
		models.HomeRediscovery:      {"rediscovery.title", "Worth rediscovering"},
		models.HomeMilestones:       {"milestones.title", "History achievements"},
	}
	off := strings.Split(hidden, ",")
	choices := make([]homeSection, 0, len(models.HomeSections))
	for _, key := range models.HomeSections {
		choices = append(choices, homeSection{Key: key, Label: labels[key][0], Fallback: labels[key][1], Shown: !slices.Contains(off, key)})
	}
	return choices
}

// shownHomeSections reads the checked boxes and refuses unknown fields or values (ISSUE-359).
func shownHomeSections(f *adminweb.PreparedForm) ([]string, bool) {
	names := []string{"profile_slug", "sections_present"}
	for _, key := range models.HomeSections {
		names = append(names, "show_"+key)
	}
	if !fields(f, names...) || f.SingleValue("sections_present") != "1" {
		return nil, false
	}
	var shown []string
	for _, key := range models.HomeSections {
		switch value, sent := f.Values["show_"+key]; {
		case !sent:
		case value[0] == "1":
			shown = append(shown, key)
		default:
			return nil, false
		}
	}
	return shown, true
}

// renderProfileTab renders one tab of the account shell for the target profile, or only the
// card named by fragment. self is true for the session's own profile and false for a root
// operating another account; callers derive it from the session, never from the request.
func (h *Handler) renderProfileTab(w http.ResponseWriter, r *http.Request, id admin.Identity, profile *models.ListeningProfile,
	tab string, self bool, st accountState, status int, fragment string) {
	if !self && admin.AuthorizeAction(id.User, admin.ManageAccounts, nil) != nil {
		h.fail(w, admin.ErrForbidden)
		return
	}
	token, err := h.csrf.SessionToken(id)
	if err != nil {
		h.fail(w, err)
		return
	}
	ticket, err := h.newSubmission(id.SessionID)
	if err != nil {
		h.fail(w, err)
		return
	}
	locale := i18n.ViewOf(w)
	if fragment == "" && st.Notice == "" && st.Error == "" {
		st.Notice = h.takeNotice(id.SessionID, profile.ID, locale)
	}
	v := view{User: id.User, CSRF: token, Submission: ticket, Profile: profile, Tab: tab, Section: "account",
		Tabs: webassets.AccountTabs(self, profile.ID, tab), Context: !self, AccountPage: &st,
		// Only the session's own account sees the default-password warning (ISSUE-275).
		DefaultPassword: self && admin.DefaultPasswordInUse(id.User.ID)}
	switch tab {
	case webassets.TabReconciliation:
		if st.ReconciliationDraft != nil {
			v.Reconciliation = st.ReconciliationDraft
		} else {
			v.Reconciliation, err = h.reconciliationView(r, profile, self, nil)
		}
		if err == nil && v.Reconciliation.Job.Phase == "importing" && st.Error == "" {
			// HTTP refresh works without scripts and always returns to the authorized account context.
			w.Header().Set("Refresh", "2; url="+v.Reconciliation.Target)
		}
	case webassets.TabHome:
		// The boxes show what is stored now (ISSUE-359).
		v.HomeSections = homeSectionChoices(profile.HomeHidden)
	case webassets.TabKeys:
		v.Keys, err = admin.Keys(r.Context(), h.store, id.User, profile.ID, profile.Slug)
	case webassets.TabRelay:
		v.ReconciliationReturn = st.ReconciliationReturn || r.URL.Query().Get("return") == "reconciliation"
		// The token is visible on this tab (ISSUE-268): no cache, shared or private, may keep the page.
		w.Header().Set("Cache-Control", "private, no-store")
		v.RelayURL, v.RelayToken, err = admin.Relay(r.Context(), h.store, id.User, profile.ID, profile.Slug)
		if err == nil {
			v.RelayState, err = admin.RelayStatus(r.Context(), h.store, id.User, profile.ID, profile.Slug)
		}
		if st.RelayDraft {
			v.RelayURL, v.RelayToken = st.RelayURL, st.RelayToken
		}
		v.ServerAdmin = admin.AuthorizeAction(id.User, admin.ManageServer, nil) == nil
	case webassets.TabAccount:
		v.Account, err = h.store.ProfileAccount(r.Context(), profile.ID)
		if !st.IdentityDraft {
			st.Username, st.Name, st.RequireLogin = profile.Slug, profile.DisplayName, profile.RequireLogin
		}
		if !self {
			// Root tools exist only in the administration context.
			v.CanIssueToken = err == nil && admin.AuthorizeAction(id.User, admin.IssueAccountToken, profile) == nil
		}
	}
	if err != nil {
		h.fail(w, err)
		return
	}
	if self {
		v.Nav = h.navigation(r, id, nil, "account")
	} else {
		v.Nav = h.navigation(r, id, profile, "profiles")
	}
	if fragment == "" {
		h.render(w, status, v)
		return
	}
	v.Locale = locale
	tmpl, err := h.adminTemplate(locale)
	var out strings.Builder
	if err == nil {
		err = tmpl.ExecuteTemplate(&out, "admin/card-"+fragment, v)
	}
	if err != nil {
		textError(w, "operation failed", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if tab != webassets.TabRelay {
		w.Header().Set("Cache-Control", "no-store")
	}
	w.Header().Set("X-TuneTrail-Submission", ticket)
	w.Header().Set("X-TuneTrail-Fragment", fragment)
	w.WriteHeader(status)
	_, _ = io.WriteString(w, out.String())
}

// accountRows lists every account and its profile for the root accounts list.
func (h *Handler) accountRows(ctx context.Context, actor *models.User, profiles []models.ListeningProfile) []accountRow {
	rows := make([]accountRow, 0, len(profiles))
	for _, p := range profiles {
		row := accountRow{Profile: p, Own: p.UserID == actor.ID, Avatar: webassets.NavProfile{ID: int64(p.ID), Name: p.DisplayName, Slug: p.Slug}}
		if p.AvatarImageID != nil {
			row.Avatar.Image = *p.AvatarImageID
		}
		if p.AvatarIcon != nil {
			row.Avatar.Icon = *p.AvatarIcon
		}
		if p.AvatarColor != nil {
			row.Avatar.Color = *p.AvatarColor
		}
		// A missing detail only hides the role and state of that row.
		if details, err := h.store.ProfileAccount(ctx, p.ID); err == nil {
			row.Account = details
		}
		rows = append(rows, row)
	}
	return rows
}
