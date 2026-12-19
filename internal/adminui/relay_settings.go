package adminui

import (
	"errors"
	"net/http"
	"time"

	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/adminweb"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/ebrgr/tunetrail/internal/relay"
	"github.com/ebrgr/tunetrail/internal/webassets"
)

// relayAction runs one button of the relay card (ISSUE-268). Testing and refused saves answer with the
// page itself, so the typed address and token stay in the form without being stored anywhere.
// It reports whether the response was written; otherwise the shared tail handles err.
func (h *Handler) relayAction(w http.ResponseWriter, r *http.Request, identity admin.Identity, f *adminweb.PreparedForm,
	profile *models.ListeningProfile, operation string, self bool) (bool, error) {
	if !fields(f, "profile_slug", "url", "token", "reconcile_return") {
		return false, db.ErrInvalidInput
	}
	ctx, id, slug := r.Context(), profile.ID, f.SingleValue("profile_slug")
	raw, token := f.SingleValue("url"), f.SingleValue("token")
	locale := i18n.ViewOf(w)
	state := accountState{ReconciliationReturn: f.SingleValue("reconcile_return") == "1", Card: "profile-relay", RelayDraft: true, RelayURL: raw, RelayToken: token}
	status := http.StatusOK
	var err error
	switch operation {
	case "relay/disable":
		return false, admin.DisableRelay(ctx, h.store, identity.User, id, slug)
	case "relay/remove":
		return false, admin.RemoveRelay(ctx, h.store, identity.User, id, slug)
	case "relay/save":
		err = admin.SaveRelay(ctx, h.store, identity.User, id, slug, raw, token)
		if err == nil && state.ReconciliationReturn {
			http.Redirect(w, r, webassets.AccountTabURL(self, id, webassets.TabReconciliation), 303)
			return true, nil
		}
		if !errors.Is(err, db.ErrInvalidInput) {
			return false, err
		}
		status = http.StatusBadRequest
		state.Error = relayInputMessage(locale, raw, token)
	case "relay/test":
		var diagnostic *relay.ValidationError
		_, err = admin.TestRelay(ctx, h.store, identity.User, id, slug, raw, token, h.relayClient)
		switch {
		case err == nil:
			state.Notice = localMessage(locale, "Relay connection successful; configuration was not changed.")
		case errors.As(err, &diagnostic):
			status = http.StatusUnprocessableEntity
			relay.LogDiagnostic(ctx, id, diagnostic.Diagnostic, time.Now())
			state.Error = relayTestMessage(locale, identity.User, diagnostic)
		case errors.Is(err, relay.ErrUpstream):
			status = http.StatusUnprocessableEntity
			state.Error = localMessage(locale, "relay validation unavailable")
		case errors.Is(err, db.ErrInvalidInput):
			status = http.StatusBadRequest
			state.Error = relayInputMessage(locale, raw, token)
		default:
			return false, err
		}
	}
	fragment := ""
	if adminweb.FragmentRequested(r) {
		fragment = state.Card
	}
	h.renderProfileTab(w, r, identity, profile, cardTab[state.Card], self, state, status, fragment)
	return true, nil
}

// relayInputMessage names the field that makes the typed relay unusable.
func relayInputMessage(locale *i18n.View, raw, token string) string {
	code := relay.StoredTargetDiagnostic(raw, token).Code
	return adminText(locale, "admin.relay.reason_"+code, relay.Remedy(code))
}

// relayTestMessage keeps network details for administrators. An owner learns that a public server refused
// the token, but not why a private address failed.
func relayTestMessage(locale *i18n.View, user *models.User, e *relay.ValidationError) string {
	code := e.Diagnostic.Code
	if admin.AuthorizeAction(user, admin.ManageServer, nil) == nil || (e.Class == relay.Auth && e.PublicPeer) {
		return adminText(locale, "admin.relay.reason_"+code, relay.Remedy(code))
	}
	class := e.PublicClass()
	return adminText(locale, "admin.relay.class_"+class, "The server and token could not be confirmed.")
}

// relayNotice states what the action did; the other account actions share one message.
func relayNotice(operation string) string {
	switch operation {
	case "relay/save":
		return "Relay saved and turned on."
	case "relay/disable":
		return "Relay turned off; its configuration was kept."
	case "relay/remove":
		return "Relay deleted; no listens are sent."
	}
	return "Changes saved."
}
