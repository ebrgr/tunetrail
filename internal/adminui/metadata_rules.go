package adminui

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/adminweb"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/ebrgr/tunetrail/internal/webassets"
)

// Fixed messages of a refused rule form; their keys live in adminMessages (ISSUE-193).
const (
	msgRuleInvalid = "Check the rule. Text is required, up to 200 characters. A replacement is used only to replace an exact value or in a regular expression, which must be valid and must not match empty text."
	msgRuleLimit   = "The server already has the maximum number of rules. Delete one before adding another."
)

// ruleRow is one rule with its place in the order.
type ruleRow struct {
	ingest.Rule
	Number      int
	First, Last bool
}

// ruleStep names the rule of a preview step by its number in the list.
type ruleStep struct {
	ruleRow
	Ignored bool
}

type rulePreviewItem struct {
	db.RulePreviewItem
	Applied []ruleStep
}

// rulesPage is the data of the metadata rules section of the server configuration (ISSUE-270).
type rulesPage struct {
	Rules   []ruleRow
	Clients []string
	Max     int
	// Draft keeps what was typed in a refused form for a new rule.
	Draft ingest.Rule
	// Preview is nil unless one was asked for. Included is the number of the rule added to the active
	// ones, or zero.
	Preview  *db.RulePreview
	Included int
	Items    []rulePreviewItem
}

// rulesState carries the preview to show and the draft of a refused form.
type rulesState struct {
	Preview string
	Draft   ingest.Rule
}

// rulesPage reads the server rules and, when asked, simulates them without writing.
func (h *Handler) rulesPage(ctx context.Context, actor *models.User, st rulesState) (*rulesPage, error) {
	rules, clients, err := admin.MetadataRules(ctx, h.store, actor)
	if err != nil {
		return nil, err
	}
	page := &rulesPage{Clients: clients, Max: ingest.MaxRules, Draft: st.Draft}
	numbers := make(map[int64]ruleRow, len(rules))
	for i, rule := range rules {
		row := ruleRow{Rule: rule, Number: i + 1, First: i == 0, Last: i == len(rules)-1}
		page.Rules = append(page.Rules, row)
		numbers[rule.ID] = row
	}
	if st.Preview == "" {
		return page, nil
	}
	var include int64
	if st.Preview != "active" {
		include, err = strconv.ParseInt(st.Preview, 10, 64)
		if err != nil || include <= 0 {
			return nil, db.ErrInvalidInput
		}
	}
	preview, err := admin.PreviewMetadataRules(ctx, h.store, actor, include)
	if err != nil {
		return nil, err
	}
	page.Preview, page.Included = &preview, numbers[include].Number
	for _, item := range preview.Items {
		shown := rulePreviewItem{RulePreviewItem: item}
		for _, step := range item.Steps {
			row := numbers[step.Rule.ID]
			row.Rule = step.Rule
			shown.Applied = append(shown.Applied, ruleStep{ruleRow: row, Ignored: step.Ignored})
		}
		page.Items = append(page.Items, shown)
	}
	return page, nil
}

// serverRulesPage shows the rules section of the server configuration. It accepts only ?preview=, and
// the dispatcher has already required an administrator (ISSUE-270).
func (h *Handler) serverRulesPage(w http.ResponseWriter, r *http.Request, id admin.Identity) {
	var st rulesState
	if q := r.URL.Query(); len(q) != 0 {
		if len(q) != 1 || len(q["preview"]) != 1 || q.Get("preview") == "" {
			h.fail(w, db.ErrInvalidInput)
			return
		}
		st.Preview = q.Get("preview")
	}
	h.renderRules(w, r, id, st, h.takeNotice(id.SessionID, 0, i18n.ViewOf(w)), "", http.StatusOK)
}

// renderRules renders the rules inside the server configuration shell, which carries the section tabs.
func (h *Handler) renderRules(w http.ResponseWriter, r *http.Request, id admin.Identity, st rulesState, notice, message string, status int) {
	if h.settings == nil {
		textError(w, "Configuration is unavailable.", http.StatusServiceUnavailable)
		return
	}
	snap, err := h.settings.Read(r.Context())
	if err != nil {
		textError(w, "Configuration could not be read. Check the configuration file and try again.", http.StatusServiceUnavailable)
		return
	}
	page, err := h.rulesPage(r.Context(), id.User, st)
	if err != nil {
		h.fail(w, err)
		return
	}
	// Render on the rules address even after a POST, so the section tabs mark it.
	r = r.Clone(r.Context())
	u := *r.URL
	u.Path = webassets.ServerRulesPath
	r.URL = &u
	h.writeSettings(r, w, id, snap, nil, snap.Revision, notice, message, status, nil, page)
}

// rulesAction runs one rule form of an administrator. A refused rule returns to the section with its
// explanation; any other outcome redirects to the section.
func (h *Handler) rulesAction(w http.ResponseWriter, r *http.Request, identity admin.Identity, f *adminweb.PreparedForm, operation string) {
	number := func(name string) (int64, error) {
		n, err := strconv.ParseInt(f.SingleValue(name), 10, 64)
		if err != nil || n <= 0 {
			return 0, db.ErrInvalidInput
		}
		return n, nil
	}
	ctx, actor := r.Context(), identity.User
	var draft ingest.Rule
	var err error
	notice, key := "Rule updated.", "admin.rules.updated"
	switch operation {
	case "rules/save":
		if !fields(f, "rule", "revision", "field", "operation", "pattern", "replacement", "origin") {
			err = db.ErrInvalidInput
			break
		}
		// The text is stored exactly as typed, spaces included.
		rule := ingest.Rule{Field: f.SingleValue("field"), Operation: f.SingleValue("operation"), Pattern: f.SingleValue("pattern"),
			Replacement: f.SingleValue("replacement"), Client: f.SingleValue("origin")}
		if f.SingleValue("rule") != "" {
			if rule.ID, err = number("rule"); err == nil {
				rule.Revision, err = number("revision")
			}
			if err != nil {
				break
			}
		} else {
			draft = rule
		}
		_, err = admin.SaveMetadataRule(ctx, h.store, actor, rule)
		notice, key = "Rule saved. A new or changed rule is off: preview it before turning it on.", "admin.rules.saved"
	case "rules/active":
		var id, revision int64
		active := f.SingleValue("active")
		if id, err = number("rule"); err == nil {
			revision, err = number("revision")
		}
		if err != nil || !fields(f, "rule", "revision", "active") || active != "0" && active != "1" {
			err = db.ErrInvalidInput
			break
		}
		err = admin.SetMetadataRuleActive(ctx, h.store, actor, id, revision, active == "1")
	case "rules/move":
		var id int64
		direction := f.SingleValue("direction")
		if id, err = number("rule"); err != nil || !fields(f, "rule", "direction") || direction != "up" && direction != "down" {
			err = db.ErrInvalidInput
			break
		}
		err = admin.MoveMetadataRule(ctx, h.store, actor, id, direction == "up")
	case "rules/delete":
		var id int64
		if id, err = number("rule"); err != nil || !fields(f, "rule", "confirm") || f.SingleValue("confirm") != "1" {
			err = db.ErrInvalidInput
			break
		}
		err = admin.DeleteMetadataRule(ctx, h.store, actor, id)
		notice, key = "Rule deleted.", "admin.rules.deleted"
	default:
		err = db.ErrNotFound
	}
	if err != nil {
		status, message := errorMessage(err)
		if status != http.StatusBadRequest && status != http.StatusConflict {
			h.fail(w, err)
			return
		}
		switch {
		case errors.Is(err, db.ErrRuleLimit):
			message = msgRuleLimit
		case operation == "rules/save" && status == http.StatusBadRequest:
			message = msgRuleInvalid
		}
		h.renderRules(w, r, identity, rulesState{Draft: draft}, "", message, status)
		return
	}
	// Server notices are kept under profile 0, as the other configuration sections do.
	h.putNoticeData(identity.SessionID, 0, key, notice, nil)
	http.Redirect(w, r, webassets.ServerRulesPath, http.StatusSeeOther)
}
