package adminui

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/adminweb"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/rs/zerolog"
)

// ISSUE-294: server logs in the administration, read from the in-memory buffer.
const (
	logsPath      = "/admin/logs"
	logsLevelPath = "/admin/logs/level"
	// logsRowLimit bounds the HTML document; the download carries every match.
	logsRowLimit = 500
)

var (
	logLevelOptions = []string{"trace", "debug", "info", "warn", "error"}
	logTypeOptions  = []string{"access", "app", "error", "audit"}
	logRequestID    = regexp.MustCompile(`^[0-9A-Za-z]{1,64}$`)
)

// logLevelLabel names a level in the controls and says what trace adds over debug (#65).
func logLevelLabel(level string) string {
	if level == "trace" {
		return "trace (SQL)"
	}
	return level
}

// logFilter is the validated query of the logs document.
type logFilter struct {
	Level, Type, Profile, Query, RequestID string
}

// logRow is one decoded line; every field is untrusted text that the template escapes.
type logRow struct {
	// ShortTime is shown; FullTime keeps the date and offset, ISOTime is for the time element.
	ShortTime, FullTime, ISOTime                                         string
	Level, Type, Component, Profile, RequestID, RequestURL, Message, Raw string
}

// logLevelLink is one choice of the minimum level, keeping the other filters.
type logLevelLink struct {
	Level, Label, URL string // an empty level means every line
	Current           bool
}

// levelLinks builds the one-click minimum level choices.
func (f logFilter) levelLinks() []logLevelLink {
	links := make([]logLevelLink, 0, len(logLevelOptions)+1)
	for _, level := range append([]string{""}, logLevelOptions...) {
		choice := f
		choice.Level = level
		target := logsPath
		if query := choice.values().Encode(); query != "" {
			target += "?" + query
		}
		links = append(links, logLevelLink{Level: level, Label: logLevelLabel(level), URL: target, Current: level == f.Level})
	}
	return links
}

type logsPage struct {
	Filter                       logFilter
	Levels                       []logLevelLink
	Types, Profiles              []string
	Rows                         []logRow
	Matched, Shown               int
	DownloadURL                  string
	BaseLevel, CurrentLevel      string
	TemporaryUntil               string
	CanStartDebug, TemporaryMode bool
}

// logCounts summarizes the last hour for the health document.
type logCounts struct{ Errors, Warnings int }

// parseLogFilter accepts only the known keys, once each, with bounded values.
func parseLogFilter(raw string) (logFilter, bool, error) {
	var f logFilter
	q, err := url.ParseQuery(raw)
	if err != nil {
		return f, false, db.ErrInvalidInput
	}
	download := false
	for key, values := range q {
		if len(values) != 1 {
			return f, false, db.ErrInvalidInput
		}
		value := values[0]
		// Every case below decides valid; an unknown key is refused.
		var valid bool
		switch key {
		case "level":
			f.Level, valid = value, value == "" || slices.Contains(logLevelOptions, value)
		case "type":
			f.Type, valid = value, value == "" || slices.Contains(logTypeOptions, value)
		case "profile":
			f.Profile, valid = value, value == "" || len(value) <= 100 && routeSlug.MatchString(value)
		case "q":
			f.Query = strings.TrimSpace(value)
			valid = utf8.ValidString(value) && utf8.RuneCountInString(f.Query) <= 200
		case "request_id":
			f.RequestID = strings.TrimSpace(value)
			valid = f.RequestID == "" || logRequestID.MatchString(f.RequestID)
		case "download":
			download, valid = true, value == "1"
		default:
			valid = false
		}
		if !valid {
			return f, false, db.ErrInvalidInput
		}
	}
	return f, download, nil
}

// values rebuilds the canonical query of a filter, without empty keys.
func (f logFilter) values() url.Values {
	q := url.Values{}
	for key, value := range map[string]string{"level": f.Level, "type": f.Type, "profile": f.Profile, "q": f.Query, "request_id": f.RequestID} {
		if value != "" {
			q.Set(key, value)
		}
	}
	return q
}

// match applies every filter to a decoded line. The level filter is a minimum.
func (f logFilter) match(fields map[string]any) bool {
	text := func(name string) string { s, _ := fields[name].(string); return s }
	if f.Level != "" {
		want, _ := zerolog.ParseLevel(f.Level)
		got, err := zerolog.ParseLevel(text(zerolog.LevelFieldName))
		if err != nil || got == zerolog.NoLevel || got < want {
			return false
		}
	}
	if f.Type != "" && text("type") != f.Type || f.Profile != "" && text("profile") != f.Profile ||
		f.RequestID != "" && text("request_id") != f.RequestID {
		return false
	}
	if f.Query == "" {
		return true
	}
	needle := strings.ToLower(f.Query)
	for _, value := range fields {
		if strings.Contains(strings.ToLower(fmt.Sprint(value)), needle) {
			return true
		}
	}
	return false
}

// newLogRow formats one buffered line for the page. Lines from the day of now
// show only the time; older ones keep the date in the short form too.
func newLogRow(entry logger.Entry, fields map[string]any, now time.Time) logRow {
	text := func(name string) string {
		switch v := fields[name].(type) {
		case nil:
			return ""
		case string:
			return v
		default:
			return fmt.Sprint(v)
		}
	}
	at := entry.At
	if ms, ok := fields[zerolog.TimestampFieldName].(float64); ok {
		at = time.UnixMilli(int64(ms))
	}
	short := at.Format("2006-01-02 15:04:05")
	if today := now.In(at.Location()).Format("2006-01-02 "); strings.HasPrefix(short, today) {
		short = strings.TrimPrefix(short, today)
	}
	row := logRow{
		ShortTime: short, FullTime: at.Format("2006-01-02 15:04:05.000 -07:00"),
		ISOTime: at.Format("2006-01-02T15:04:05.000Z07:00"), Level: text(zerolog.LevelFieldName),
		Type: text("type"), Component: text("component"), Profile: text("profile"),
		RequestID: text("request_id"), Message: text(zerolog.MessageFieldName), Raw: string(entry.Line),
	}
	if row.RequestID != "" {
		// The link drops the other filters so the whole request is shown.
		row.RequestURL = logsPath + "?" + url.Values{"request_id": {row.RequestID}}.Encode()
	}
	return row
}

// logs serves the document, the download and the temporary level action to
// server administrators only. The entry handler already sets no-store.
func (h *Handler) logs(w http.ResponseWriter, r *http.Request) {
	identity, err := adminweb.SessionIdentity(r, h.store)
	if r.Method == http.MethodGet && errors.Is(err, admin.ErrUnauthorized) && r.Header.Get("Authorization") == "" {
		h.loginPage(w, r, "")
		return
	}
	if err != nil {
		h.fail(w, err)
		return
	}
	if err := admin.AuthorizeAction(identity.User, admin.ManageServer, nil); err != nil {
		h.failForSession(w, r, identity, err)
		return
	}
	if r.URL.Path == logsLevelPath {
		h.changeLogLevel(w, r, identity)
		return
	}
	filter, download, err := parseLogFilter(r.URL.RawQuery)
	if err != nil {
		h.fail(w, err)
		return
	}
	entries := h.logRing.Snapshot()
	if download {
		downloadLogs(w, filter, entries)
		return
	}
	token, err := h.csrf.SessionToken(identity)
	if err != nil {
		h.fail(w, err)
		return
	}
	page := &logsPage{Filter: filter, Levels: filter.levelLinks(), Types: logTypeOptions}
	profiles := map[string]bool{}
	if filter.Profile != "" {
		profiles[filter.Profile] = true
	}
	// Newest first; only the rows shown are formatted.
	for _, entrie := range slices.Backward(entries) {
		var fields map[string]any
		if json.Unmarshal(entrie.Line, &fields) != nil {
			continue
		}
		if slug, ok := fields["profile"].(string); ok && slug != "" {
			profiles[slug] = true
		}
		if !filter.match(fields) {
			continue
		}
		page.Matched++
		if len(page.Rows) < logsRowLimit {
			page.Rows = append(page.Rows, newLogRow(entrie, fields, h.now()))
		}
	}
	page.Shown = len(page.Rows)
	for slug := range profiles {
		page.Profiles = append(page.Profiles, slug)
	}
	slices.Sort(page.Profiles)
	query := filter.values()
	query.Set("download", "1")
	page.DownloadURL = logsPath + "?" + query.Encode()
	level := logger.CurrentLevel()
	page.BaseLevel, page.CurrentLevel = level.Base.String(), level.Current.String()
	page.TemporaryMode = !level.Until.IsZero()
	page.CanStartDebug = level.Current > zerolog.DebugLevel
	if page.TemporaryMode {
		page.TemporaryUntil = level.Until.Format("15:04:05 -07:00")
	}
	h.render(w, http.StatusOK, view{Logs: page, User: identity.User, CSRF: token, Nav: h.navigation(r, identity, nil, "logs")})
}

// downloadLogs writes the filtered lines as JSON Lines, oldest first.
func downloadLogs(w http.ResponseWriter, filter logFilter, entries []logger.Entry) {
	w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="tunetrail_logs.jsonl"`)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	for _, entry := range entries {
		var fields map[string]any
		if json.Unmarshal(entry.Line, &fields) != nil || !filter.match(fields) {
			continue
		}
		if _, err := w.Write(append(entry.Line, '\n')); err != nil {
			return
		}
	}
}

// changeLogLevel starts or ends the temporary debug level with a session-bound form.
func (h *Handler) changeLogLevel(w http.ResponseWriter, r *http.Request, identity admin.Identity) {
	form, err := h.csrf.ParseSessionForm(w, r, identity, adminweb.FormLimits{MaxBytes: 8192, TempDir: h.tempDir})
	if err != nil {
		h.fail(w, err)
		return
	}
	defer form.Close()
	if !fields(form, "action") {
		h.fail(w, db.ErrInvalidInput)
		return
	}
	switch form.SingleValue("action") {
	case "debug":
		logger.StartTemporaryDebug(logger.TemporaryDebugDuration, identity.User.Username)
	case "restore":
		logger.RestoreLevel(identity.User.Username)
	default:
		h.fail(w, db.ErrInvalidInput)
		return
	}
	http.Redirect(w, r, logsPath, http.StatusSeeOther)
}
