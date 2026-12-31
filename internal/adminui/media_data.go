package adminui

import (
	"context"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/adminweb"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/models"
)

// loadMediaItem reads shared metadata and, for the listen list, the authorized profile's events.
func (h *Handler) loadMediaItem(requestContext context.Context, identity admin.Identity, v *mediaView, section string) error {
	ctx := db.WithoutProfile(requestContext)
	kind, id, task := v.Kind, v.ID, v.Task
	var err error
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
				page, err = h.store.GetListensPaginated(db.WithProfile(requestContext, v.Profile.ID), db.GetItemsOpts{TrackID: int(id), Page: 1, Limit: 25, Timeframe: db.Timeframe{Period: db.PeriodAllTime}})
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
	return err
}

// loadMediaQuery validates the editor query and loads the search or listen selection it requests.
func (h *Handler) loadMediaQuery(ctx context.Context, v *mediaView, rawQuery string) error {
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		return db.ErrInvalidInput
	}
	for key, values := range q {
		switch key {
		case "artist_query", "tz", "merge_query", "listen_at", "event_id", "history_return", "partial":
		default:
			return db.ErrInvalidInput
		}
		if len(values) != 1 || len(values[0]) > 4096 || (key == "artist_query" && v.Kind != "track") {
			return db.ErrInvalidInput
		}
	}
	if len(q.Get("merge_query")) > 100 || len(q.Get("artist_query")) > 100 {
		return db.ErrInvalidInput
	}

	shared := db.WithoutProfile(ctx)
	v.MergeQuery = strings.TrimSpace(q.Get("merge_query"))
	// Opening merge starts with the current name, as in the reference UI.
	if v.Task == "merge" && !q.Has("merge_query") && len(v.Name) <= 100 {
		v.MergeQuery = v.Name
	}
	if v.MergeQuery != "" {
		err = h.loadMediaMergeCandidates(shared, v)
	}
	// Listen query validation takes precedence over a merge search error.
	if v.Task == "listen" && !q.Has("listen_at") {
		return db.ErrInvalidInput
	}
	for _, key := range []string{"listen_at", "event_id", "history_return", "tz"} {
		if q.Has(key) && q.Get(key) == "" {
			return db.ErrInvalidInput
		}
	}
	if err != nil {
		return err
	}
	if q.Get("listen_at") != "" {
		if err := h.loadMediaFocusListen(ctx, v, q); err != nil {
			return err
		}
	}
	if q.Get("history_return") != "" {
		v.HistoryReturn = adminweb.SafeHistoryReturn(q.Get("history_return"), v.Profile.Slug)
		if v.HistoryReturn == "" {
			return db.ErrInvalidInput
		}
	}
	v.ArtistQuery = strings.TrimSpace(q.Get("artist_query"))
	if v.ArtistQuery != "" {
		v.ArtistResults, err = h.store.SearchArtists(shared, v.ArtistQuery, db.SearchLimit)
	}
	return err
}

// loadMediaMergeCandidates excludes the current item and prepares the standalone MBID choices.
func (h *Handler) loadMediaMergeCandidates(ctx context.Context, v *mediaView) error {
	switch v.Kind {
	case "artist":
		found, err := h.store.SearchArtists(ctx, v.MergeQuery, db.SearchLimit)
		for _, x := range found {
			if x.ID != v.ID {
				v.MergeCandidates = append(v.MergeCandidates, mergeCandidate{ID: x.ID, Name: x.Name, Image: x.Image.Small})
			}
		}
		return err
	case "album":
		found, err := h.store.SearchAlbums(ctx, v.MergeQuery, db.SearchLimit)
		for _, x := range found {
			if x.ID != v.ID {
				v.MergeCandidates = append(v.MergeCandidates, mergeCandidate{ID: x.ID, Name: x.Title, Image: x.Image.Small, Artists: x.Artists})
			}
		}
		return err
	case "track":
		found, err := h.store.SearchTracks(ctx, v.MergeQuery)
		for _, x := range found {
			if x.ID == v.ID {
				continue
			}
			candidate := mergeCandidate{ID: x.ID, Name: x.Title, Image: x.Image.Small, Artists: x.Artists, Standalone: x.AlbumID == 0}
			// Offer the existing cleanup only for the standalone side of two identified recordings.
			if v.MBID != "" && x.MbzID != nil && v.MBID != x.MbzID.String() {
				if v.Standalone {
					candidate.ClearMBID = "1"
				} else if candidate.Standalone {
					candidate.ClearMBID = "destination"
				}
			}
			v.MergeCandidates = append(v.MergeCandidates, candidate)
		}
		return err
	}
	return nil
}

// loadMediaFocusListen verifies the selection and reads its provenance in the authorized profile.
func (h *Handler) loadMediaFocusListen(ctx context.Context, v *mediaView, q url.Values) error {
	if v.Kind != "track" {
		return db.ErrInvalidInput
	}
	stamp, err := strconv.ParseInt(q.Get("listen_at"), 10, 64)
	if err != nil {
		return db.ErrInvalidInput
	}
	if v.Task != "listen" && v.Task != "" {
		return nil
	}
	at := time.Unix(stamp, 0)
	found, err := h.store.GetListensPaginated(db.WithProfile(ctx, v.Profile.ID), db.GetItemsOpts{TrackID: int(v.ID), EventID: q.Get("event_id"), Page: 1, Limit: 1, Timeframe: db.Timeframe{Resolved: true, From: at, To: at}})
	if err != nil {
		return err
	}
	if len(found.Items) != 1 {
		return db.ErrNotFound
	}
	if found.TotalCount > 1 {
		// A legacy selection cannot choose between distinct events.
		return db.ErrConflict
	}
	v.FocusListen = found.Items[0]
	v.Provenance, err = h.store.ListenProvenance(db.WithoutProfile(ctx), v.Profile.ID, v.ID, stamp, v.FocusListen.EventID)
	return err
}
