package adminui

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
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

type catalogReviewView struct {
	Nav                           webassets.Nav
	Locale                        *i18n.View
	Profile                       *models.ListeningProfile
	RouteID                       int32
	Kind, CSRF, Token, ReturnPath string
	Plan                          db.CatalogPlan
	Dialog                        bool
	Personal                      *db.ProfileDeletePlan
	Submission                    string
}

// reviewCatalog only reads data and issues a short-lived confirmation bound to the session and route.
func (h *Handler) reviewCatalog(w http.ResponseWriter, r *http.Request, identity admin.Identity, p *models.ListeningProfile, kind string, id int32) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		h.fail(w, db.ErrInvalidInput)
		return
	}
	// Fragment markers are transport context, never part of the destructive plan.
	partial := q.Get("partial")
	if partial != "" {
		if partial != "1" || len(q["partial"]) != 1 {
			h.fail(w, db.ErrInvalidInput)
			return
		}
		q.Del("partial")
		if !dialogRequested(r) {
			http.Redirect(w, r, (&url.URL{Path: r.URL.Path, RawQuery: q.Encode()}).RequestURI(), http.StatusSeeOther)
			return
		}
	}
	for k, v := range q {
		if len(v) != 1 || (k != "action" && k != "to" && k != "reverse" && k != "replace_image" && k != "clear_mbid") {
			h.fail(w, db.ErrInvalidInput)
			return
		}
	}
	request := db.CatalogPlan{Action: q.Get("action"), Kind: kind, From: id}
	if request.Action == "merge" {
		request.To, err = parseID(q.Get("to"))
		if err != nil {
			h.fail(w, err)
			return
		}
		reverse := q.Get("reverse")
		if reverse != "" && reverse != "1" {
			h.fail(w, db.ErrInvalidInput)
			return
		}
		if reverse == "1" {
			request.From, request.To = request.To, request.From
		}
		replace := q.Get("replace_image")
		if replace != "" && replace != "1" {
			h.fail(w, db.ErrInvalidInput)
			return
		}
		request.ReplaceImage = replace == "1"
		// ISSUE-243: a corrected MBID owned by another recording is merged after clearing this one.
		clear := q.Get("clear_mbid")
		if clear != "" && clear != "1" && clear != "destination" {
			h.fail(w, db.ErrInvalidInput)
			return
		}
		request.ClearSourceMBID = clear == "1"
		// Destination cleanup preserves an album-to-standalone review direction.
		request.ClearDestinationMBID = clear == "destination"
	} else if request.Action == "split" && !q.Has("to") && !q.Has("reverse") && !q.Has("replace_image") && !q.Has("clear_mbid") {
		// ISSUE-243: one standalone occurrence leaves its shared recording.
	} else {
		h.fail(w, db.ErrInvalidInput)
		return
	}
	store, ok := h.store.(admin.CatalogMutationStore)
	if !ok {
		h.fail(w, fmt.Errorf("catalog operations unavailable"))
		return
	}
	plan, err := admin.PreviewCatalogMutation(r.Context(), store, identity.User, request)
	if err != nil {
		h.fail(w, err)
		return
	}
	token, err := uuid.NewRandom()
	if err != nil {
		h.fail(w, err)
		return
	}
	csrf, err := h.csrf.SessionToken(identity)
	if err != nil {
		h.fail(w, err)
		return
	}
	h.mu.Lock()
	now := time.Now()
	for k, v := range h.catalogPlans {
		if now.After(v.Expires) {
			delete(h.catalogPlans, k)
		}
	}
	if len(h.catalogPlans) >= 256 {
		h.mu.Unlock()
		h.fail(w, fmt.Errorf("too many pending reviews"))
		return
	}
	h.catalogPlans[token] = pendingCatalogPlan{Session: identity.SessionID, ProfileID: p.ID, ProfileSlug: p.Slug, RouteID: id, Kind: kind, Plan: plan, Expires: now.Add(10 * time.Minute)}
	h.mu.Unlock()
	view := catalogReviewView{Nav: h.navigation(r, identity, p, ""), Dialog: partial == "1", Locale: i18n.ViewOf(w), Profile: p, RouteID: id, Kind: kind, CSRF: csrf, Token: token.String(), Plan: plan, ReturnPath: fmt.Sprintf("/%s/manage/%s/%d", url.PathEscape(p.Slug), kind, id) + "/" + returnTask(request.Action)}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	var out strings.Builder
	tmpl, err := h.adminTemplate(view.Locale)
	if err == nil {
		name := "admin/catalog-review"
		if partial == "1" {
			name = "manage/review"
			w.Header().Set("X-TuneTrail-Fragment", "review")
		}
		err = tmpl.ExecuteTemplate(&out, name, view)
	}
	if err != nil {
		h.fail(w, err)
		return
	}
	_, _ = io.WriteString(w, out.String())
}

// confirmCatalog consumes a reviewed plan and revalidates it in the same database transaction as the mutation.
func (h *Handler) confirmCatalog(w http.ResponseWriter, r *http.Request, identity admin.Identity, p *models.ListeningProfile, kind string, id int32) {
	form, err := h.csrf.ParseSessionForm(w, r, identity, adminweb.FormLimits{MaxBytes: 8192, TempDir: h.tempDir})
	if err != nil {
		h.fail(w, err)
		return
	}
	defer form.Close()
	if !fields(form, "profile_id", "profile_slug", "plan", "confirm") || form.SingleValue("confirm") != "1" || form.SingleValue("profile_id") != strconv.FormatInt(int64(p.ID), 10) || form.SingleValue("profile_slug") != p.Slug {
		h.fail(w, db.ErrInvalidInput)
		return
	}
	token, err := uuid.Parse(form.SingleValue("plan"))
	if err != nil {
		h.fail(w, db.ErrInvalidInput)
		return
	}
	h.mu.Lock()
	review, ok := h.catalogPlans[token]
	if ok && review.Session == identity.SessionID && review.ProfileID == p.ID && review.ProfileSlug == p.Slug && review.RouteID == id && review.Kind == kind {
		delete(h.catalogPlans, token)
	} else {
		ok = false
	}
	h.mu.Unlock()
	if !ok || time.Now().After(review.Expires) {
		h.fail(w, db.ErrConflict)
		return
	}
	// A personal plan never reaches the global catalog mutation path.
	if review.Personal != nil {
		h.confirmProfileDelete(w, r, identity, p, form, *review.Personal)
		return
	}
	store, ok := h.store.(admin.CatalogMutationStore)
	if !ok {
		h.fail(w, fmt.Errorf("catalog operations unavailable"))
		return
	}
	if err = admin.ApplyCatalogMutation(r.Context(), store, identity.User, review.Plan); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			err = db.ErrConflict
		}
		h.fail(w, err)
		return
	}
	// A merge keeps its reviewed destination, including when the direction was reversed.
	target := "/" + url.PathEscape(p.Slug)
	if review.Plan.Action == "merge" {
		target = h.mediaDestination(r.Context(), p, kind, review.Plan.To)
	} else if review.Plan.Action == "split" {
		target = h.mediaDestination(r.Context(), p, kind, review.Plan.From)
	}
	// The client navigates only after the reviewed mutation succeeds.
	if dialogRequested(r) {
		w.Header().Set("X-TuneTrail-Navigate", target)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// returnTask names the editor task a cancelled review returns to; a split starts from the editor.
func returnTask(action string) string {
	if action == "split" {
		return "edit"
	}
	return action
}
