package adminui

import (
	"errors"
	"net/http"
	"strings"

	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/adminweb"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/ebrgr/tunetrail/internal/webassets"
)

// accountState carries the card-level feedback of the account document (ISSUE-125).
// Card is the section that owns Error/Notice; Field names the input an error refers to.
type accountState struct {
	ReconciliationReturn bool
	ReconciliationDraft  *reconciliationPage
	Card, Field          string
	Error, Notice        string
	// IdentityDraft shows the typed identity instead of the saved one after a refused save (ISSUE-269).
	IdentityDraft, RequireLogin bool
	Username, Name              string
	// RelayDraft shows the typed relay instead of the saved one after a test or a refused save (ISSUE-268).
	RelayDraft           bool
	RelayURL, RelayToken string
}

// Fixed, non-secret card messages; their keys live in adminMessages.
const (
	msgPasswordInvalid  = "Use between 8 and 72 characters." //nolint:gosec // messages of the password form, not a password
	msgPasswordWrong    = "The current password is not correct."
	msgPasswordMismatch = "The password and confirmation do not match."
)

// accountAction changes the password of the session's own account. The current password is confirmed
// first (ISSUE-269); the username is saved with the profile, in the identity card.
func (h *Handler) accountAction(w http.ResponseWriter, r *http.Request, identity admin.Identity, f *adminweb.PreparedForm) {
	w.Header().Add("Vary", "X-TuneTrail-Partial")
	if !fields(f, "current_password", "password", "confirm_password") {
		h.fail(w, db.ErrInvalidInput)
		return
	}
	password := f.SingleValue("password")
	st := accountState{Card: "account-password"}
	if password != f.SingleValue("confirm_password") {
		st.Error, st.Field = msgPasswordMismatch, "confirm_password"
		h.accountFail(w, r, identity, http.StatusBadRequest, st)
		return
	}
	err := admin.VerifyPassword(r.Context(), h.store, identity.User, f.SingleValue("current_password"))
	if err == nil {
		_, err = admin.ChangeAccount(r.Context(), h.store, identity.User, nil, &password)
	}
	switch {
	case errors.Is(err, admin.ErrWrongPassword):
		st.Error, st.Field = msgPasswordWrong, "current_password"
	case errors.Is(err, db.ErrInvalidInput):
		st.Error, st.Field = msgPasswordInvalid, "password"
	case err != nil:
		h.fail(w, err)
		return
	}
	if st.Error != "" {
		h.accountFail(w, r, identity, http.StatusBadRequest, st)
		return
	}
	// The store revoked every session. ISSUE-128: the sign-in form says why, instead of an
	// unexplained login screen at /account.
	adminweb.ClearSessionCookie(w, r)
	adminweb.ClearPreauth(w, r)
	http.Redirect(w, r, webassets.LoginDestination+"?changed=1", http.StatusSeeOther)
}

// accountFail shows a password error inside its card, as a fragment or in the whole tab.
func (h *Handler) accountFail(w http.ResponseWriter, r *http.Request, id admin.Identity, status int, st accountState) {
	own, err := h.ownProfile(r.Context(), id.User)
	if err != nil {
		h.fail(w, err)
		return
	}
	st.Error = localMessage(i18n.ViewOf(w), st.Error)
	fragment := ""
	if adminweb.FragmentRequested(r) {
		fragment = st.Card
	}
	h.renderProfileTab(w, r, id, own, webassets.TabAccount, true, st, status, fragment)
}

// identityError explains a refused username or name and names the field it refers to (ISSUE-269).
// It returns "" for errors that are not about the typed identity.
func identityError(locale *i18n.View, err error, username, name string) (text, field string) {
	switch {
	case errors.Is(err, db.ErrIdentityTaken):
		return adminText(locale, "admin.identity.taken", "The username “{{.Username}}” is not available.", "Username", username), "slug"
	case !errors.Is(err, db.ErrInvalidInput):
		return "", ""
	case admin.ValidUsername(username):
		if strings.TrimSpace(name) == "" || len(name) > 200 {
			return adminText(locale, "admin.identity.name_invalid", "Enter a name of up to 200 characters."), "display_name"
		}
		return "", ""
	}
	typed := []rune(username)
	if len(typed) > 80 {
		typed = append(typed[:80], '…')
	}
	if admin.ReservedUsername(username) {
		text = adminText(locale, "admin.identity.reserved", "“{{.Username}}” is a reserved word. Choose another username.", "Username", username)
	} else {
		text = adminText(locale, "admin.identity.invalid", "Use 1 to 64 lowercase letters without accents, numbers and single hyphens between them. You typed “{{.Username}}”.", "Username", string(typed))
	}
	if suggestion := admin.SuggestUsername(username); suggestion != "" {
		text += " " + adminText(locale, "admin.identity.suggestion", "Suggestion: {{.Username}}", "Username", suggestion)
	}
	return text, "slug"
}

// saveProfile writes the identity card (ISSUE-269). The username is the profile address, a refused
// form keeps its draft with and without JavaScript, and a changed identity reloads the whole page.
func (h *Handler) saveProfile(w http.ResponseWriter, r *http.Request, identity admin.Identity, f *adminweb.PreparedForm, profile *models.ListeningProfile, self bool) error {
	if !fields(f, "profile_slug", "display_name", "slug", "require_login_present", "require_login") {
		return db.ErrInvalidInput
	}
	// The marker distinguishes an unchecked box from a legacy identity edit.
	var visibility *bool
	marker, value := f.Values["require_login_present"], f.Values["require_login"]
	if len(marker) != 0 || len(value) != 0 {
		if len(marker) != 1 || marker[0] != "1" || (len(value) > 0 && (len(value) != 1 || value[0] != "1")) {
			return db.ErrInvalidInput
		}
		enabled := len(value) == 1
		visibility = &enabled
	}
	before, err := h.store.ProfileAccount(r.Context(), profile.ID)
	if err != nil {
		return err
	}
	name, username := f.SingleValue("display_name"), f.SingleValue("slug")
	updated, err := admin.UpdateProfile(r.Context(), h.store, identity.User, profile.ID, profile.Slug, name, &username, visibility)
	locale := i18n.ViewOf(w)
	fragment := ""
	if adminweb.FragmentRequested(r) {
		fragment = "profile-identity"
	}
	if err != nil {
		text, field := identityError(locale, err, username, name)
		if text == "" {
			return err
		}
		st := accountState{Card: "profile-identity", Error: text, Field: field, IdentityDraft: true,
			Username: username, Name: name, RequireLogin: profile.RequireLogin}
		if visibility != nil {
			st.RequireLogin = *visibility
		}
		h.renderProfileTab(w, r, identity, profile, webassets.TabAccount, self, st, adminweb.ErrorStatus(err), fragment)
		return nil
	}
	if updated.Slug != before.Username || updated.Slug != profile.Slug {
		h.putNoticeData(identity.SessionID, profile.ID, "admin.identity.changed",
			"Changes saved. The username is now “{{.Username}}”: use it to sign in. The profile address is /{{.Username}}.", map[string]any{"Username": updated.Slug})
		fragment = ""
	} else {
		h.putNotice(identity.SessionID, profile.ID, "Changes saved.")
	}
	if fragment != "" {
		st := accountState{Card: fragment, Notice: h.takeNotice(identity.SessionID, profile.ID, locale)}
		h.renderProfileTab(w, r, identity, updated, webassets.TabAccount, self, st, http.StatusOK, fragment)
		return nil
	}
	http.Redirect(w, r, webassets.AccountTabURL(self, profile.ID, webassets.TabAccount), http.StatusSeeOther)
	return nil
}
