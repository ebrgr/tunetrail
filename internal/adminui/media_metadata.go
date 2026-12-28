package adminui

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/adminweb"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/ebrgr/tunetrail/internal/webassets"
)

type mediaMetadataView struct {
	HealthContext                         bool
	Nav                                   webassets.Nav
	Locale                                *i18n.View
	Profile                               *models.ListeningProfile
	MetadataReview                        db.MetadataReview
	CSRF, Submission, Action, Back, Error string
}

// mediaMetadata edits only heard entities in the route's authorized profile, never the shared catalog.
func (h *Handler) mediaMetadata(w http.ResponseWriter, r *http.Request, parts []string) {
	profile, err := h.store.GetListeningProfile(r.Context(), parts[0])
	if err != nil {
		h.fail(w, err)
		return
	}
	identity, authErr := adminweb.SessionIdentity(r, h.store)
	// Protected profiles remain undiscoverable to visitors and unrelated accounts.
	if profile.RequireLogin && admin.AuthorizeAction(identity.User, admin.ReadListening, profile) != nil {
		h.fail(w, db.ErrNotFound)
		return
	}
	if authErr != nil {
		h.fail(w, authErr)
		return
	}
	if err = admin.AuthorizeAction(identity.User, admin.ManageProfile, profile); err != nil {
		h.failForSession(w, r, identity, err)
		return
	}
	kind := parts[2]
	if kind == "album" {
		kind = "release"
	}
	item, err := metadataReviewRef(kind + ":" + parts[3])
	if err != nil {
		h.fail(w, err)
		return
	}
	review, err := h.store.MetadataReview(r.Context(), profile.ID, item)
	if err != nil {
		h.failForSession(w, r, identity, err)
		return
	}
	back := fmt.Sprintf("/%s/%s/%s", profile.Slug, parts[2], parts[3])
	status := http.StatusOK
	message := ""
	switch r.Method {
	case http.MethodGet:
	case http.MethodPost:
		form, parseErr := h.csrf.ParseSessionForm(w, r, identity, adminweb.FormLimits{MaxBytes: 64 << 10, MaxFields: 132, TempDir: h.tempDir})
		if parseErr != nil {
			h.fail(w, parseErr)
			return
		}
		defer form.Close()
		if err = h.consumeSubmission(identity.SessionID, form.SingleValue("submission_token")); err != nil {
			h.fail(w, err)
			return
		}
		// Search and Save share authorization and CSRF, but search never writes metadata.
		if form.SingleValue("operation") == "search" {
			review, err = h.store.SearchMetadataReview(r.Context(), profile.ID, item, form.SingleValue("provider"), form.SingleValue("query"))
			if err != nil {
				h.failForSession(w, r, identity, err)
				return
			}
			break
		}
		edited, parseErr := mediaMetadataEdits(form, review)
		if parseErr != nil {
			h.fail(w, parseErr)
			return
		}
		err = h.store.SaveManualMetadata(r.Context(), profile.ID, item, edited)
		if err == nil {
			http.Redirect(w, r, back, http.StatusSeeOther) //nolint:gosec // built from the profile slug and the validated item route
			return
		}
		if !errors.Is(err, db.ErrInvalidInput) {
			h.failForSession(w, r, identity, err)
			return
		}
		status, message = http.StatusBadRequest, adminText(i18n.ViewOf(w), "metadata.edit_invalid", "Check the dates and country code, then save again.")
		// Preserve rejected input and its original fingerprints for a native form retry.
		for i := range review.Groups {
			for j := range review.Groups[i].Fields {
				field := &review.Groups[i].Fields[j]
				name := fmt.Sprintf("%s:%d:%s", field.Entity.Kind, field.Entity.ID, field.Kind)
				if values, ok := form.Values[name]; ok {
					field.Value = values[0]
					field.Original = form.SingleValue("original:" + name)
				}
			}
		}
	default:
		w.Header().Set("Allow", "GET, POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	token, err := h.csrf.SessionToken(identity)
	if err != nil {
		h.fail(w, err)
		return
	}
	submission, err := h.newSubmission(identity.SessionID)
	if err != nil {
		h.fail(w, err)
		return
	}
	v := mediaMetadataView{Nav: h.navigation(r, identity, profile, ""), Locale: i18n.ViewOf(w), Profile: profile, MetadataReview: review, CSRF: token, Submission: submission, Action: r.URL.Path, Back: back, Error: message}
	tmpl, err := h.adminTemplate(v.Locale)
	var output strings.Builder
	if err == nil {
		err = tmpl.ExecuteTemplate(&output, "admin/media-metadata", v)
	}
	if err != nil {
		h.fail(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	// A disconnected response cannot be retried after committing the buffered document.
	_, _ = w.Write([]byte(output.String()))
}

// mediaMetadataEdits follows REVIEW fingerprints: unchanged prefilled fields never become manual.
func mediaMetadataEdits(form *adminweb.PreparedForm, review db.MetadataReview) ([]db.MetadataReviewField, error) {
	allowed := map[string]db.MetadataReviewField{}
	for _, field := range review.Fields {
		allowed[fmt.Sprintf("%s:%d:%s", field.Entity.Kind, field.Entity.ID, field.Kind)] = field
	}
	var edited []db.MetadataReviewField
	for name := range form.Values {
		if name == "csrf_token" || name == "submission_token" || name == "item" {
			continue
		}
		key := strings.TrimPrefix(name, "original:")
		field, ok := allowed[key]
		if !ok {
			return nil, db.ErrNotFound
		}
		if key != name {
			continue
		}
		original := form.SingleValue("original:" + name)
		if original == "" {
			return nil, db.ErrInvalidInput
		}
		value := form.SingleValue(name)
		if original != db.MetadataReviewFingerprint(field.Kind, value) {
			field.Value = value
			edited = append(edited, field)
		}
	}
	return edited, nil
}
