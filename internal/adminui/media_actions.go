package adminui

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/adminweb"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/models"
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

// editMediaAlias routes the three alias operations through the same catalog edit.
func (h *Handler) editMediaAlias(r *http.Request, m mediaMutation) error {
	if !fields(m.form, "profile_id", "profile_slug", "alias") {
		return db.ErrInvalidInput
	}
	op := strings.TrimPrefix(m.action, "alias-")
	return admin.EditAlias(r.Context(), h.store, m.identity.User, m.kind, m.id, op, m.form.SingleValue("alias"))
}

// updateMediaMetadata accepts the compilation flag only for albums.
func (h *Handler) updateMediaMetadata(r *http.Request, m mediaMutation) error {
	if !fields(m.form, "profile_id", "profile_slug", "mbid", "various") {
		return db.ErrInvalidInput
	}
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
	if m.kind != "track" || !fields(m.form, "profile_id", "profile_slug", "mbid") {
		return db.ErrInvalidInput
	}
	return admin.SetOccurrenceRecordingMBID(r.Context(), h.store, m.identity.User, m.id, m.form.SingleValue("mbid"))
}

// linkMediaCredit identifies an existing occurrence credit by its position and name.
func (h *Handler) linkMediaCredit(r *http.Request, m mediaMutation) error {
	if m.kind != "track" || !fields(m.form, "profile_id", "profile_slug", "position", "credit_name", "artist_id") {
		return db.ErrInvalidInput
	}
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
	if m.kind != "track" || !fields(m.form, "profile_id", "profile_slug", "artist_id") {
		return db.ErrInvalidInput
	}
	artist, err := parseID(m.form.SingleValue("artist_id"))
	if err != nil {
		return err
	}
	return admin.ChangeTrackArtist(r.Context(), h.store, m.identity.User, m.id, artist, m.action == "artist-add")
}

// setMediaPrimaryArtist accepts only the two explicit primary flag values.
func (h *Handler) setMediaPrimaryArtist(r *http.Request, m mediaMutation) error {
	if !fields(m.form, "profile_id", "profile_slug", "artist_id", "primary") {
		return db.ErrInvalidInput
	}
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
