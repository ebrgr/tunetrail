package adminui

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/adminweb"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/ebrgr/tunetrail/internal/webassets"
	"github.com/google/uuid"
)

// absenceReconsultLimit bounds one explicit reconsult batch, matching the review batches.
const absenceReconsultLimit = 25

// healthProfile resolves the explicit profile or defaults to the session owner's profile.
func (h *Handler) healthProfile(r *http.Request, actor *models.User, profiles []models.ListeningProfile) (*models.ListeningProfile, error) {
	if raw := r.URL.Query().Get("profile"); raw != "" {
		id, err := parseID(raw)
		if err != nil {
			return nil, err
		}
		return admin.AuthorizeProfile(r.Context(), h.store, actor, id)
	}
	profile := webassets.OwnProfile(actor, profiles)
	if profile == nil && len(profiles) > 0 && admin.AuthorizeAction(actor, admin.ManageAccounts, nil) == nil {
		profile = &profiles[0]
	}
	if profile == nil {
		return nil, db.ErrNotFound
	}
	return admin.AuthorizeProfile(r.Context(), h.store, actor, profile.ID)
}

// healthPage authenticates and authorizes the profile before reading any diagnostics.
func (h *Handler) healthPage(w http.ResponseWriter, r *http.Request) {
	identity, err := adminweb.SessionIdentity(r, h.store)
	if r.Method == http.MethodGet && errors.Is(err, admin.ErrUnauthorized) && r.Header.Get("Authorization") == "" {
		h.loginPage(w, r, "")
		return
	}
	if err != nil {
		h.fail(w, err)
		return
	}
	profiles, err := h.store.ListListeningProfiles(r.Context())
	if err != nil {
		h.fail(w, err)
		return
	}
	profile, err := h.healthProfile(r, identity.User, profiles)
	if err != nil {
		h.failForSession(w, r, identity, err)
		return
	}
	if r.Method == http.MethodPost {
		h.mutateHealth(w, r, identity, profile.ID)
		return
	}
	token, err := h.csrf.SessionToken(identity)
	if err != nil {
		h.fail(w, err)
		return
	}
	// Both entry points retain profile authorization; unresolved receipts are read-only.
	if raw, receipt := r.URL.Query().Get("metadata_review"), r.URL.Query().Get("metadata_receipt"); raw != "" || receipt != "" {
		var review db.MetadataReview
		if receipt != "" {
			review, err = h.store.MetadataReceiptReview(r.Context(), profile.ID, receipt)
		} else {
			var item db.EnrichmentAbsenceRef
			item, err = metadataReviewRef(raw)
			if err == nil {
				review, err = h.store.MetadataReview(r.Context(), profile.ID, item)
			}
		}
		if err != nil {
			h.failForSession(w, r, identity, err)
			return
		}
		h.render(w, http.StatusOK, view{Health: &db.IngestHealth{}, MetadataReview: &review, HealthContext: true, Action: fmt.Sprintf("/admin/health/metadata?profile=%d", profile.ID), Back: fmt.Sprintf("/admin/health?profile=%d&tab=metadata#health-absences", profile.ID), Profile: profile, User: identity.User, CSRF: token, Nav: h.navigation(r, identity, profile, "health")})
		return
	}
	// ISSUE-308: the Images tab covers the shared catalog and skips the profile diagnostics.
	if r.URL.Query().Get("tab") == healthImagesTab {
		h.healthImages(w, r, identity, profile)
		return
	}
	// The store clamps the page to the current queue after concurrent changes.
	page := 1
	if raw := r.URL.Query().Get("review_page"); raw != "" {
		page, err = strconv.Atoi(raw)
		if err != nil || page < 1 {
			h.fail(w, db.ErrInvalidInput)
			return
		}
	}
	sourcePage := 1
	if raw := r.URL.Query().Get("source_page"); raw != "" {
		// Parse into 32 bits so converting a page to an offset cannot overflow.
		requested, parseErr := strconv.ParseInt(raw, 10, 32)
		if parseErr != nil || requested < 1 {
			h.fail(w, db.ErrInvalidInput)
			return
		}
		sourcePage = int(requested)
	}
	health, err := h.store.IngestHealth(r.Context(), profile.ID, page, sourcePage)
	if err != nil {
		h.fail(w, err)
		return
	}
	// The absence listing has its own page so reconsulting never reshuffles the other sections.
	absencePage := 1
	if raw := r.URL.Query().Get("absence_page"); raw != "" {
		requested, parseErr := strconv.ParseInt(raw, 10, 32)
		if parseErr != nil || requested < 1 {
			h.fail(w, db.ErrInvalidInput)
			return
		}
		absencePage = int(requested)
	}
	absences, err := h.store.EnrichmentAbsences(r.Context(), profile.ID, absencePage)
	if err != nil {
		h.fail(w, err)
		return
	}
	progress, err := h.store.EnrichmentProgress(r.Context(), profile.ID)
	if err != nil {
		h.fail(w, err)
		return
	}
	// Apply the Inbox filters only after authorizing the selected profile.
	days := 1
	switch r.URL.Query().Get("days") {
	case "", "1":
	case "7":
		days = 7
	case "30":
		days = 30
	default:
		h.fail(w, db.ErrInvalidInput)
		return
	}
	key := r.URL.Query().Get("key")
	var selected int64
	if key != "" {
		selected, err = strconv.ParseInt(key, 10, 64)
		if err != nil || selected < -1 || strconv.FormatInt(selected, 10) != key {
			h.fail(w, db.ErrInvalidInput)
			return
		}
	}
	now := h.now()
	groups, err := h.store.IngestInbox(r.Context(), profile.ID, nil, now.Add(-time.Duration(days)*24*time.Hour), now)
	if err != nil {
		h.fail(w, err)
		return
	}
	// Filter the indexed health_client grouping without inspecting arbitrary snapshot fields.
	client := r.URL.Query().Get("client")
	var inbox, keys, clients []db.IngestInboxGroup
	seenClients := make(map[string]bool)
	var metadataIssues int64
	for _, group := range groups {
		if group.Client != "" && !seenClients[group.Client] {
			clients = append(clients, group)
			seenClients[group.Client] = true
		}
		if len(keys) == 0 || keys[len(keys)-1].Key != group.Key {
			keys = append(keys, group)
		}
		if (key == "" || selected == group.Key) && (client == "" || client == group.Client) {
			inbox = append(inbox, group)
			// Match the Inbox window and key filter using the existing group totals.
			metadataIssues += group.Missing + group.Incomplete
		}
	}
	// A receipt link from another section opens its individual confirmation.
	discardTarget := r.URL.Query().Get("discard_receipt")
	discardPage := 1
	if raw := r.URL.Query().Get("discard_page"); raw != "" && discardTarget == "" {
		discardPage, err = strconv.Atoi(raw)
		if err != nil {
			h.fail(w, db.ErrInvalidInput)
			return
		}
	}
	discard, err := h.store.IngestDiscardPreview(r.Context(), profile.ID, discardTarget, discardPage)
	if err != nil {
		h.failHealthDiscard(w, r, identity, err)
		return
	}
	if admin.AuthorizeAction(identity.User, admin.ManageAccounts, nil) != nil {
		profiles = nil
	}
	// ISSUE-294: logs are server-wide, so only administrators see their summary.
	var serverLogs *logCounts
	if admin.AuthorizeAction(identity.User, admin.ManageServer, nil) == nil {
		errorCount, warningCount := h.logRing.CountSince(h.now().Add(-time.Hour))
		serverLogs = &logCounts{Errors: errorCount, Warnings: warningCount}
	}
	h.render(w, http.StatusOK, view{
		Tab: healthTab(r),
		// Only catalog managers see the Images tab (ISSUE-308).
		CatalogAccess: admin.AuthorizeAction(identity.User, admin.ManageCatalog, nil) == nil,
		ServerLogs:    serverLogs,
		Nav:           h.navigation(r, identity, profile, "health"), Health: &health, Absences: &absences, Enrichment: &progress,
		Profile: profile, Profiles: profiles, User: identity.User, CSRF: token,
		Discard: discard, DiscardTarget: discardTarget,
		InboxClients: clients, InboxClient: client, Inbox: inbox, InboxKeys: keys, InboxDays: days, InboxKey: key, InboxMetadataIssues: metadataIssues,
	})
}

// mutateHealth accepts session-bound forms for the already authorized profile.
func (h *Handler) mutateHealth(w http.ResponseWriter, r *http.Request, identity admin.Identity, profile int32) {
	// Metadata reviews submit multiple entity levels in one protected form.
	limits := adminweb.FormLimits{MaxBytes: 8192, TempDir: h.tempDir}
	if r.URL.Path == "/admin/health/metadata" {
		limits.MaxBytes = 64 << 10
		limits.MaxFields = 130
	}
	form, err := h.csrf.ParseSessionForm(w, r, identity, limits)
	if err != nil {
		h.fail(w, err)
		return
	}
	defer form.Close()
	anchor := "health-review"
	switch r.URL.Path {
	case healthImagesAction:
		h.refetchFromHealth(w, r, identity, profile, form)
		return
	case "/admin/health/metadata":
		item, parseErr := metadataReviewRef(form.SingleValue("item"))
		if parseErr != nil {
			h.fail(w, parseErr)
			return
		}
		// Original fingerprints express edit intent only; authorization is checked independently.
		current, readErr := h.store.MetadataReview(r.Context(), profile, item)
		if readErr != nil {
			h.failForSession(w, r, identity, readErr)
			return
		}
		// Native search returns reviewed suggestions in the same shared component.
		if form.SingleValue("operation") == "search" {
			review, searchErr := h.store.SearchMetadataReview(r.Context(), profile, item, form.SingleValue("provider"), form.SingleValue("query"))
			if searchErr != nil {
				h.failForSession(w, r, identity, searchErr)
				return
			}
			token, tokenErr := h.csrf.SessionToken(identity)
			if tokenErr != nil {
				h.fail(w, tokenErr)
				return
			}
			authorized, profileErr := h.store.GetListeningProfileByID(r.Context(), profile)
			if profileErr != nil {
				h.fail(w, profileErr)
				return
			}
			h.render(w, http.StatusOK, view{Health: &db.IngestHealth{}, MetadataReview: &review, HealthContext: true, Profile: authorized, User: identity.User, CSRF: token, Action: fmt.Sprintf("/admin/health/metadata?profile=%d", profile), Back: fmt.Sprintf("/admin/health?profile=%d&tab=metadata#health-absences", profile), Nav: h.navigation(r, identity, authorized, "health")})
			return
		}
		allowed := map[string]db.MetadataReviewField{}
		for _, field := range current.Fields {
			allowed[fmt.Sprintf("%s:%d:%s", field.Entity.Kind, field.Entity.ID, field.Kind)] = field
		}
		var edited []db.MetadataReviewField
		for name := range form.Values {
			if name == "csrf_token" || name == "item" || strings.HasPrefix(name, "original:") {
				continue
			}
			parts := strings.Split(name, ":")
			if len(parts) != 3 {
				h.fail(w, db.ErrInvalidInput)
				return
			}
			ref, parseErr := metadataReviewRef(parts[0] + ":" + parts[1])
			if parseErr != nil {
				h.fail(w, parseErr)
				return
			}
			initial, exists := allowed[name]
			if !exists {
				h.fail(w, db.ErrNotFound)
				return
			}
			value := form.SingleValue(name)
			original := form.SingleValue("original:" + name)
			if original == "" {
				original = initial.Original
			}
			if original == db.MetadataReviewFingerprint(parts[2], value) {
				continue
			}
			edited = append(edited, db.MetadataReviewField{Entity: ref, Kind: parts[2], Value: value})
		}
		err = h.store.SaveManualMetadata(r.Context(), profile, item, edited)
		anchor = "health-absences"
	case "/admin/health/discard":
		if !fields(form, "receipt", "digest", "confirm") || form.SingleValue("confirm") != "1" {
			h.fail(w, db.ErrInvalidInput)
			return
		}
		anchor = "health-discard"
		// The store revalidates the confirmed versions against this authorized profile.
		receipt := form.SingleValue("receipt")
		err = h.store.DiscardIngestPending(r.Context(), profile, identity.User.ID, receipt, form.SingleValue("digest"))
		if receipt == "" && errors.Is(err, db.ErrConflict) {
			const message = "The eligible receipts changed. Completed batches stay discarded. Reload the page to review the remaining receipts."
			textError(w, adminFormat(i18n.ViewOf(w), "admin.health.discard_conflict", message, nil), http.StatusConflict)
			return
		}
		if err != nil {
			h.failHealthDiscard(w, r, identity, err)
			return
		}
	case "/admin/health/review-setting":
		enabled := form.SingleValue("enabled")
		if !fields(form, "enabled") || (enabled != "1" && enabled != "0") {
			h.fail(w, db.ErrInvalidInput)
			return
		}
		err = h.store.SetIngestReview(r.Context(), profile, enabled == "1")
	case "/admin/health/review":
		receipt, receiptErr := uuid.Parse(form.SingleValue("receipt"))
		version, versionErr := strconv.ParseInt(form.SingleValue("version"), 10, 64)
		if receiptErr != nil || versionErr != nil || !fields(form, "receipt", "version", "decision", "candidate") {
			h.fail(w, db.ErrInvalidInput)
			return
		}
		err = h.store.ResolveIngestReview(r.Context(), profile, identity.User.ID, db.IngestReviewDecision{
			Receipt: receipt.String(), Version: version, Value: form.SingleValue("decision"), Candidate: form.SingleValue("candidate"),
		})
	case "/admin/health/review-batch":
		if !fields(form, "decision", "digest") {
			h.fail(w, db.ErrInvalidInput)
			return
		}
		// The account ID always comes from the authorized session.
		err = h.store.ResolveIngestReviewBatch(r.Context(), profile, identity.User.ID, form.SingleValue("decision"), form.SingleValue("digest"))
	case "/admin/health/reprocess":
		receipt, parseErr := uuid.Parse(form.SingleValue("receipt"))
		if parseErr != nil || !fields(form, "receipt") {
			h.fail(w, db.ErrInvalidInput)
			return
		}
		anchor = "health-failures"
		err = h.store.ReprocessIngest(r.Context(), profile, identity.User.ID, receipt.String())
	case "/admin/health/reprocess-all":
		requested, parseErr := parseID(form.SingleValue("profile"))
		if parseErr != nil || !fields(form, "profile") {
			h.fail(w, db.ErrInvalidInput)
			return
		}
		anchor = "health-failures"
		// A form rendered for another profile must not reprocess this queue.
		if requested == profile {
			err = h.store.ReprocessAllIngest(r.Context(), profile, identity.User.ID)
		}
	case "/admin/health/reconsult":
		// Each checked row submits one "absence-<kind>-<id>" field; the form parser rejects
		// repeated names, so the entity identity rides in the name and keeps selection native.
		var items []db.EnrichmentAbsenceRef
		for name, values := range form.Values {
			rest, ok := strings.CutPrefix(name, "absence-")
			if !ok || len(values) != 1 || values[0] != "1" {
				continue
			}
			kind, idText, ok := strings.Cut(rest, "-")
			if !ok {
				h.fail(w, db.ErrInvalidInput)
				return
			}
			id, parseErr := strconv.ParseInt(idText, 10, 64)
			ref := db.EnrichmentAbsenceRef{Kind: db.EnrichmentAbsenceKind(kind)}
			if parseErr != nil || id <= 0 || !ref.Kind.Valid() || strconv.FormatInt(id, 10) != idText {
				h.fail(w, db.ErrInvalidInput)
				return
			}
			ref.ID = id
			items = append(items, ref)
		}
		if len(items) == 0 || len(items) > absenceReconsultLimit {
			h.fail(w, db.ErrInvalidInput)
			return
		}
		anchor = "health-absences"
		err = h.store.ReconsultEnrichmentAbsences(r.Context(), profile, items)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if err != nil {
		h.failForSession(w, r, identity, err)
		return
	}
	// Mutations return to the document tab that owns the affected section.
	http.Redirect(w, r, fmt.Sprintf("/admin/health?profile=%d&tab=%s#%s", profile, healthAnchorTab(anchor), anchor), http.StatusSeeOther)
}

// healthReceiptReview carries the authorized profile into the shared native GET button.
func healthReceiptReview(receipt string, root view) any {
	return struct {
		Receipt string
		Root    view
	}{receipt, root}
}

// healthTab selects a document tab and keeps old pagination/filter URLs useful.
func healthTab(r *http.Request) string {
	switch tab := r.URL.Query().Get("tab"); tab {
	case "quality", "reviews", "metadata", "deliveries":
		return tab
	}
	for _, key := range []string{"discard_receipt", "discard_page", "source_page", "key", "client", "days"} {
		if r.URL.Query().Has(key) {
			return "deliveries"
		}
	}
	if r.URL.Query().Has("absence_page") {
		return "metadata"
	}
	if r.URL.Query().Has("review_page") {
		return "reviews"
	}
	return "quality"
}

// healthAnchorTab maps mutation destinations to their stable document tab.
func healthAnchorTab(anchor string) string {
	switch anchor {
	case "health-absences", "health-enrichment":
		return "metadata"
	case "health-discard", "health-receipts", "health-relay", "health-sources":
		return "deliveries"
	default:
		return "reviews"
	}
}

// failHealthDiscard gives linked receipts the same guidance as the confirmation.
func (h *Handler) failHealthDiscard(w http.ResponseWriter, r *http.Request, identity admin.Identity, err error) {
	if errors.Is(err, db.ErrIngestDiscardListen) {
		const message = "Use listen deletion for receipts linked to a listen."
		textError(w, adminFormat(i18n.ViewOf(w), "admin.health.discard_linked", message, nil), http.StatusConflict)
		return
	}
	h.failForSession(w, r, identity, err)
}

// metadataReviewRef parses a bounded entity discriminator; store visibility checks fail closed.
func metadataReviewRef(raw string) (db.EnrichmentAbsenceRef, error) {
	kind, id, ok := strings.Cut(raw, ":")
	ref := db.EnrichmentAbsenceRef{Kind: db.EnrichmentAbsenceKind(kind)}
	n, err := strconv.ParseInt(id, 10, 64)
	if !ok || err != nil || n <= 0 || !ref.Kind.Valid() {
		return ref, db.ErrInvalidInput
	}
	ref.ID = n
	return ref, nil
}
