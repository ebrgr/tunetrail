package handlers

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/ebrgr/tunetrail/engine/middleware"
	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/imagepipeline"
	"github.com/ebrgr/tunetrail/internal/imageurl"
	"github.com/ebrgr/tunetrail/internal/imagework"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/utils"
	"github.com/google/uuid"
)

const displayCoverPath = "/apis/tunetrail/v1/display/cover"

type displayState struct {
	Token      string `json:"token"`
	Playing    bool   `json:"playing"`
	TrackName  string `json:"trackName,omitempty"`
	ArtistName string `json:"artistName,omitempty"`
	AlbumName  string `json:"albumName,omitempty"`
	Duration   int32  `json:"duration,omitempty"`
	StartedAt  int64  `json:"startedAt,omitempty"`
	ImageURL   string `json:"imageUrl,omitempty"`
}

// DisplayHandler answers the now-playing poll of a network display (ISSUE-389).
// A poll carrying the current token gets 204. imageUrl is relative and names the
// image, so a track change can never pair old text with new artwork.
func DisplayHandler(store db.TrackStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		now, err := listening.ReadNowPlaying(r.Context(), store)
		if err != nil {
			logger.FromContext(r.Context()).Err(err).Msg("Display now-playing read failed")
			utils.WriteError(w, "failed to read now playing", http.StatusServiceUnavailable)
			return
		}
		if r.URL.Query().Get("since") == now.Token {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		utils.WriteJSON(w, http.StatusOK, newDisplayState(now, middleware.ProfileFromContext(r.Context()).Slug))
	}
}

// newDisplayState is the one JSON shape of the poll and of the event stream (ISSUE-392).
func newDisplayState(now listening.NowPlaying, slug string) displayState {
	state := displayState{Token: now.Token, Playing: now.CurrentlyPlaying}
	if !now.CurrentlyPlaying {
		return state
	}
	artists := make([]string, 0, len(now.Track.Artists))
	for _, artist := range now.Track.Artists {
		artists = append(artists, artist.Name)
	}
	state.TrackName = now.Track.Title
	state.ArtistName = strings.Join(artists, ", ")
	state.AlbumName, state.Duration = now.DisplayInfo()
	state.StartedAt = now.StartedAt
	if image := imageurl.ID(now.Track.Image); image != uuid.Nil {
		query := url.Values{"user": {slug}, "image": {image.String()}}
		state.ImageURL = displayCoverPath + "?" + query.Encode()
	}
	return state
}

type displayCoverStore interface {
	db.TrackStore
	db.ImageStore
}

// DisplayCoverHandler serves the current track's 64x64 WebP (ISSUE-389). Only the
// image playing now is reachable; an "image" parameter from an older poll, a track
// without artwork and an unavailable file are all 404, never the SVG placeholder,
// which a panel could not decode. The file comes from cache (#158).
func DisplayCoverHandler(store displayCoverStore, cache *imagecache.Cache) http.HandlerFunc {
	downloads := imagework.New(5, 30*time.Second)
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		notFound := func() { utils.WriteError(w, "not found", http.StatusNotFound) }
		now, err := listening.ReadNowPlaying(ctx, store)
		if err != nil {
			logger.FromContext(ctx).Err(err).Msg("Display now-playing read failed")
			utils.WriteError(w, "failed to read now playing", http.StatusServiceUnavailable)
			return
		}
		id := uuid.Nil
		if now.CurrentlyPlaying {
			id = imageurl.ID(now.Track.Image)
		}
		if wanted := r.URL.Query().Get("image"); id == uuid.Nil || wanted != "" && wanted != id.String() {
			notFound()
			return
		}
		image, err := displayImage(ctx, store, cache, downloads, id)
		if errors.Is(err, imagepipeline.ErrBusy) {
			utils.WriteError(w, "image processing is busy; try again", http.StatusServiceUnavailable)
			return
		}
		if err != nil {
			logger.FromContext(ctx).Debug().Err(err).Msg("Display cover unavailable")
			notFound()
			return
		}
		file, err := os.Open(image.Path)
		if err != nil {
			notFound()
			return
		}
		defer file.Close()
		w.Header().Set("Content-Type", image.Mime)
		w.Header().Set("ETag", `"`+id.String()+`-64"`)
		http.ServeContent(w, r, "", time.Time{}, file)
	}
}

// displayImage returns the cached 64x64 file, downloading a missing source again
// as ImageHandler does (ISSUE-389).
func displayImage(ctx context.Context, store db.ImageStore, cache *imagecache.Cache, downloads *imagework.Group, id uuid.UUID) (*imagecache.ImageInfo, error) {
	filename := imagecache.ImageSizeXS.String() + ".webp"
	image, err := cache.GetImageContext(ctx, id, filename)
	if !errors.Is(err, fs.ErrNotExist) {
		return image, err
	}
	source, err := store.GetImageSource(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := downloads.Do(ctx, id.String(), func(workCtx context.Context) error {
		return cache.DownloadRecordedImage(workCtx, id, source)
	}); err != nil {
		return nil, err
	}
	return cache.GetImageContext(ctx, id, filename)
}
