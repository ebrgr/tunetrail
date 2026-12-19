package adminui

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/adminweb"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/models"
)

const (
	msgMergeUndone   = "Merge undone."
	msgMergeChanged  = "These listens were changed after this merge, so it cannot be undone. If a later merge moved them, undo that one first."
	msgMergeNotFound = "This merge can no longer be undone: it expired or was already undone."
)

// mergeUndoTrack names one side of a merge; merged tracks often share a title, so the artists,
// release and ID tell them apart.
type mergeUndoTrack struct {
	ID             int32
	Name, Album    string
	Artists        []*models.Artist
	Removed, Alone bool
}

type mergeUndo struct {
	Source, Destination mergeUndoTrack
	ExpiresAt           time.Time
}

// trackMergeUndos describes the merges of this track that can still be undone (ISSUE-346).
func (h *Handler) trackMergeUndos(ctx context.Context, id int32) ([]mergeUndo, error) {
	store, ok := h.store.(db.TrackMergeUndoStore)
	if !ok {
		return nil, nil
	}
	merges, err := store.UndoableTrackMerges(ctx, id)
	if err != nil {
		return nil, err
	}
	out := make([]mergeUndo, 0, len(merges))
	for _, merge := range merges {
		item := mergeUndo{ExpiresAt: merge.ExpiresAt}
		if item.Source, err = h.describeMergeSide(ctx, merge.Source); err != nil {
			return nil, err
		}
		if item.Destination, err = h.describeMergeSide(ctx, merge.Destination); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

// describeMergeSide keeps a deleted side listed, because the remaining occurrences can still be restored.
func (h *Handler) describeMergeSide(ctx context.Context, id int32) (mergeUndoTrack, error) {
	track, err := h.store.GetTrack(ctx, db.GetTrackOpts{ID: id})
	if errors.Is(err, db.ErrNotFound) {
		return mergeUndoTrack{ID: id, Removed: true}, nil
	}
	if err != nil {
		return mergeUndoTrack{}, err
	}
	out := mergeUndoTrack{ID: id, Name: track.Title, Alone: track.AlbumID == 0}
	if !out.Alone {
		album, err := h.store.GetAlbum(ctx, db.GetAlbumOpts{ID: track.AlbumID})
		if err != nil {
			return out, err
		}
		out.Album = album.Title
	}
	out.Artists, err = h.store.GetArtistsForTrack(ctx, id)
	return out, err
}

// undoTrackMerge reverses a listed pair. The pair comes from hidden fields, never typed, and must
// include the track whose page submitted it; the service repeats the merge's authorization.
func (h *Handler) undoTrackMerge(r *http.Request, identity admin.Identity, p *models.ListeningProfile, f *adminweb.PreparedForm, kind string, id int32) error {
	store, ok := h.store.(db.TrackMergeUndoStore)
	if kind != "track" || !ok || !fields(f, "profile_id", "profile_slug", "source", "destination") {
		return db.ErrInvalidInput
	}
	source, err := parseID(f.SingleValue("source"))
	if err != nil {
		return err
	}
	destination, err := parseID(f.SingleValue("destination"))
	if err != nil {
		return err
	}
	if source != id && destination != id {
		return db.ErrInvalidInput
	}
	if err := admin.UndoTrackMerge(r.Context(), store, identity.User, source, destination); err != nil {
		return err
	}
	h.putNotice(identity.SessionID, p.ID, msgMergeUndone)
	return nil
}

// mergeUndoError replaces the generic conflict and not-found texts with what the user can do.
func mergeUndoError(err error, fallback string) string {
	switch {
	case errors.Is(err, db.ErrConflict):
		return msgMergeChanged
	case errors.Is(err, db.ErrNotFound):
		return msgMergeNotFound
	}
	return fallback
}
