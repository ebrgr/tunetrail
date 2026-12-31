package adminui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/adminweb"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/enrichment"
	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/ebrgr/tunetrail/internal/settings"
	"github.com/ebrgr/tunetrail/internal/webassets"
)

// settingSpec places each field in a card; Group is one of settingGroups (ISSUE-127).
type settingSpec struct{ Name, Label, Description, Kind, Group string }
type settingOption struct {
	Value, Label string
	Selected     bool
}
type settingField struct {
	Name, Label, Description, Kind, Value, Saved, Effective, Active, Source, SavedSource string
	// TOMLKey is the conf.toml location of the field, e.g. "logging.level" (ISSUE-200).
	TOMLKey          string
	OverrideVariable string
	// Pending marks a value whose effective setting differs from the running one: it needs a restart.
	Pending        bool
	Options        []settingOption
	Overridden     bool
	Live           bool
	StateAvailable bool
	// Deprecated marks a KOITO_* override that has a TUNETRAIL_* name (ISSUE-111);
	// CurrentVariable is that new name, shown as the rename suggestion.
	Deprecated      bool
	CurrentVariable string
}

// settingSource groups the controls and test action for one enrichment provider.
type settingSource struct {
	ID, Title string
	Fields    []settingField
	Limits    []settingField
	Values    []settingField
}

// settingCard is one area of the server configuration and tracks pending changes.
type settingCard struct {
	ID, Title   string
	Fields      []settingField
	ExtraFields []settingField
	Time        []settingField
	Order       settingField
	Priorities  []settingField
	OrderTied   bool
	Sources     []settingSource
	Pending     bool
}
type settingsView struct {
	Nav                                                      webassets.Nav
	Locale                                                   *i18n.View
	User                                                     *models.User
	Profile                                                  *models.ListeningProfile
	CSRF, Submission, Revision, Notice, Error, LocalTimezone string
	Cards                                                    []settingCard
	RestartRequired, StateAvailable                          bool
	Tab                                                      string
	MusicBrainzDisabled                                      bool
	// Rules is the metadata rules section, set only on its own tab (ISSUE-270).
	Rules *rulesPage
}

var settingsFields = []settingSpec{
	{"TUNETRAIL_ENRICHMENT_ENABLED", "Enable enrichment", "Enables identification and metadata enrichment.", "bool", "enrichment"},
	{"TUNETRAIL_ENRICHMENT_HISTORY_ENABLED", "Enrich listening history", "Starts automatically; turn off to pause historical enrichment.", "bool", "enrichment"},
	{"TUNETRAIL_ENRICHMENT_NAVIDROME_ENABLED", "Navidrome enabled", "Enable this enrichment source.", "bool", "enrichment"},
	{"TUNETRAIL_ENRICHMENT_NAVIDROME_PRIORITY", "Navidrome order", "Lower values run first.", "number", "enrichment"},
	{"TUNETRAIL_ENRICHMENT_NAVIDROME_RATE", "Navidrome request limit", "Maximum requests per second.", "number", "enrichment"},
	{"TUNETRAIL_ENRICHMENT_NAVIDROME_PER_MINUTE", "Navidrome requests per minute", "Maximum requests per minute, within the service limit. Restart to apply.", "number", "enrichment"},
	{"TUNETRAIL_ENRICHMENT_NAVIDROME_TIMEOUT", "Navidrome timeout", "Timeout in seconds.", "number", "enrichment"},
	{"TUNETRAIL_ENRICHMENT_MUSICBRAINZ_ENABLED", "MusicBrainz enabled", "Enable this enrichment source.", "bool", "enrichment"},
	{"TUNETRAIL_ENRICHMENT_MUSICBRAINZ_PRIORITY", "MusicBrainz order", "Lower values run first.", "number", "enrichment"},
	{"TUNETRAIL_ENRICHMENT_MUSICBRAINZ_RATE", "MusicBrainz request limit", "0 uses musicbrainz.rate_limit; a positive value adds a ceiling within that shared limit. Restart to apply.", "number", "enrichment"},
	{"TUNETRAIL_ENRICHMENT_MUSICBRAINZ_PER_MINUTE", "MusicBrainz requests per minute", "Maximum requests per minute, within the service limit. Restart to apply.", "number", "enrichment"},
	{"TUNETRAIL_ENRICHMENT_MUSICBRAINZ_TIMEOUT", "MusicBrainz timeout", "Timeout in seconds.", "number", "enrichment"},
	{"TUNETRAIL_ENRICHMENT_LISTENBRAINZ_ENABLED", "ListenBrainz enabled", "Enable this enrichment source.", "bool", "enrichment"},
	{"TUNETRAIL_ENRICHMENT_LISTENBRAINZ_PRIORITY", "ListenBrainz order", "Lower values run first.", "number", "enrichment"},
	{"TUNETRAIL_ENRICHMENT_LISTENBRAINZ_RATE", "ListenBrainz request limit", "Maximum requests per second.", "number", "enrichment"},
	{"TUNETRAIL_ENRICHMENT_LISTENBRAINZ_PER_MINUTE", "ListenBrainz requests per minute", "Maximum requests per minute, within the service limit. Restart to apply.", "number", "enrichment"},
	{"TUNETRAIL_ENRICHMENT_LISTENBRAINZ_TIMEOUT", "ListenBrainz timeout", "Timeout in seconds.", "number", "enrichment"},

	{settings.RelayAllowHTTPKey, "Allow relay over HTTP", "Lets every profile send its relay over unencrypted HTTP. Restart to apply.", "bool", "network"},
	{settings.RelayAllowPrivateKey, "Allow relay on private networks", "Lets every profile owner use a relay on this server or the local network, through GET /validate-token and POST /submit-listens. Cloud metadata addresses stay blocked. Restart to apply.", "bool", "network"},
	{settings.LOG_LEVEL_ENV, "Log level", "Controls the detail written to the application log.", "level", "general"},
	// This ordinary managed boolean deliberately requires a restart.
	{settings.SHOW_NEWS_ENV, "Open release notes automatically", "Show new release notes after an update. About TuneTrail remains available when disabled. Restart to apply.", "checkbox", "general"},
	{settings.CHECK_UPDATES_ENV, "Announce new versions", "Ask GitHub once a day for the latest release and show a bar to signed-in accounts when it is newer. Only the TuneTrail version is sent. Restart to apply.", "checkbox", "general"},
	{settings.ENABLE_STRUCTURED_LOGGING_ENV, "Structured logging", "Write logs as JSON. Restart to apply.", "checkbox", "general"},
	{settings.MUSICBRAINZ_URL_ENV, "MusicBrainz URL", "Base URL of the MusicBrainz server.", "text", "musicbrainz"},
	{settings.MUSICBRAINZ_RATE_LIMIT_ENV, "MusicBrainz rate limit", "Requests per second; the official server requires 1.", "number", "musicbrainz"},
	{settings.DISABLE_MUSICBRAINZ_ENV, "Disable MusicBrainz", "Disables all uses of MusicBrainz.", "bool", "musicbrainz"},
	{settings.DISABLE_DEEZER_ENV, "Disable Deezer images", "Disables the Deezer artwork provider.", "bool", "images"},
	{settings.DISABLE_COVER_ART_ARCHIVE_ENV, "Disable Cover Art Archive", "Disables the Cover Art Archive provider.", "bool", "images"},
	{settings.LASTFM_API_KEY_ENV, "Last.fm API key", "Enables Last.fm artwork lookup when set.", "text", "images"},
	{settings.SUBSONIC_URL_ENV, "Subsonic URL", "Server used to find artists, albums and artwork.", "text", "subsonic"},
	{settings.SUBSONIC_PARAMS_ENV, "Subsonic parameters", "Query parameters used to access the server: apiKey, or u, t and s.", "text", "subsonic"},
	{settings.FORCE_TZ, "Application time zone", "IANA time zone, for example America/Sao_Paulo. Leave empty for automatic selection.", "text", "general"},
}

// settingGroups shares the configuration read routes with return validation.
var settingGroups = adminweb.ServerSettingsSections

// originLabel presents where the effective setting was obtained.
func originLabel(origin settings.Origin) string {
	switch origin {
	case settings.OriginEnvironment:
		return "Environment"
	case settings.OriginFile:
		return "Environment file"
	case settings.OriginTOML:
		return "Configuration file"
	default:
		return "Default"
	}
}

// originKey selects presentation labels without exposing override values.
func originKey(origin settings.Origin) string {
	switch origin {
	case settings.OriginEnvironment:
		return "environment"
	case settings.OriginFile:
		return "environment_file"
	case settings.OriginTOML:
		return "configuration_file"
	default:
		return "default"
	}
}
func displaySetting(value string) string {
	if value == "" {
		return "Not set"
	}
	return value
}

// renderSettings keeps submitted values and issues a fresh one-use ticket after each response.
// renderSettings shows the form; profile only fills the shared profile header (ISSUE-123).
func (h *Handler) renderSettings(r *http.Request, w http.ResponseWriter, id admin.Identity, snap settings.SettingsSnapshot, draft map[string]string, revision, notice, message string, status int, profile *models.ListeningProfile) {
	h.writeSettings(r, w, id, snap, draft, revision, notice, message, status, profile, nil)
}

// writeSettings renders the configuration document. rules fills the metadata rules section, which has
// its own forms instead of setting fields (ISSUE-270).
func (h *Handler) writeSettings(r *http.Request, w http.ResponseWriter, id admin.Identity, snap settings.SettingsSnapshot, draft map[string]string, revision, notice, message string, status int, profile *models.ListeningProfile, rules *rulesPage) {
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
	// Show the current process zone and offset without changing TZ or time.Local.
	now := time.Now()
	zone, _ := now.Zone()
	local := fmt.Sprintf("%s (%s, UTC%s)", now.Location(), zone, now.Format("-07:00"))
	v := settingsView{Nav: h.navigation(r, id, profile, "settings"), Locale: i18n.ViewOf(w), User: id.User, Profile: profile, CSRF: token, Submission: ticket, Revision: revision, Notice: notice, Error: message, LocalTimezone: local, RestartRequired: snap.RestartRequired, StateAvailable: len(snap.Revision) == 64}
	v.Tab = adminweb.SettingsTab(r.URL.Path)
	if v.Tab == "" {
		v.Tab = "general"
	}
	v.Rules = rules
	v.MusicBrainzDisabled = snap.Active[settings.DISABLE_MUSICBRAINZ_ENV] == "true"
	fieldsByGroup := make(map[string][]settingField, len(settingGroups))
	for _, spec := range settingsFields {
		value := snap.Saved[spec.Name]
		if submitted, ok := draft[spec.Name]; ok {
			value = submitted
		}
		// Translation keys are prefix-neutral (admin.setting.LOG_LEVEL.label), ISSUE-111.
		key := "admin.setting." + strings.TrimPrefix(spec.Name, "KOITO_")
		// Every page field is managed, so the conf.toml key always exists (ISSUE-200).
		tomlKey, _ := h.settings.TOMLKey(spec.Name)
		field := settingField{Name: spec.Name, Label: adminText(v.Locale, key+".label", spec.Label), Description: adminText(v.Locale, key+".description", spec.Description), Kind: spec.Kind, Value: value, Saved: displaySetting(snap.Saved[spec.Name]), Effective: displaySetting(snap.Effective[spec.Name]), Active: displaySetting(snap.Active[spec.Name]), Source: adminText(v.Locale, "admin.text."+originKey(snap.Origins[spec.Name]), originLabel(snap.Origins[spec.Name])), SavedSource: adminText(v.Locale, "admin.text."+originKey(snap.SavedOrigins[spec.Name]), originLabel(snap.SavedOrigins[spec.Name])), TOMLKey: tomlKey}
		if snap.Saved[spec.Name] == "" {
			field.Saved = adminText(v.Locale, "admin.text.not_set", "Not set")
		}
		if snap.Effective[spec.Name] == "" {
			field.Effective = adminText(v.Locale, "admin.text.not_set", "Not set")
		}
		if snap.Active[spec.Name] == "" {
			field.Active = adminText(v.Locale, "admin.text.not_set", "Not set")
		}
		field.Overridden = snap.Origins[spec.Name] == settings.OriginEnvironment || snap.Origins[spec.Name] == settings.OriginFile
		if field.Overridden {
			field.Value = snap.Effective[spec.Name]
			value = field.Value
			// Show the variable actually used: TUNETRAIL_X, KOITO_X or their _FILE forms (ISSUE-111).
			field.OverrideVariable = snap.Sources[spec.Name]
			if field.OverrideVariable == "" {
				field.OverrideVariable = h.settings.CurrentName(spec.Name)
				if snap.Origins[spec.Name] == settings.OriginFile {
					field.OverrideVariable += "_FILE"
				}
			}
			// Flag deprecated KOITO_* names and suggest the TUNETRAIL_* equivalent.
			if current := h.settings.CurrentName(spec.Name); current != spec.Name && strings.HasPrefix(field.OverrideVariable, "KOITO_") {
				field.Deprecated = true
				field.CurrentVariable = current
				if strings.HasSuffix(field.OverrideVariable, "_FILE") {
					field.CurrentVariable += "_FILE"
				}
			}
		}
		if spec.Kind == "bool" {
			// Native checkboxes keep settings editable without scripts.
			field.Kind = "checkbox"

		}
		if spec.Kind == "level" {
			for _, level := range []string{"trace", "debug", "info", "warn", "error", "fatal"} {
				field.Options = append(field.Options, settingOption{level, logLevelLabel(level), value == level})
			}
		}
		// Preserve unexpected submitted select values instead of silently selecting the first option.
		if len(field.Options) > 0 {
			selected := false
			for _, option := range field.Options {
				if option.Selected {
					selected = true
					break
				}
			}
			if !selected {
				field.Options = append([]settingOption{{value, adminText(v.Locale, "admin.invalid_option", "Invalid: {{.Value}}", "Value", value), true}}, field.Options...)
			}
		}
		// Switches and ordering are applied without a restart after synchronization.
		field.StateAvailable = v.StateAvailable
		field.Live = spec.Group == "enrichment" && (strings.HasSuffix(spec.Name, "_ENABLED") || strings.HasSuffix(spec.Name, "_PRIORITY"))
		// A restart is needed when the value that will apply differs from the running one.
		field.Pending = v.StateAvailable && snap.Effective[spec.Name] != snap.Active[spec.Name]
		fieldsByGroup[spec.Group] = append(fieldsByGroup[spec.Group], field)
	}
	// Cards keep the order of settingGroups and carry the restart notice of their own fields (ISSUE-127).
	for _, group := range settingGroups {
		card := settingCard{ID: group.ID, Title: adminText(v.Locale, "admin.settings.card."+group.ID, group.Title), Fields: fieldsByGroup[group.ID]}
		// Keep the global switch separate and group each provider's controls together.
		if group.ID == "general" {
			card.Fields = nil
			for _, field := range fieldsByGroup[group.ID] {
				if field.Name == settings.FORCE_TZ {
					card.Time = append(card.Time, field)
				} else {
					card.Fields = append(card.Fields, field)
				}
			}
		}
		if group.ID == "images" {
			card.Fields = fieldsByGroup[group.ID][:2]
			card.ExtraFields = fieldsByGroup[group.ID][2:]
		}
		if group.ID == "enrichment" {
			card.Order, card.OrderTied = sourceOrderField(snap, draft, v.Locale)

			card.Fields = fieldsByGroup[group.ID][:2]
			for _, source := range []struct{ id, title string }{{"navidrome", "Navidrome"}, {"musicbrainz", "MusicBrainz"}, {"listenbrainz", "ListenBrainz"}} {
				block := settingSource{ID: source.id, Title: source.title}
				for _, field := range fieldsByGroup[group.ID][2:] {
					if strings.HasPrefix(field.Name, "TUNETRAIL_ENRICHMENT_"+strings.ToUpper(source.id)+"_") {
						if !isSourcePriority(field.Name) {
							block.Values = append(block.Values, field)
						}
						if strings.HasSuffix(field.Name, "_PRIORITY") {
							card.Priorities = append(card.Priorities, field)
						} else if strings.HasSuffix(field.Name, "_ENABLED") {
							block.Fields = append(block.Fields, field)
						} else {
							block.Limits = append(block.Limits, field)
						}
					}
				}
				card.Sources = append(card.Sources, block)
			}
		}
		for _, field := range fieldsByGroup[group.ID] {
			card.Pending = card.Pending || field.Pending
		}
		v.Cards = append(v.Cards, card)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	var out strings.Builder
	v.Notice = localMessage(v.Locale, v.Notice)
	v.Error = localMessage(v.Locale, v.Error)
	tmpl, err := h.adminTemplate(v.Locale)
	if err == nil {
		err = tmpl.ExecuteTemplate(&out, "admin/settings", v)
	}
	if err != nil {
		textError(w, "operation failed", 500)
		return
	}
	w.WriteHeader(status)
	_, _ = io.WriteString(w, out.String())
}

// settingsPage is available only after the dispatcher has authenticated an administrator.
func (h *Handler) settingsPage(w http.ResponseWriter, r *http.Request, id admin.Identity) {
	// Only ?profile=N is accepted: it keeps the current profile in the header (ISSUE-123).
	q := r.URL.Query()
	var profile *models.ListeningProfile
	if len(q) > 1 || (len(q) == 1 && len(q["profile"]) != 1) {
		h.fail(w, db.ErrInvalidInput)
		return
	}
	if raw := q.Get("profile"); raw != "" {
		n, err := parseID(raw)
		if err != nil {
			h.fail(w, err)
			return
		}
		if profile, err = h.store.GetListeningProfileByID(r.Context(), n); err != nil {
			h.fail(w, err)
			return
		}
	}
	if r.URL.Path == "/admin/settings/time" {
		target := "/admin/settings/general"
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target+"#settings-time", http.StatusSeeOther) //nolint:gosec // the path is constant; only the checked query is carried
		return
	}
	if h.settings == nil {
		textError(w, "Configuration is unavailable.", http.StatusServiceUnavailable)
		return
	}
	snap, err := h.settings.Read(r.Context())
	if err != nil {
		textError(w, "Configuration could not be read. Check the configuration file and try again.", http.StatusServiceUnavailable)
		return
	}
	h.renderSettings(r, w, id, snap, nil, snap.Revision, h.takeNotice(id.SessionID, 0, i18n.ViewOf(w)), "", http.StatusOK, profile)
}

// settingsValidationMessage gives actionable feedback without including submitted values.
func settingsValidationMessage(err error) string {
	text := err.Error()
	switch {
	case strings.Contains(text, "time.force_tz"):
		return "Enter a valid IANA application time zone, or leave it empty for automatic selection."
	case strings.Contains(text, "official MusicBrainz"):
		return "The official MusicBrainz server requires a rate limit of 1."
	case strings.Contains(text, "rate_limit"), strings.Contains(text, "RATE_LIMIT"):
		return "Enter a positive whole-number MusicBrainz rate limit."
	case strings.Contains(text, "musicbrainz.url"):
		return "Enter a valid MusicBrainz base URL without a query string."
	case strings.Contains(text, "subsonic.url and subsonic.params"):
		return "Enter both the Subsonic URL and parameters, or leave both empty."
	case strings.Contains(text, "subsonic.url"):
		return "Enter a valid Subsonic base URL without a query string."
	case strings.Contains(text, "subsonic.params must use apiKey alone"):
		return "Use the Subsonic API key alone: remove u, p, t and s from the parameters."
	case strings.Contains(text, "subsonic.params"):
		return "Check the Subsonic parameters: provide apiKey, or u and either p or t and s."
	case strings.Contains(text, "logging.level"):
		return "Select a supported log level."
	default:
		return "Some settings are invalid. Check the values and their combinations."
	}
}

// settingsAction validates a complete form before saving or explicitly testing a draft.
func (h *Handler) settingsAction(w http.ResponseWriter, r *http.Request, id admin.Identity, f *adminweb.PreparedForm, path string) {
	if h.settings == nil {
		textError(w, "Configuration is unavailable.", http.StatusServiceUnavailable)
		return
	}
	tab := f.SingleValue("tab")
	legacyTime := tab == "time"
	if legacyTime {
		tab = "general"
	}
	// ISSUE-270: the rules section has no setting fields; its forms post to their own actions.
	if tab == "" || tab == "rules" || len(f.Values["tab"]) != 1 || adminweb.SettingsTab("/admin/settings/"+tab) != tab || (strings.HasPrefix(path, "settings/enrichment/test/") && tab != "enrichment") || (path == "settings/subsonic/test" && tab != "subsonic") {
		h.fail(w, db.ErrInvalidInput)
		return
	}
	// Render every response on the submitted section, including failed drafts.
	r = r.Clone(r.Context())
	u := *r.URL
	u.Path = "/admin/settings/" + tab
	r.URL = &u
	names := []string{"revision", "tab"}
	if tab == "enrichment" {
		names = append(names, "source_order")
	}
	for _, spec := range settingsFields {
		if spec.Group == tab && (!legacyTime || spec.Name == settings.FORCE_TZ) && !isSourcePriority(spec.Name) {
			names = append(names, spec.Name)
		}
	}
	if !fields(f, names...) {
		h.fail(w, db.ErrInvalidInput)
		return
	}
	revisions, ok := f.Values["revision"]
	if !ok || len(revisions) != 1 || len(revisions[0]) != 64 {
		h.fail(w, db.ErrInvalidInput)
		return
	}
	revision := revisions[0]
	draft := make(map[string]string, len(settingsFields))
	if values := f.Values["source_order"]; len(values) == 1 {
		draft["source_order"] = values[0]
	}
	for _, spec := range settingsFields {
		if values := f.Values[spec.Name]; len(values) == 1 {
			draft[spec.Name] = values[0]
		}
	}
	current, readErr := h.settings.Read(r.Context())
	if readErr != nil {
		h.renderSettings(r, w, id, settings.SettingsSnapshot{}, draft, revision, "", "Configuration state is temporarily unavailable. Your draft is shown below.", http.StatusServiceUnavailable, nil)
		return
	}
	for _, spec := range settingsFields {
		if spec.Group != tab || (legacyTime && spec.Name != settings.FORCE_TZ) || isSourcePriority(spec.Name) {
			continue
		}
		values, present := f.Values[spec.Name]
		overridden := current.Origins[spec.Name] == settings.OriginEnvironment || current.Origins[spec.Name] == settings.OriginFile
		if overridden {
			if present {
				h.fail(w, db.ErrInvalidInput)
				return
			}
			draft[spec.Name] = current.Effective[spec.Name]
		} else if (spec.Kind == "checkbox" || spec.Kind == "bool") && !present {
			// Native unchecked checkboxes omit their value; preserve no-script form submission.
			draft[spec.Name] = "false"
		} else if !present || len(values) != 1 {
			h.fail(w, db.ErrInvalidInput)
			return
		}
	}
	if tab == "enrichment" {
		if !prepareSourceOrder(f, current, draft) {
			h.renderSettings(r, w, id, current, draft, revision, "", "Select a valid source order with each source exactly once.", http.StatusBadRequest, nil)
			return
		}
	}
	if strings.HasPrefix(path, "settings/enrichment/test/") {
		// Test only server-controlled effective endpoints; submitted addresses are ignored.
		var testErr error
		switch strings.TrimPrefix(path, "settings/enrichment/test/") {
		case "navidrome":
			base, e := h.settings.ValidateSubsonicDraft(current.Effective[settings.SUBSONIC_URL_ENV], current.Effective[settings.SUBSONIC_PARAMS_ENV])
			if e != nil {
				testErr = e
			} else {
				testErr = h.subsonicTest(r.Context(), base, current.Effective[settings.SUBSONIC_PARAMS_ENV])
			}
		case "musicbrainz":
			base, parseErr := url.Parse(current.Effective[settings.MUSICBRAINZ_URL_ENV])
			if parseErr != nil || base == nil || (base.Scheme != "http" && base.Scheme != "https") || base.Hostname() == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" || base.ForceQuery || base.Opaque != "" {
				testErr = errors.New("invalid MusicBrainz endpoint")
			} else {
				base.Path = strings.TrimRight(base.Path, "/") + "/ws/2/recording"
				base.RawQuery = "query=rid:00000000-0000-0000-0000-000000000000&fmt=json"
				testErr = h.enrichmentTest(r.Context(), base.String())
			}
		case "listenbrainz":
			testErr = h.enrichmentTest(r.Context(), enrichment.ListenBrainzBase+"/status/get-dump-info")
		default:
			h.fail(w, db.ErrInvalidInput)
			return
		}
		notice, message, status := "Connection succeeded.", "", http.StatusOK
		if testErr != nil {
			notice, message, status = "", "Connection could not be validated.", http.StatusBadGateway
		}
		h.renderSettings(r, w, id, current, draft, revision, notice, message, status, nil)
		return
	}
	if path == "settings/subsonic/test" {
		base, err := h.settings.ValidateSubsonicDraft(draft[settings.SUBSONIC_URL_ENV], draft[settings.SUBSONIC_PARAMS_ENV])
		notice, message, status := "", "", http.StatusOK
		if err != nil {
			message = "Enter a valid Subsonic URL and parameters before testing."
			// A named parameter problem is worth more than the general message (#97).
			if strings.Contains(err.Error(), "subsonic.params ") {
				message = settingsValidationMessage(err)
			}
			status = http.StatusBadRequest
		} else if err = h.subsonicTest(r.Context(), base, draft[settings.SUBSONIC_PARAMS_ENV]); err != nil {
			message = "Subsonic connection could not be validated. Check the server and parameters."
			status = http.StatusBadGateway
		} else {
			notice = "Subsonic connection succeeded. The draft has not been saved."
		}
		snap, readErr := h.settings.Read(r.Context())
		if readErr != nil {
			message = "Configuration could not be read. Your draft is shown below."
			status = http.StatusServiceUnavailable
		}
		h.renderSettings(r, w, id, snap, draft, revision, notice, message, status, nil)
		return
	}
	// Avoid rewriting the TOML representation of fields the user did not change.
	updates := make(map[string]string)
	for name, value := range draft {
		if name == "source_order" {
			continue
		}
		if current.Origins[name] != settings.OriginEnvironment && current.Origins[name] != settings.OriginFile && current.Saved[name] != value {
			updates[name] = value
		}
	}
	// Serialize file publication and mirror updates across administrator requests.
	h.settingsApplyMu.Lock()
	defer h.settingsApplyMu.Unlock()
	snap, err := h.settings.Save(r.Context(), revision, updates)
	if err == nil {
		// Persisted settings are authoritative; a failed mirror is repaired on restart.
		if syncer, ok := h.store.(interface {
			SyncEnrichmentProviderSettings(context.Context, []settings.EnrichmentProviderSetting) error
		}); ok {
			if syncErr := syncer.SyncEnrichmentProviderSettings(r.Context(), h.settings.EnrichmentSettings(snap.Effective)); syncErr != nil {
				h.renderSettings(r, w, id, snap, nil, snap.Revision, "", "Configuration was saved, but metadata sources could not be applied. Restart to retry.", http.StatusInternalServerError, nil)
				return
			}
		}
		if active, ok := h.settings.(interface {
			MarkEnrichmentApplied(context.Context, map[string]string) error
		}); ok {
			if markErr := active.MarkEnrichmentApplied(r.Context(), snap.Effective); markErr != nil {
				h.renderSettings(r, w, id, snap, nil, snap.Revision, "", "Configuration was saved, but metadata sources could not be applied. Restart to retry.", http.StatusInternalServerError, nil)
				return
			}
			if refreshed, readErr := h.settings.Read(r.Context()); readErr == nil {
				snap = refreshed
			}
		}
		notice := "Configuration saved. The running server already uses the effective values."
		if len(updates) == 0 {
			notice = "No configuration changes to save."
		}
		if len(updates) > 0 && snap.RestartRequired {
			notice = "Configuration saved. Restart TuneTrail to apply effective changes."
		}
		h.putNotice(id.SessionID, 0, notice)
		http.Redirect(w, r, "/admin/settings/"+tab, http.StatusSeeOther) //nolint:gosec // SettingsTab accepted the tab, one of a fixed list
		return
	}
	if errors.Is(err, settings.ErrSettingsDurability) {
		h.renderSettings(r, w, id, snap, nil, snap.Revision, "", "The configuration was saved, but its durability could not be confirmed. Check the file before continuing.", http.StatusInternalServerError, nil)
		return
	}
	message, status := "Configuration could not be saved. Your draft is shown below.", http.StatusInternalServerError
	switch {
	case errors.Is(err, settings.ErrSettingsOverridden):
		message = "A setting is now controlled by an environment variable. Your draft is preserved; reload before saving."
		status = http.StatusConflict
	case errors.Is(err, settings.ErrSettingsConflict):
		message = "Configuration changed in another session. Your draft is preserved; reload and reconcile it before saving."
		status = http.StatusConflict
	case errors.Is(err, settings.ErrInvalidSettings):
		message = settingsValidationMessage(err)
		status = http.StatusBadRequest
	case errors.Is(err, settings.ErrUnsupportedSettingsFormat):
		message = "This configuration format cannot be edited here without losing formatting. Edit the file manually."
		status = http.StatusUnprocessableEntity
	case errors.Is(err, settings.ErrSettingsReadOnly), errors.Is(err, os.ErrPermission):
		message = "The configuration file cannot be written. Check file and directory permissions."
		status = http.StatusServiceUnavailable
	case errors.Is(err, settings.ErrSettingsPath):
		message = "The configuration path is not a writable regular file."
		status = http.StatusServiceUnavailable
	}
	current, readErr = h.settings.Read(r.Context())
	if readErr != nil {
		current = settings.SettingsSnapshot{}
		message = localMessage(i18n.ViewOf(w), message) + localMessage(i18n.ViewOf(w), " Saved and running values are temporarily unavailable.")
	}
	h.renderSettings(r, w, id, current, draft, revision, "", message, status, nil)
}

// testEnrichmentEndpoint probes only a preconfigured endpoint and never exposes its response.
func testEnrichmentEndpoint(ctx context.Context, endpoint string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	request.Header.Set("User-Agent", "TuneTrail/metadata-connection-test ( "+settings.ProjectURL+" )")
	client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("service unavailable")
	}
	return nil
}
