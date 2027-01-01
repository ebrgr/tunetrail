package adminui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/adminweb"
	"github.com/ebrgr/tunetrail/internal/catalog"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/ebrgr/tunetrail/internal/imagepipeline"
	"github.com/ebrgr/tunetrail/internal/importer"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/google/uuid"
)

const (
	healthImagesTab    = "images"
	healthImagesAction = "/admin/health/image-refetch"
)

// imagesPageSize is the number of items on one page of the Images tab.
const imagesPageSize = 20

// Reasons an item is on the Images tab (#18).
const (
	imageReasonNone    = "none"
	imageReasonFile    = "file"
	imageReasonAddress = "address"
)

// imagesPage is the Images tab of Health: the artists or albums of the shared catalog that have
// no image, or whose image cannot be shown (ISSUE-308, #18). Pages continue after an ID.
type imagesPage struct {
	Kind            string
	Artists, Albums int64
	Items           []imageRow
	After, Next     int32
}

type imageRow struct {
	ID     int32
	Name   string
	By     string
	Reason string
	// Kept is an upload or a cover of unknown origin: a search never replaces it, so none is offered.
	Kept bool
}

// imageReason tells why an item has no image to show, or "" when it has one. It reads only the
// record and local files: the page never contacts an image address (#18).
func (h *Handler) imageReason(item db.ImageItem) string {
	if item.Image == "" {
		return imageReasonNone
	}
	id, err := uuid.Parse(item.Image)
	if err != nil {
		return ""
	}
	switch h.imageCache.RecordedFileState(id) {
	case imagecache.FileMissing:
		return imageReasonFile
	case imagecache.AddressGone:
		return imageReasonAddress
	}
	return ""
}

// imageKind validates the list selector; artists are the default.
func imageKind(raw string) (string, error) {
	switch raw {
	case "", "artist":
		return "artist", nil
	case "album":
		return "album", nil
	}
	return "", db.ErrInvalidInput
}

// imageAfter reads the ID the list continues after; empty starts at the beginning.
func imageAfter(raw string) (int32, error) {
	if raw == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(raw, 10, 32)
	if err != nil || n < 0 {
		return 0, db.ErrInvalidInput
	}
	return int32(n), nil
}

// healthImages renders the Images tab. It edits the shared catalog, so it needs catalog
// management, and it reads none of the selected profile's diagnostics.
func (h *Handler) healthImages(w http.ResponseWriter, r *http.Request, identity admin.Identity, profile *models.ListeningProfile) {
	if err := admin.AuthorizeAction(identity.User, admin.ManageCatalog, nil); err != nil {
		h.failForSession(w, r, identity, err)
		return
	}
	kind, err := imageKind(r.URL.Query().Get("kind"))
	if err != nil {
		h.fail(w, err)
		return
	}
	after, err := imageAfter(r.URL.Query().Get("after"))
	if err != nil {
		h.fail(w, err)
		return
	}
	page, err := h.missingImages(db.WithoutProfile(r.Context()), kind, after)
	if err != nil {
		h.fail(w, err)
		return
	}
	token, err := h.csrf.SessionToken(identity)
	if err != nil {
		h.fail(w, err)
		return
	}
	data := view{
		Tab: healthImagesTab, Images: page, CatalogAccess: true, Health: &db.IngestHealth{},
		Profile: profile, User: identity.User, CSRF: token, Nav: h.navigation(r, identity, profile, "health"),
	}
	if text, warning := h.takeTonedNotice(identity.SessionID, profile.ID, i18n.ViewOf(w)); warning {
		data.Warning = text
	} else {
		data.Notice = text
	}
	h.render(w, http.StatusOK, data)
}

// missingImages reads one page of items without an image to show and the totals of both kinds.
func (h *Handler) missingImages(ctx context.Context, kind string, after int32) (*imagesPage, error) {
	page := &imagesPage{Kind: kind, After: after}
	for _, list := range []struct {
		kind  string
		total *int64
	}{{"artist", &page.Artists}, {"album", &page.Albums}} {
		items, err := h.store.ImageItems(ctx, list.kind)
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			// Looking at the files of a large catalog stops when the browser leaves.
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			reason := h.imageReason(item)
			if reason == "" {
				continue
			}
			*list.total++
			if list.kind != kind || item.ID <= after {
				continue
			}
			if len(page.Items) == imagesPageSize {
				page.Next = page.Items[imagesPageSize-1].ID
				continue
			}
			page.Items = append(page.Items, imageRow{ID: item.ID, Name: item.Name, Reason: reason,
				Kept: !catalog.ReplaceableCover(db.ImageRecord{Image: item.Image, Source: item.Source})})
		}
	}
	if kind != "album" {
		return page, nil
	}
	for i := range page.Items {
		artists, err := h.store.GetArtistsForAlbum(ctx, page.Items[i].ID)
		if err != nil {
			return nil, err
		}
		names := make([]string, 0, len(artists))
		for _, artist := range artists {
			names = append(names, artist.Name)
		}
		page.Items[i].By = strings.Join(names, ", ")
	}
	return page, nil
}

// refetchFromHealth runs one lookup from the list and returns to the same page of it.
func (h *Handler) refetchFromHealth(w http.ResponseWriter, r *http.Request, identity admin.Identity, profile int32, form *adminweb.PreparedForm) {
	if err := admin.AuthorizeAction(identity.User, admin.ManageCatalog, nil); err != nil {
		h.failForSession(w, r, identity, err)
		return
	}
	id, idErr := parseID(form.SingleValue("id"))
	kind, kindErr := imageKind(form.SingleValue("kind"))
	after, afterErr := imageAfter(form.SingleValue("after"))
	if idErr != nil || kindErr != nil || afterErr != nil || !fields(form, "kind", "id", "after") {
		h.fail(w, db.ErrInvalidInput)
		return
	}
	if err := h.refetchImage(r.Context(), identity, profile, kind, id); err != nil {
		h.failForSession(w, r, identity, err)
		return
	}
	target := fmt.Sprintf("/admin/health?profile=%d&tab=%s&kind=%s", profile, healthImagesTab, kind)
	if after > 0 {
		target += fmt.Sprintf("&after=%d", after)
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// refetchMessages are the results of one lookup; only "saved" is a success.
var refetchMessages = map[catalog.RefetchOutcome]struct{ key, text string }{
	catalog.RefetchSaved:          {"admin.images.saved", "Image saved for {{.Name}}."},
	catalog.RefetchUnchanged:      {"admin.images.unchanged", "The source returned the current image of {{.Name}}. Nothing changed."},
	catalog.RefetchNotFound:       {"admin.images.not_found", "No source returned an image for {{.Name}}: none was found, or the sources are unavailable or disabled. Nothing changed."},
	catalog.RefetchDownloadFailed: {"admin.images.download_failed", "An image was found for {{.Name}}, but it could not be downloaded. Nothing changed."},
	catalog.RefetchProtected:      {"admin.images.protected", "The image of {{.Name}} was uploaded or has an unknown origin, so it is kept."},
	catalog.RefetchBusy:           {"admin.images.busy", "The image of {{.Name}} changed during the search, or a package is being restored. Nothing was replaced. Try again."},
	refetchTimedOut:               {"admin.images.timeout", "The search for {{.Name}} took too long, or image processing is busy. Nothing changed. Try again."},
}

const refetchTimedOut catalog.RefetchOutcome = "timeout"

// refetchImage runs a lookup with the handler's providers and leaves a session notice. A package restore
// puts original covers back, so nothing is guessed while one is running.
func (h *Handler) refetchImage(ctx context.Context, identity admin.Identity, profile int32, kind string, id int32) error {
	name, err := h.imageItemName(db.WithoutProfile(ctx), kind, id)
	if err != nil {
		return err
	}
	outcome := catalog.RefetchBusy
	if !importer.PackageRestoreActive() {
		outcome, err = admin.RefetchArtwork(ctx, h.store, h.imageSources, h.imageCache, identity.User, kind, id, importer.PackageRestoreActive)
		// The request itself may still be alive when only the lookup deadline expired.
		if ctx.Err() == nil && (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, imagepipeline.ErrBusy)) {
			outcome, err = refetchTimedOut, nil
		}
		if err != nil {
			return err
		}
	}
	message := refetchMessages[outcome]
	h.putNoticeData(identity.SessionID, profile, message.key, message.text,
		map[string]any{"Name": name, noticeWarning: outcome != catalog.RefetchSaved})
	return nil
}

func (h *Handler) imageItemName(ctx context.Context, kind string, id int32) (string, error) {
	if kind == "artist" {
		artist, err := h.store.GetArtist(ctx, db.GetArtistOpts{ID: id})
		if err != nil {
			return "", err
		}
		return artist.Name, nil
	}
	album, err := h.store.GetAlbum(ctx, db.GetAlbumOpts{ID: id})
	if err != nil {
		return "", err
	}
	return album.Title, nil
}

// refetchControl tells the artwork task which lookup control to offer: "missing" for an item
// without image, "replace" for a replaceable cover, "kept" for one that is never replaced.
func (h *Handler) refetchControl(ctx context.Context, kind string, id int32) (string, error) {
	record, err := h.store.ImageRecord(ctx, kind, id)
	if err != nil {
		return "", err
	}
	switch {
	case record.Image == "":
		return "missing", nil
	case catalog.ReplaceableCover(record):
		return "replace", nil
	}
	return "kept", nil
}
