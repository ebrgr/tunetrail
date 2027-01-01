package adminui

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/adminweb"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/ebrgr/tunetrail/internal/importer"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/ebrgr/tunetrail/internal/webassets"
)

// action validates the complete body, including CSRF, before calling any service.
func (h *Handler) action(w http.ResponseWriter, r *http.Request, identity admin.Identity) {
	path := strings.TrimPrefix(r.URL.Path, "/admin/")
	if path == r.URL.Path || path == "" {
		textError(w, "item not found", http.StatusNotFound)
		return
	}
	// Bound image admission before multipart parsing can buffer a request.
	if path == "profile/create" || strings.HasSuffix(path, "/avatar") {
		ctx, release, err := admin.AcquireImageAdmission(r.Context())
		if err != nil {
			h.fail(w, err)
			return
		}
		defer release()
		r = r.WithContext(ctx)
	}
	max := int64(8192)
	if path == "profile/create" || strings.HasSuffix(path, "/avatar") {
		max = 5 << 20
	}
	if strings.HasSuffix(path, "/import") {
		max = 100 << 20
	}
	if path == "settings/save" || path == "settings/subsonic/test" || strings.HasPrefix(path, "settings/enrichment/test/") {
		max = 64 << 10
	}
	// Selection forms carry one bounded page of uniquely named checkboxes.
	maxFields := 32
	if strings.Contains(path, "/reconciliation/") {
		maxFields = 128
		max = 32 << 10
	}
	f, err := h.csrf.ParseSessionForm(w, r, identity, adminweb.FormLimits{MaxBytes: max, MaxFields: maxFields, TempDir: h.tempDir})
	if err != nil {
		h.fail(w, err)
		return
	}
	defer f.Close()
	if err = h.consumeTicket(identity.SessionID, f.SingleValue("submission_token"), path == "logout"); err != nil {
		h.fail(w, err)
		return
	}
	switch path {
	case "settings/save", "settings/subsonic/test", "settings/enrichment/test/navidrome", "settings/enrichment/test/musicbrainz", "settings/enrichment/test/listenbrainz":
		h.settingsAction(w, r, identity, f, path)
		return
	case "settings/rules/save", "settings/rules/active", "settings/rules/move", "settings/rules/delete":
		h.rulesAction(w, r, identity, f, strings.TrimPrefix(path, "settings/"))
		return
	case "logout":
		if !fields(f) {
			h.fail(w, db.ErrInvalidInput)
			return
		}
		if err = admin.Logout(r.Context(), h.store, identity.SessionID); err != nil {
			logger.FromContext(r.Context()).Error().Str("reason", "session revocation failed").Msg("Logout failed")
			h.fail(w, err)
			return
		}
		adminweb.ClearSessionCookie(w, r)
		adminweb.ClearPreauth(w, r)
		// Signing out lands on the public directory, which offers Sign in.
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	case "account/password":
		h.accountAction(w, r, identity, f)
		return
	case "profile/create":
		if !fields(f, "display_name", "slug", "icon", "image") {
			h.fail(w, db.ErrInvalidInput)
			return
		}
		p, e := admin.CreateProfile(r.Context(), h.store, identity.User, f.SingleValue("display_name"), f.SingleValue("slug"), f.SingleValue("icon"))
		// A refused username is explained like in the identity card (ISSUE-269).
		if text, _ := identityError(i18n.ViewOf(w), e, f.SingleValue("slug"), f.SingleValue("display_name")); text != "" {
			h.render(w, adminweb.ErrorStatus(e), view{Error: text})
			return
		}
		if e != nil {
			h.fail(w, e)
			return
		}
		if image, e := openImage(f); e != nil {
			h.render(w, 500, view{Error: "Profile created, but the photo could not be saved. Retry in Avatar.", Profile: p})
			return
		} else if image != nil {
			defer image.Close()
			if _, e = admin.SetAvatar(r.Context(), h.store, h.imageCache, identity.User, p.ID, p.Slug, f.SingleValue("icon"), image, nil); e != nil {
				h.render(w, 200, view{Error: "Profile created, but the photo could not be saved. Retry in Avatar.", Profile: p})
				return
			}
		}
		h.putNotice(identity.SessionID, p.ID, "Profile created with an initial key.")
		http.Redirect(w, r, profilePath(p.ID), 303)
		return
	}
	// All profile actions carry both a stable ID in the route and the slug from the form.
	parts := strings.Split(path, "/")
	if len(parts) < 3 || parts[0] != "profile" {
		textError(w, "item not found", http.StatusNotFound)
		return
	}
	id, err := parseID(parts[1])
	if err != nil {
		h.fail(w, err)
		return
	}
	slug := f.SingleValue("profile_slug")
	operation := strings.Join(parts[2:], "/")
	profile, err := admin.Profile(r.Context(), h.store, identity.User, id, slug)
	if err != nil {
		h.fail(w, err)
		return
	}
	// ISSUE-126: the owner returns to /account/<tab>; a root operating another account returns
	// to the administration context. The server decides from the session, not from the form.
	self := profile.UserID == identity.User.ID
	target := webassets.AccountTabURL(self, id, operationTab(operation))
	card := operationCard(operation)
	w.Header().Add("Vary", "X-TuneTrail-Partial")
	if strings.HasPrefix(operation, "reconciliation/") {
		h.reconciliationAction(w, r, identity, f, profile, self, operation)
		return
	}
	switch operation {
	case "home":
		// The marker tells an empty selection apart from a form that did not send the boxes (ISSUE-359).
		// Every box has its own name because this parser accepts one value per field.
		shown, ok := shownHomeSections(f)
		if !ok {
			err = db.ErrInvalidInput
			break
		}
		if err = admin.SetHomeSections(r.Context(), h.store, identity.User, id, slug, shown); err == nil {
			h.putNotice(identity.SessionID, id, "Changes saved.")
		}
	case "account-token":
		if !fields(f, "profile_slug") {
			err = db.ErrInvalidInput
			break
		}
		var token string
		token, err = admin.IssueProfileAccountToken(r.Context(), h.store, identity.SessionID, id)
		if err == nil {
			// Only this response receives the plaintext. Never include it in a redirect or notice.
			w.Header().Set("Referrer-Policy", "no-referrer")
			h.render(w, http.StatusOK, view{IssuedToken: token, Profile: profile})
			return
		}
	case "account-role":
		if !fields(f, "profile_slug", "role") {
			err = db.ErrInvalidInput
			break
		}
		err = admin.ChangeProfileAccountRole(r.Context(), h.store, identity.SessionID, id, models.UserRole(f.SingleValue("role")))
	case "import":
		if !fields(f, "profile_slug", "profile_name", "confirm", "format", "file") || f.SingleValue("confirm") != "1" {
			err = db.ErrInvalidInput
			break
		}
		current, e := admin.Profile(r.Context(), h.store, identity.User, id, slug)
		if e != nil {
			err = e
			break
		}
		if current.DisplayName != f.SingleValue("profile_name") {
			err = db.ErrConflict
			break
		}
		upload, ok := f.Files["file"]
		if !ok {
			err = db.ErrInvalidInput
			break
		}
		result, e := admin.ImportHistory(r.Context(), h.store, h.imports, identity.User, h.musicBrainz, id, f.SingleValue("format"), upload.Path)
		summaryKey, importSummary := "admin.import.summary", "Processed: {{.Processed}}. Imported: {{.Imported}}. Duplicates: {{.Duplicates}}. Ignored: {{.Ignored}}. Errors: {{.Errors}}."
		values := map[string]any{"Processed": result.Processed, "Imported": result.Imported, "Duplicates": result.Duplicates, "Ignored": result.Ignored, "Errors": result.Errors}
		// Active imports acknowledge durable receipts before the worker writes history.
		if result.Active {
			summaryKey = "admin.import.activeSummary"
			importSummary = "Processed: {{.Processed}}. Pending: {{.Pending}}. Duplicates: {{.Duplicates}}. Ignored: {{.Ignored}}. Errors: {{.Errors}}."
			values["Pending"] = result.Pending
			// A replay can report conflicts counted after the original asynchronous admission.
			if result.IgnoredMBIDConflicts > 0 || result.IgnoredAliasConflicts > 0 || result.IgnoredAliasLimit > 0 || result.TruncatedFields > 0 || result.RejectedOversizedItems > 0 {
				summaryKey = "admin.import.activeAliasSummary"
				importSummary += " Alias conflicts skipped: {{.IgnoredAliasConflicts}}. Aliases skipped due to size: {{.IgnoredAliasLimit}}. Fields truncated: {{.TruncatedFields}}. Items rejected (over 10 KiB): {{.RejectedOversizedItems}}. MBID conflicts skipped: {{.IgnoredMBIDConflicts}}."
				values["IgnoredMBIDConflicts"] = result.IgnoredMBIDConflicts
				values["IgnoredAliasConflicts"] = result.IgnoredAliasConflicts
				values["IgnoredAliasLimit"] = result.IgnoredAliasLimit
				values["TruncatedFields"] = result.TruncatedFields
				values["RejectedOversizedItems"] = result.RejectedOversizedItems
			}
		}
		if e != nil {
			status := http.StatusInternalServerError
			// Active receipt storage failures can be retried after the writer recovers.
			var unavailable *ingest.ErrUnavailable
			switch {
			case errors.As(e, &unavailable):
				w.Header().Set("Retry-After", "1")
				status = http.StatusServiceUnavailable
			case errors.Is(e, importer.ErrInvalidFile), errors.Is(e, db.ErrInvalidInput):
				status = http.StatusBadRequest
			}
			detail := adminText(i18n.ViewOf(w), "admin.import.failed", "Import failed; some records may already be saved.")
			if errors.Is(e, importer.ErrPackageUpload) {
				// Nothing was saved: the package is refused before it is read (ISSUE-103).
				detail = adminText(i18n.ViewOf(w), "admin.import.packageUpload", "Image packages are not uploaded here. Copy the file to the server's import folder.")
			}
			// A wholly refused file saved no records; preserve its reason counters in the HTML replacement.
			if errors.Is(e, importer.ErrNothingAdmitted) {
				detail = e.Error()
			}
			if errors.Is(e, importer.ErrRequiredTextTooLarge) {
				detail = adminText(i18n.ViewOf(w), "admin.import.requiredTextTooLarge", importer.ErrRequiredTextTooLarge.Error())
			}
			h.render(w, status, view{Error: detail + " " + adminFormat(i18n.ViewOf(w), summaryKey, importSummary, values), Profile: current})
			return
		}
		h.putNoticeData(identity.SessionID, id, summaryKey, importSummary, values)
		http.Redirect(w, r, target, http.StatusSeeOther) //nolint:gosec // AccountTabURL built the target
		return
	case "delete":
		if !fields(f, "profile_slug", "display_name", "listen_count", "confirm") || f.SingleValue("confirm") != "1" {
			err = db.ErrInvalidInput
			break
		}
		var count int64
		count, err = strconv.ParseInt(f.SingleValue("listen_count"), 10, 64)
		if err != nil || count < 0 {
			err = db.ErrInvalidInput
			break
		}
		err = admin.DeleteProfile(r.Context(), h.store, h.imageCache, h.reconciliationRoot, identity.User, id, slug, f.SingleValue("display_name"), count)
		if err == nil {
			// A confirmed self-deletion revokes the account's sessions in the store.
			if profile.UserID == identity.User.ID {
				adminweb.ClearSessionCookie(w, r)
				adminweb.ClearPreauth(w, r)
			} else {
				h.putNotice(identity.SessionID, 0, "Profile deleted; the shared catalog remains.")
			}
			http.Redirect(w, r, "/admin", http.StatusSeeOther)
			return
		}
	case "save":
		if err = h.saveProfile(w, r, identity, f, profile, self); err == nil {
			return
		}
	case "avatar", "avatar-clear":
		if !fields(f, "profile_slug", "icon", "image", "color") {
			err = db.ErrInvalidInput
			break
		}
		imageFile, e := openImage(f)
		err = e
		if err != nil {
			break
		}
		if imageFile != nil {
			defer imageFile.Close()
		}
		icon := f.SingleValue("icon")
		if operation == "avatar-clear" {
			if imageFile != nil {
				err = db.ErrInvalidInput
				break
			}
			icon = ""
		}
		var image io.ReadSeeker
		if imageFile != nil {
			image = imageFile
		}
		// The avatar form always sends the colour (empty means the theme colour); "Use initials" sends none and keeps it.
		var color *string
		if values, sent := f.Values["color"]; sent && len(values) == 1 {
			color = &values[0]
		}
		_, err = admin.SetAvatar(r.Context(), h.store, h.imageCache, identity.User, id, slug, icon, image, color)
	case "keys/create":
		if !fields(f, "profile_slug", "label") {
			err = db.ErrInvalidInput
			break
		}
		_, err = admin.CreateKey(r.Context(), h.store, identity.User, id, slug, f.SingleValue("label"))
	case "relay/save", "relay/test", "relay/disable", "relay/remove":
		var done bool
		if done, err = h.relayAction(w, r, identity, f, profile, operation, self); done {
			return
		}
	default:
		kp := strings.Split(operation, "/")
		if len(kp) != 3 || kp[0] != "keys" {
			textError(w, "item not found", http.StatusNotFound)
			return
		}
		var key int32
		key, err = parseID(kp[1])
		if err != nil {
			break
		}
		if kp[2] == "label" && fields(f, "profile_slug", "label") {
			err = admin.RenameKey(r.Context(), h.store, identity.User, id, slug, key, f.SingleValue("label"))
		} else if kp[2] == "revoke" && fields(f, "profile_slug", "confirm") && f.SingleValue("confirm") == "1" {
			err = admin.RevokeKey(r.Context(), h.store, identity.User, id, slug, key)
		} else {
			err = db.ErrInvalidInput
		}
	}
	fragment := card != "" && adminweb.FragmentRequested(r)
	if err != nil {
		if status, message := errorMessage(err); fragment && status != http.StatusUnauthorized && status != http.StatusForbidden && status != http.StatusNotFound {
			// The error is shown inside the affected card; the profile is read again for its values.
			if fresh, e := h.store.GetListeningProfileByID(r.Context(), id); e == nil {
				st := accountState{Card: card, Error: localMessage(i18n.ViewOf(w), message)}
				h.renderProfileTab(w, r, identity, fresh, cardTab[card], self, st, status, card)
				return
			}
		}
		h.fail(w, err)
		return
	}
	h.putNotice(identity.SessionID, id, relayNotice(operation))
	if fragment {
		// Only the card is returned; its notice moves from the pending store into the card.
		if fresh, e := h.store.GetListeningProfileByID(r.Context(), id); e == nil {
			st := accountState{Card: card, Notice: h.takeNotice(identity.SessionID, id, i18n.ViewOf(w))}
			h.renderProfileTab(w, r, identity, fresh, cardTab[card], self, st, http.StatusOK, card)
			return
		}
	}
	http.Redirect(w, r, target, http.StatusSeeOther) //nolint:gosec // AccountTabURL built the target
}
