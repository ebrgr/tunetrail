package adminui

import (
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
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/ebrgr/tunetrail/internal/webquery"
)

// mediaMutation carries the authenticated target and parsed input for a media action.
type mediaMutation struct {
	identity admin.Identity
	profile  *models.ListeningProfile
	kind     string
	id       int32
	action   string
	form     *adminweb.PreparedForm
	returnTo string
}

// mediaActions defines the item kinds and fields accepted by the shared form checks.
var mediaActions = map[string]struct {
	onlyKind, excludedKind string
	fields                 []string
	run                    func(*Handler, *http.Request, mediaMutation) error
}{
	"alias-add":       {fields: []string{"alias"}, run: (*Handler).editMediaAlias},
	"alias-primary":   {fields: []string{"alias"}, run: (*Handler).editMediaAlias},
	"alias-delete":    {fields: []string{"alias"}, run: (*Handler).editMediaAlias},
	"metadata":        {fields: []string{"mbid", "various"}, run: (*Handler).updateMediaMetadata},
	"recording-mbid":  {onlyKind: "track", fields: []string{"mbid"}, run: (*Handler).setMediaRecordingMBID},
	"merge-undo":      {onlyKind: "track", fields: []string{"source", "destination"}, run: (*Handler).undoTrackMerge},
	"credit-link":     {onlyKind: "track", fields: []string{"position", "credit_name", "artist_id"}, run: (*Handler).linkMediaCredit},
	"artist-add":      {onlyKind: "track", fields: []string{"artist_id"}, run: (*Handler).changeMediaTrackArtist},
	"artist-remove":   {onlyKind: "track", fields: []string{"artist_id"}, run: (*Handler).changeMediaTrackArtist},
	"primary-artist":  {fields: []string{"artist_id", "primary"}, run: (*Handler).setMediaPrimaryArtist},
	"listen-add":      {onlyKind: "track", fields: []string{"local_time", "timezone", "offset"}, run: (*Handler).addMediaListen},
	"listen-delete":   {onlyKind: "track", fields: []string{"unix", "event_id", "confirm"}, run: (*Handler).deleteMediaListen},
	"artwork-refetch": {excludedKind: "track", run: (*Handler).refetchMediaArtwork},
	"artwork":         {fields: []string{"image", "image_url"}, run: (*Handler).replaceMediaArtwork},
}

// mediaAction dispatches only after the route has authorized access and the form passes its checks.
func (h *Handler) mediaAction(w http.ResponseWriter, r *http.Request, identity admin.Identity, p *models.ListeningProfile, kind string, id int32, action string) {
	max := int64(8192)
	if action == "artwork" {
		// Acquire capacity before parsing or buffering an artwork form.
		ctx, release, err := admin.AcquireImageAdmission(r.Context())
		if err != nil {
			h.fail(w, err)
			return
		}
		defer release()
		r = r.WithContext(ctx)
		max = admin.MaxArtworkBytes + (1 << 20)
	}
	f, err := h.csrf.ParseSessionForm(w, r, identity, adminweb.FormLimits{MaxBytes: max, TempDir: h.tempDir})
	if err != nil {
		h.fail(w, err)
		return
	}
	defer f.Close()
	if err = h.consumeSubmission(identity.SessionID, f.SingleValue("submission_token")); err != nil {
		h.fail(w, err)
		return
	}
	returnTo := adminweb.SafeReturn(f.SingleValue("return_to"))
	expected := fmt.Sprintf("/%s/manage/%s/%d", url.PathEscape(p.Slug), kind, id)
	if f.SingleValue("return_to") != "" && returnTo == "" {
		h.fail(w, db.ErrInvalidInput)
		return
	}
	if returnTo != "" {
		parsed, e := url.Parse(returnTo)
		if e != nil {
			h.fail(w, db.ErrInvalidInput)
			return
		}
		destination := strings.Split(strings.TrimPrefix(parsed.Path, "/"), "/")
		isTask := parsed.Path == expected || strings.HasPrefix(parsed.Path, expected+"/") && adminweb.MediaTaskAllowed(kind, strings.TrimPrefix(parsed.Path, expected+"/"))
		isHistory := action == "listen-delete" && adminweb.SafeHistoryReturn(returnTo, p.Slug) != ""
		if !isTask && !isHistory {
			h.fail(w, db.ErrInvalidInput)
			return
		}
		// The form's return context can also choose an editor to render after a mutation.
		if isTask {
			read := r.Clone(r.Context())
			read.Method, read.URL = http.MethodGet, parsed
			if err := admin.AuthorizeAction(identity.User, mediaCapability(read, destination), p); err != nil {
				h.failForSession(w, r, identity, err)
				return
			}
		}
	}
	f.Values.Del("return_to")
	if f.SingleValue("profile_id") != strconv.FormatInt(int64(p.ID), 10) || f.SingleValue("profile_slug") != p.Slug {
		h.fail(w, db.ErrConflict)
		return
	}
	m := mediaMutation{identity: identity, profile: p, kind: kind, id: id, action: action, form: f, returnTo: returnTo}
	spec, ok := mediaActions[action]
	if !ok {
		textError(w, "item not found", http.StatusNotFound)
		return
	}
	// Keep kind restrictions ahead of each action's field allowlist.
	kindAllowed := (spec.onlyKind == "" || kind == spec.onlyKind) && (spec.excludedKind == "" || kind != spec.excludedKind)
	if !kindAllowed || !fields(f, append([]string{"profile_id", "profile_slug"}, spec.fields...)...) {
		err = db.ErrInvalidInput
	} else {
		err = spec.run(h, r, m)
	}
	h.finishMediaAction(w, r, m, expected, err)
}

// finishMediaAction retains the submitted input on error and refreshes successful fragments.
func (h *Handler) finishMediaAction(w http.ResponseWriter, r *http.Request, m mediaMutation, expected string, err error) {
	// A deleted listen has no detail fragment; acknowledge it without rerendering a missing record.
	if err == nil && m.action == "listen-delete" && dialogRequested(r) {
		w.Header().Set("X-TuneTrail-Listen-Deleted", m.form.SingleValue("unix"))
		w.WriteHeader(http.StatusNoContent)
		return
	}
	// Dialog mutations refresh the task, keeping its return context and issuing a fresh ticket.
	section := ""
	if adminweb.FragmentRequested(r) {
		section = actionSection(m.action)
		if dialogRequested(r) {
			section = "task"
		}
	}
	if err != nil || section != "" {
		if err == nil {
			// Success: fresh section without the submitted values, keeping the return context.
			m.form.Values = url.Values{}
		}
		if m.returnTo != "" {
			m.form.Values.Set("return_to", m.returnTo)
		}
		h.mediaPage(w, r, m.identity, m.profile, m.kind, m.id, m.form, m.action, err, section)
		return
	}
	target := h.mediaActionTarget(r, m, expected)
	http.Redirect(w, r, target, http.StatusSeeOther) //nolint:gosec // SafeReturn checked the address, or it is built from the slug and a numeric ID
}

// mediaActionTarget preserves the task, history pagination and section anchor on full-page success.
func (h *Handler) mediaActionTarget(r *http.Request, m mediaMutation, expected string) string {
	action, p, returnTo := m.action, m.profile, m.returnTo
	target := expected + "/" + actionTask(action)
	if returnTo != "" {
		target = returnTo
		backTask, _ := url.Parse(target) // The shared form checks already parsed this return URL.
		if backTask.Path == expected {
			backTask.Path += "/" + actionTask(action)
			target = backTask.String()
		}
		if action == "listen-delete" {
			back, _ := url.Parse(returnTo) // The shared form checks already parsed this return URL.
			if back.Path == "/"+p.Slug+"/listens" {
				queryReq := r.Clone(r.Context())
				queryReq.URL = back
				opts, _, parseErr := webquery.HTML(queryReq, false, h.forcedTimezone)
				if parseErr == nil {
					remaining, e := h.store.GetListensPaginated(db.WithProfile(r.Context(), p.ID), opts)
					if e == nil {
						last := max(1, int((remaining.TotalCount+int64(opts.Limit)-1)/int64(opts.Limit)))
						if opts.Page > last {
							q := back.Query()
							q.Set("page", strconv.Itoa(last))
							back.RawQuery = q.Encode()
							target = back.String()
						}
					}
				}
			}
		}
	}
	// A removed selected listen no longer has a detail page; return to its personal list.
	if action == "listen-delete" {
		u, e := url.Parse(target)
		if e == nil && strings.HasPrefix(u.Path, expected+"/") {
			if u.Path == expected+"/listen" {
				u.Path = expected + "/listens"
			}
			q := u.Query()
			q.Del("listen_at")
			q.Del("event_id")
			u.RawQuery = q.Encode()
			target = u.String()
		}
	}
	if action == "listen-delete" {
		target = h.historyMediaDestination(r.Context(), p, target)
	}
	// Without JavaScript, come back to the edited section instead of the top (ISSUE-124).
	if anchor := actionSection(action); anchor != "" {
		if u, e := url.Parse(target); e == nil && strings.HasPrefix(u.Path, expected+"/") {
			u.Fragment = anchor
			target = u.String()
		}
	}
	return target
}

// actionSection names legacy editor sections; artwork keeps its full-page fallback.
// Dialog requests render the complete task instead.
func actionSection(action string) string {
	switch action {
	case "alias-add", "alias-primary", "alias-delete":
		return "aliases"
	case "metadata":
		return "metadata"
	case "artist-add", "artist-remove", "credit-link", "primary-artist":
		return "artists"
	case "recording-mbid":
		return "recording"
	case "listen-add", "listen-delete":
		return "listens"
	}
	return ""
}

// actionTask preserves old mutation endpoints while selecting their full-page destination.
func actionTask(action string) string {
	switch action {
	case "listen-add":
		return "add-listen"
	case "listen-delete":
		return "listens"
	case "artwork", "artwork-refetch":
		return "image"
	case "merge-undo":
		return "merge"
	default:
		return "edit"
	}
}

// editMediaAlias routes the three alias operations through the same catalog edit.
func (h *Handler) editMediaAlias(r *http.Request, m mediaMutation) error {
	op := strings.TrimPrefix(m.action, "alias-")
	return admin.EditAlias(r.Context(), h.store, m.identity.User, m.kind, m.id, op, m.form.SingleValue("alias"))
}

// updateMediaMetadata accepts the compilation flag only for albums.
func (h *Handler) updateMediaMetadata(r *http.Request, m mediaMutation) error {
	var various *bool
	if m.kind == "album" {
		v := m.form.SingleValue("various")
		if v != "0" && v != "1" {
			return db.ErrInvalidInput
		}
		b := v == "1"
		various = &b
	}
	return admin.UpdateMediaMetadata(r.Context(), h.store, m.identity.User, m.kind, m.id, m.form.SingleValue("mbid"), various)
}

// setMediaRecordingMBID edits the recording identity behind a track occurrence.
func (h *Handler) setMediaRecordingMBID(r *http.Request, m mediaMutation) error {
	return admin.SetOccurrenceRecordingMBID(r.Context(), h.store, m.identity.User, m.id, m.form.SingleValue("mbid"))
}

// linkMediaCredit identifies an existing occurrence credit by its position and name.
func (h *Handler) linkMediaCredit(r *http.Request, m mediaMutation) error {
	artist, err := parseID(m.form.SingleValue("artist_id"))
	position, positionErr := strconv.Atoi(m.form.SingleValue("position"))
	if positionErr != nil || position < 0 {
		return db.ErrInvalidInput
	}
	if err != nil {
		return err
	}
	return admin.LinkOccurrenceCredit(r.Context(), h.store, m.identity.User, m.id, position, m.form.SingleValue("credit_name"), artist)
}

// changeMediaTrackArtist adds or removes a track's existing catalog artist association.
func (h *Handler) changeMediaTrackArtist(r *http.Request, m mediaMutation) error {
	artist, err := parseID(m.form.SingleValue("artist_id"))
	if err != nil {
		return err
	}
	return admin.ChangeTrackArtist(r.Context(), h.store, m.identity.User, m.id, artist, m.action == "artist-add")
}

// setMediaPrimaryArtist accepts only the two explicit primary flag values.
func (h *Handler) setMediaPrimaryArtist(r *http.Request, m mediaMutation) error {
	artist, err := parseID(m.form.SingleValue("artist_id"))
	if err != nil {
		return err
	}
	v := m.form.SingleValue("primary")
	if v != "0" && v != "1" {
		return db.ErrInvalidInput
	}
	return admin.SetMediaArtistPrimary(r.Context(), h.store, m.identity.User, m.kind, m.id, artist, v == "1")
}

// addMediaListen uses the editor's effective timezone when the form omits it.
func (h *Handler) addMediaListen(r *http.Request, m mediaMutation) error {
	f := m.form
	zone := f.SingleValue("timezone")
	if zone == "" {
		zoneRequest := r.Clone(r.Context())
		pageURL := *r.URL
		if saved, parseErr := url.Parse(m.returnTo); parseErr == nil {
			pageURL.RawQuery = saved.RawQuery
			if savedZone := saved.Query().Get("tz"); savedZone != "" {
				if _, zoneErr := time.LoadLocation(savedZone); zoneErr != nil {
					return errInvalidListenTimezone
				}
			}
		}
		zoneRequest.URL = &pageURL
		zone = webquery.TimezoneWithForce(zoneRequest, h.forcedTimezone).String()
	}
	if _, err := time.LoadLocation(zone); err != nil {
		return errInvalidListenTimezone
	}
	at, err := admin.LocalListenTime(f.SingleValue("local_time"), zone, f.SingleValue("offset"))
	if err != nil {
		return err
	}
	inserted, err := admin.ManualListen(r.Context(), h.store, m.identity.User, m.profile.ID, m.id, at, "")
	if err != nil {
		return err
	}
	if inserted {
		h.putNotice(m.identity.SessionID, m.profile.ID, "Listen added.")
	} else {
		h.putNotice(m.identity.SessionID, m.profile.ID, "This listen already exists.")
	}
	return nil
}

// deleteMediaListen supports exact event IDs as well as legacy timestamp-only forms.
func (h *Handler) deleteMediaListen(r *http.Request, m mediaMutation) error {
	f := m.form
	if f.SingleValue("confirm") != "1" {
		return db.ErrInvalidInput
	}
	unix, err := strconv.ParseInt(f.SingleValue("unix"), 10, 64)
	if err != nil {
		return db.ErrInvalidInput
	}
	at := time.Unix(unix, 0)
	// Forms with an event ID address an exact event even when the second is shared.
	if event := f.SingleValue("event_id"); event != "" {
		ctx := db.WithProfile(r.Context(), m.profile.ID)
		found, err := h.store.GetListensPaginated(ctx, db.GetItemsOpts{TrackID: int(m.id), EventID: event, Page: 1, Limit: 1, Timeframe: db.Timeframe{Resolved: true, From: at, To: at}})
		if err != nil {
			return err
		}
		if len(found.Items) != 1 {
			return db.ErrNotFound
		}
		if _, err := admin.AuthorizeProfile(ctx, h.store, m.identity.User, m.profile.ID); err != nil {
			return err
		}
		if err := h.store.DeleteListenEvent(ctx, event); err != nil {
			return err
		}
	} else if err := admin.RemovePersonalListen(r.Context(), h.store, m.identity.User, m.profile.ID, m.id, at); err != nil {
		return err
	}
	h.putNotice(m.identity.SessionID, m.profile.ID, "Listen deleted.")
	return nil
}

// refetchMediaArtwork limits provider lookups to artists and albums.
func (h *Handler) refetchMediaArtwork(r *http.Request, m mediaMutation) error {
	return h.refetchImage(r.Context(), m.identity, m.profile.ID, m.kind, m.id)
}

// replaceMediaArtwork passes the staged upload or URL to the artwork service.
// A URL is requested with the same public identification as automatic image downloads (#145).
func (h *Handler) replaceMediaArtwork(r *http.Request, m mediaMutation) error {
	var reader io.Reader
	file, err := openImage(m.form)
	if err != nil {
		return err
	}
	if file != nil {
		defer file.Close()
		reader = file
	}
	_, err = admin.ReplaceArtwork(r.Context(), h.store, h.imageCache, m.identity.User, m.kind, m.id, m.form.SingleValue("image_url"), reader, admin.ArtworkClient{UserAgent: h.userAgent})
	return err
}
