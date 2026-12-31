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
	"github.com/ebrgr/tunetrail/internal/webquery"
	"github.com/google/uuid"
)

var errInvalidListenTimezone = fmt.Errorf("invalid listen timezone: %w", db.ErrInvalidInput)

type mergeCandidate struct {
	Standalone bool
	ClearMBID  string
	ID         int32
	Name       string
	Image      string
	Artists    []models.SimpleArtist
}
type mediaView struct {
	Nav                             webassets.Nav
	Locale                          *i18n.View
	Submission                      string
	Profile                         *models.ListeningProfile
	Kind                            string
	ID                              int32
	Name, MBID, CSRF, Error, Notice string
	// ISSUE-308: Warning is a lookup that changed nothing; Refetch selects the lookup control.
	Warning, Refetch string
	AlbumName        string
	SuggestedURL     string
	MergeQuery       string
	MergeCandidates  []mergeCandidate
	MergeUndos       []mergeUndo
	Provenance       []db.ListenProvenance
	FocusListen      *models.Listen
	HistoryReturn    string
	ArtistQuery      string
	Timezone         string
	Location         *time.Location
	ReturnTo         string
	ArtistResults    []*models.Artist
	Aliases          []models.Alias
	Various          bool
	AmbiguousTime    bool
	Artists          []*models.Artist
	UnlinkedCredits  []db.OccurrenceCredit
	// Recording is the identity behind a standalone occurrence (ISSUE-243); MergeOffer names the
	// occurrence whose recording already owns a corrected MBID.
	Recording  *db.OccurrenceRecording
	MergeOffer int32
	Standalone bool
	AlbumID    int32
	Listens    []*models.Listen
	Values     url.Values
	Query      url.Values
	// Section is set when only one section is rendered as a fragment (ISSUE-124).
	Section   string
	Task      string
	TaskQuery string
	// Dialog marks task content rendered into the media task dialog, where JavaScript
	// enables extras such as the artwork drag hint (ISSUE-152).
	Dialog bool
}

// renderMedia buffers the administrative editor, or one section of it, before writing.
func (h *Handler) renderMedia(w http.ResponseWriter, status int, v mediaView) {
	v.Locale = i18n.ViewOf(w)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	var output strings.Builder
	v.Error = localMessage(v.Locale, v.Error)
	tmpl, err := h.adminTemplate(v.Locale)
	name := "admin/manage"
	if v.Section != "" {
		name = "manage/" + v.Section
	}
	if err == nil {
		err = tmpl.ExecuteTemplate(&output, name, v)
	}
	if err == nil && v.Section != "" {
		// Set only after a successful render: the script checks these before swapping, and
		// the ticket replaces the consumed one in every form of the page (ISSUE-124).
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-TuneTrail-Fragment", v.Section)
		w.Header().Set("X-TuneTrail-Submission", v.Submission)
	}
	if err != nil {
		textError(w, "operation failed", 500)
		return
	}
	w.WriteHeader(status)
	_, _ = io.WriteString(w, output.String())
}

// media routes are isolated until the administration dispatcher is activated.
func (h *Handler) media(w http.ResponseWriter, r *http.Request, parts []string) {
	if len(parts) < 4 || len(parts) > 5 || parts[1] != "manage" {
		textError(w, "item not found", http.StatusNotFound)
		return
	}
	// Descriptive edits reuse the profile-scoped review contract, independently of catalog edits.
	if len(parts) == 5 && parts[4] == "descriptive" {
		h.mediaMetadata(w, r, parts)
		return
	}
	slug, kind := parts[0], parts[2]
	id, err := parseID(parts[3])
	if err != nil {
		h.fail(w, err)
		return
	}
	identity, err := adminweb.SessionIdentity(r, h.store)
	if errors.Is(err, admin.ErrUnauthorized) && r.Method == "GET" {
		next := adminweb.SafeReturn(r.URL.RequestURI())
		if next == "" && len(parts) == 5 && parts[4] == "review" {
			next = adminweb.SafeReturn(fmt.Sprintf("/%s/manage/%s/%d", url.PathEscape(slug), kind, id))
		}
		if next == "" {
			h.fail(w, db.ErrInvalidInput)
			return
		}
		http.Redirect(w, r, webassets.LoginDestination+"?next="+url.QueryEscape(next), http.StatusSeeOther)
		return
	}
	if err != nil {
		h.fail(w, err)
		return
	}
	profile, err := h.store.GetListeningProfile(r.Context(), slug)
	if err != nil {
		h.fail(w, err)
		return
	}
	// Personal tasks require canonical ownership; all other editors require root.
	err = admin.AuthorizeAction(identity.User, mediaCapability(r, parts), profile)
	if err != nil {
		h.failForSession(w, r, identity, err)
		return
	}
	if len(parts) == 5 && parts[4] == "confirm" && r.Method == "POST" {
		h.confirmCatalog(w, r, identity, profile, kind, id)
		return
	}
	if !personalMediaRoute(r, parts) {
		if err = admin.MediaExists(r.Context(), h.store, identity.User, kind, id); err != nil {
			h.fail(w, err)
			return
		}
	}
	// Personal deletion is a direct confirmation, including the old review link.
	if len(parts) == 5 && r.Method == "GET" && (parts[4] == "delete" || parts[4] == "review" && r.URL.Query().Get("action") == "delete") {
		h.reviewProfileDelete(w, r, identity, profile, kind, id)
		return
	}
	if len(parts) == 5 && parts[4] == "review" && r.Method == "GET" {
		h.reviewCatalog(w, r, identity, profile, kind, id)
		return
	}
	if r.Method == "POST" {
		if len(parts) != 5 {
			textError(w, "item not found", http.StatusNotFound)
			return
		}
		h.mediaAction(w, r, identity, profile, kind, id, parts[4])
		return
	}
	if r.Method != "GET" || (len(parts) != 4 && !adminweb.MediaTaskAllowed(kind, parts[4])) {
		textError(w, "item not found", http.StatusNotFound)
		return
	}
	// Artist and merge searches can answer with their section only (ISSUE-124).
	section := ""
	if r.URL.Query().Get("partial") == "1" {
		if !adminweb.FragmentRequested(r) {
			q := r.URL.Query()
			q.Del("partial")
			http.Redirect(w, r, (&url.URL{Path: r.URL.Path, RawQuery: q.Encode()}).RequestURI(), http.StatusSeeOther)
			return
		}
		switch {
		case dialogRequested(r) && r.Header.Get("X-TuneTrail-Search") == "merge" && len(parts) == 5 && parts[4] == "merge" && r.URL.Query().Has("merge_query"):
			section = "merge-results"
		case dialogRequested(r) && r.Header.Get("X-TuneTrail-Search") == "artists" && kind == "track" && len(parts) == 5 && parts[4] == "edit" && r.URL.Query().Has("artist_query"):
			section = "artist-results"
		case dialogRequested(r) && len(parts) == 5 && parts[4] != "listens":
			section = "task"
		case r.URL.Query().Has("artist_query") && kind == "track" && (len(parts) == 4 || parts[4] == "edit"):
			section = "artists"
		case r.URL.Query().Has("merge_query") && (len(parts) == 4 || parts[4] == "merge"):
			section = "merge"
		default:
			h.fail(w, db.ErrInvalidInput)
			return
		}
	}
	h.mediaPage(w, r, identity, profile, kind, id, nil, "", nil, section)

}

// mediaPage loads shared metadata and personal listens, retaining validated input and navigation.
// A non-empty section renders only that section (ISSUE-124).
func (h *Handler) mediaPage(w http.ResponseWriter, r *http.Request, identity admin.Identity, profile *models.ListeningProfile, kind string, id int32, form *adminweb.PreparedForm, action string, actionErr error, section string) {
	var err error
	token, err := h.csrf.SessionToken(identity)
	if err != nil {
		h.fail(w, err)
		return
	}
	ctx := db.WithoutProfile(r.Context())
	effectiveZone := webquery.Timezone(r)
	task := ""
	if r.Method == "GET" {
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		if len(parts) == 5 {
			task = parts[4]
		}
	} else {
		task = actionTask(action)
		if action == "listen-delete" && dialogRequested(r) {
			task = "listen"
		}
		// Legacy section requests keep their existing composition.
		if section != "" && section != "task" {
			task = ""
		}
		if form != nil {
			if u, e := url.Parse(adminweb.SafeReturn(form.SingleValue("return_to"))); e == nil {
				parts := strings.Split(strings.Trim(u.Path, "/"), "/")
				if len(parts) == 5 {
					task = parts[4]
				}
			}
		}
	}
	v := mediaView{Task: task, Profile: profile, Kind: kind, ID: id, CSRF: token, Timezone: effectiveZone.String(), Location: effectiveZone, Dialog: dialogRequested(r)}
	// Notices are written by listen actions and image lookups; other fragments must not consume them.
	if section == "" || section == "listens" || section == "task" {
		if text, warning := h.takeTonedNotice(identity.SessionID, profile.ID, i18n.ViewOf(w)); warning {
			v.Warning = text
		} else {
			v.Notice = text
		}
	}
	query := r.URL.Query()
	if r.Method == "POST" && form != nil {
		if saved := adminweb.SafeReturn(form.SingleValue("return_to")); saved != "" {
			if parsed, e := url.Parse(saved); e == nil {
				// Public history filters remain in ReturnTo; only management context populates this view.
				query = url.Values{}
				savedQuery := parsed.Query()
				for _, key := range []string{"tz", "artist_query", "merge_query", "listen_at", "event_id", "history_return"} {
					if values, ok := savedQuery[key]; ok {
						query[key] = values
					}
				}
			}
		}
	}
	// A rejected deletion keeps the selected listen and its original history context.
	if r.Method == "POST" && task == "listen" && form != nil {
		query.Set("listen_at", form.SingleValue("unix"))
		if event := form.SingleValue("event_id"); event != "" {
			query.Set("event_id", event)
		}
		if back := adminweb.SafeHistoryReturn(form.SingleValue("return_to"), profile.Slug); back != "" {
			query.Set("history_return", back)
		}
	}
	if query.Get("tz") != "" {
		if _, err = time.LoadLocation(query.Get("tz")); err != nil {
			h.fail(w, db.ErrInvalidInput)
			return
		}
		timezoneRequest := r.Clone(r.Context())
		copiedURL := *r.URL
		copiedURL.RawQuery = query.Encode()
		timezoneRequest.URL = &copiedURL
		v.Location = webquery.Timezone(timezoneRequest)
		v.Timezone = v.Location.String()
	}
	if r.Method == "POST" {
		v.ArtistQuery = query.Get("artist_query")
	}
	switch kind {
	case "artist":
		var x *models.Artist
		x, err = h.store.GetArtist(ctx, db.GetArtistOpts{ID: id})
		if err == nil {
			v.Name = x.Name
			if x.MbzID != nil {
				v.MBID = x.MbzID.String()
			}
			v.Aliases, err = h.store.GetAllArtistAliases(ctx, id)
		}
	case "album":
		var x *models.Album
		x, err = h.store.GetAlbum(ctx, db.GetAlbumOpts{ID: id})
		if err == nil {
			v.Name = x.Title
			v.Various = x.VariousArtists
			if x.MbzID != nil {
				v.MBID = x.MbzID.String()
				v.SuggestedURL = "https://coverartarchive.org/release/" + v.MBID + "/front"
			}
			v.Aliases, err = h.store.GetAllAlbumAliases(ctx, id)
			if err == nil {
				v.Artists, err = h.store.GetArtistsForAlbum(ctx, id)
			}
		}
	case "track":
		var x *models.Track
		x, err = h.store.GetTrack(ctx, db.GetTrackOpts{ID: id})
		if err == nil {
			v.Name = x.Title
			v.AlbumID = x.AlbumID
			v.Standalone = x.AlbumID == 0
			if v.Standalone {
				v.UnlinkedCredits, err = h.store.GetUnlinkedOccurrenceCredits(ctx, id)
				// The recording identity has its own form because no legacy track carries it.
				if err == nil {
					var recording db.OccurrenceRecording
					recording, err = h.store.GetOccurrenceRecording(ctx, id)
					v.Recording = &recording
				}
			} else {
				album, e := h.store.GetAlbum(ctx, db.GetAlbumOpts{ID: x.AlbumID})
				if e != nil {
					err = e
					break
				}
				v.AlbumName = album.Title
				if album.MbzID != nil {
					v.SuggestedURL = "https://coverartarchive.org/release/" + album.MbzID.String() + "/front"
				}
			}
			if x.MbzID != nil {
				v.MBID = x.MbzID.String()
			}
			if err == nil {
				v.Aliases, err = h.store.GetAllTrackAliases(ctx, id)
			}
			if err == nil {
				v.Artists, err = h.store.GetArtistsForTrack(ctx, id)
			}
			if err == nil && (task == "listens" || section == "listens" && task != "add-listen") {
				var page *db.PaginatedResponse[*models.Listen]
				page, err = h.store.GetListensPaginated(db.WithProfile(r.Context(), profile.ID), db.GetItemsOpts{TrackID: int(id), Page: 1, Limit: 25, Timeframe: db.Timeframe{Period: db.PeriodAllTime}})
				if err == nil {
					v.Listens = page.Items
				}
			}
		}
	}
	// Only the artwork task offers the lookup, for artists and albums (ISSUE-308).
	if err == nil && task == "image" && kind != "track" &&
		admin.AuthorizeAction(identity.User, admin.ManageCatalog, nil) == nil {
		v.Refetch, err = h.refetchControl(ctx, kind, id)
	}
	if err == nil {
		rawQuery := query.Encode()
		if r.Method == "GET" {
			rawQuery = r.URL.RawQuery
		}
		q, qe := url.ParseQuery(rawQuery)
		if qe != nil {
			err = db.ErrInvalidInput
		} else {
			for key, values := range q {
				if (key != "artist_query" && key != "tz" && key != "merge_query" && key != "listen_at" && key != "event_id" && key != "history_return" && key != "partial") || len(values) != 1 || len(values[0]) > 4096 || (key == "artist_query" && kind != "track") {
					err = db.ErrInvalidInput
					break
				}
			}
			if err == nil && (len(q.Get("merge_query")) > 100 || len(q.Get("artist_query")) > 100) {
				err = db.ErrInvalidInput
			}
			if err == nil {
				v.MergeQuery = strings.TrimSpace(q.Get("merge_query"))
				// Opening merge starts with the current name, as in the reference UI.
				if task == "merge" && !q.Has("merge_query") && len(v.Name) <= 100 {
					v.MergeQuery = v.Name
				}
				if v.MergeQuery != "" {
					switch kind {
					case "artist":
						var found []*models.Artist
						found, err = h.store.SearchArtists(ctx, v.MergeQuery, db.SearchLimit)
						for _, x := range found {
							if x.ID != id {
								v.MergeCandidates = append(v.MergeCandidates, mergeCandidate{ID: x.ID, Name: x.Name, Image: x.Image.Small})
							}
						}
					case "album":
						var found []*models.Album
						found, err = h.store.SearchAlbums(ctx, v.MergeQuery, db.SearchLimit)
						for _, x := range found {
							if x.ID != id {
								v.MergeCandidates = append(v.MergeCandidates, mergeCandidate{ID: x.ID, Name: x.Title, Image: x.Image.Small, Artists: x.Artists})
							}
						}
					case "track":
						var found []*models.Track
						found, err = h.store.SearchTracks(ctx, v.MergeQuery)
						for _, x := range found {
							if x.ID != id {
								// Offer the existing cleanup only for the standalone side of two identified recordings.
								candidate := mergeCandidate{ID: x.ID, Name: x.Title, Image: x.Image.Small, Artists: x.Artists, Standalone: x.AlbumID == 0}
								if v.MBID != "" && x.MbzID != nil && v.MBID != x.MbzID.String() {
									if v.Standalone {
										candidate.ClearMBID = "1"
									} else if candidate.Standalone {
										candidate.ClearMBID = "destination"
									}
								}
								v.MergeCandidates = append(v.MergeCandidates, candidate)
							}
						}
					}
				}
			}
			if task == "listen" && !q.Has("listen_at") {
				err = db.ErrInvalidInput
			}
			for _, key := range []string{"listen_at", "event_id", "history_return", "tz"} {
				if q.Has(key) && q.Get(key) == "" {
					err = db.ErrInvalidInput
				}
			}
			if err == nil && q.Get("listen_at") != "" {
				if kind != "track" {
					err = db.ErrInvalidInput
				} else {
					stamp, e := strconv.ParseInt(q.Get("listen_at"), 10, 64)
					if e != nil {
						err = db.ErrInvalidInput
					} else if task == "listen" || task == "" {
						at := time.Unix(stamp, 0)
						var found *db.PaginatedResponse[*models.Listen]
						found, err = h.store.GetListensPaginated(db.WithProfile(r.Context(), profile.ID), db.GetItemsOpts{TrackID: int(id), EventID: q.Get("event_id"), Page: 1, Limit: 1, Timeframe: db.Timeframe{Resolved: true, From: at, To: at}})
						if err == nil {
							if len(found.Items) != 1 {
								err = db.ErrNotFound
							} else if found.TotalCount > 1 {
								// A legacy selection cannot choose between distinct events.
								err = db.ErrConflict
							} else {
								v.FocusListen = found.Items[0]
								// Read provenance with the authorized profile, even for a public history.
								v.Provenance, err = h.store.ListenProvenance(ctx, profile.ID, id, stamp, v.FocusListen.EventID)
							}
						}
					}
				}
			}
			if err == nil && q.Get("history_return") != "" {
				v.HistoryReturn = adminweb.SafeHistoryReturn(q.Get("history_return"), profile.Slug)
				if v.HistoryReturn == "" {
					err = db.ErrInvalidInput
				}
			}
			if err == nil {
				v.ArtistQuery = strings.TrimSpace(q.Get("artist_query"))
				if v.ArtistQuery != "" {
					v.ArtistResults, err = h.store.SearchArtists(ctx, v.ArtistQuery, db.SearchLimit)
				}
			}
		}
	}
	if err != nil {
		h.fail(w, err)
		return
	}
	base := fmt.Sprintf("/%s/manage/%s/%d", url.PathEscape(profile.Slug), kind, id)
	if r.Method == "GET" {
		// partial is not a return parameter: drop it so search fragments keep tz and query.
		page := *r.URL
		q := page.Query()
		q.Del("partial")
		page.RawQuery = q.Encode()
		v.ReturnTo = adminweb.SafeReturn(page.RequestURI())
	} else if form != nil {
		v.ReturnTo = adminweb.SafeReturn(form.SingleValue("return_to"))
	}
	if v.ReturnTo == "" {
		v.ReturnTo = base
	}
	// Legacy query addresses select the corresponding task after validation.
	if task == "" && section == "" && r.Method == "GET" {
		switch {
		case query.Has("listen_at"):
			task = "listen"
		case query.Has("artist_query"):
			task = "edit"
		case query.Has("merge_query"):
			task = "merge"
		case query.Has("tz") && kind == "track":
			task = "listens"
		}
		if task != "" {
			http.Redirect(w, r, base+"/"+task+"?"+query.Encode(), http.StatusSeeOther) //nolint:gosec // the base has the profile slug and a numeric ID; the task is a constant
			return
		}
	}
	var ticket string
	if section != "" && r.Method == "GET" && (section != "task" || r.Header.Get("X-TuneTrail-Submission") != "") {
		// Search fragments never mint tickets (the store is bounded for all sessions); their
		// forms reuse the page's current ticket, which is validated again on submission.
		if raw, e := uuid.Parse(r.Header.Get("X-TuneTrail-Submission")); e == nil {
			ticket = raw.String()
		}
	} else if task != "" && task != "merge" && task != "delete" || section != "" && section != "task" {
		// Merge/delete use their reviewed plan token, not a generic mutation ticket.
		// In particular, their search fragments must not fill the bounded ticket store.
		ticket, err = h.newSubmission(identity.SessionID)
		if err != nil {
			h.fail(w, err)
			return
		}
	}
	// ISSUE-346: the undo forms live in the merge task, outside its search sections, so they need
	// the ticket that the reviewed merge itself does not use.
	if kind == "track" && task == "merge" && (section == "" || section == "task") {
		if v.MergeUndos, err = h.trackMergeUndos(ctx, id); err != nil {
			h.fail(w, err)
			return
		}
		if ticket == "" && len(v.MergeUndos) > 0 {
			if ticket, err = h.newSubmission(identity.SessionID); err != nil {
				h.fail(w, err)
				return
			}
		}
	}
	if len(v.MergeCandidates) > 50 {
		v.MergeCandidates = v.MergeCandidates[:50]
	}
	v.Submission = ticket
	// Task links keep all validated navigation context, without the fragment marker.
	linkQuery := url.Values{}
	for key, values := range query {
		linkQuery[key] = append([]string(nil), values...)
	}
	linkQuery.Del("partial")
	if len(linkQuery) > 0 {
		v.TaskQuery = "?" + linkQuery.Encode()
	}
	v.Task = task
	v.Query = linkQuery
	if form != nil {
		v.Values = form.Values
	}
	if actionErr != nil {
		v.Error = adminweb.PublicError(actionErr)
		if errors.Is(actionErr, errInvalidListenTimezone) {
			v.Error = "Invalid time zone. Use an IANA name such as America/Sao_Paulo."
		}
		if action == "listen-add" && errors.Is(actionErr, db.ErrConflict) {
			v.AmbiguousTime = true
			v.Error = "This local time occurs twice. Specify the UTC offset."
		}
		// A corrected MBID owned by another recording becomes a reviewed merge offer (ISSUE-243).
		if taken, ok := errors.AsType[*db.RecordingMBIDTakenError](actionErr); ok {
			v.MergeOffer = taken.Occurrence
			v.Error = "This MusicBrainz ID already belongs to another recording. Review a merge into it instead."
		} else if action == "recording-mbid" && errors.Is(actionErr, db.ErrConflict) {
			v.Error = "This recording is shared with other tracks. Separate this track first."
		}
		if action == "merge-undo" {
			v.Error = mergeUndoError(actionErr, v.Error)
		}
		if action == "metadata" && form != nil {
			v.MBID = form.SingleValue("mbid")
			if kind == "album" {
				v.Various = form.SingleValue("various") == "1"
			}
		}
	}
	status := http.StatusOK
	if actionErr != nil {
		status = adminweb.ErrorStatus(actionErr)
	}
	v.Section = section
	// Task fragments already carry their own form tokens and have no sidebar.
	if v.Section == "" {
		v.Nav = h.navigation(r, identity, profile, "")
	}
	h.renderMedia(w, status, v)
}
