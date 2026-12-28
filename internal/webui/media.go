package webui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/imageurl"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/ebrgr/tunetrail/internal/webquery"
	"github.com/google/uuid"
	"golang.org/x/text/language"
	"golang.org/x/text/language/display"
)

func isMediaKind(kind string) bool { return kind == "artist" || kind == "album" || kind == "track" }

// serveMedia retains the public route while an authenticated administrator may render its empty state.
func (h *Pages) serveMedia(w http.ResponseWriter, r *http.Request, p LivePage, parts []string) {
	if len(parts) != 3 {
		h.fail(w, r, p, 404)
		return
	}
	id, err := strconv.ParseInt(parts[2], 10, 32)
	if err != nil || id <= 0 {
		h.fail(w, r, p, 400)
		return
	}
	// These pages have all-time statistics. Do not imply that query filters
	// control their header or replace the entity selected by the route.
	for key, values := range r.URL.Query() {
		if len(values) != 1 || key != "tz" && !(key == "period" && values[0] == "all_time") {
			h.fail(w, r, p, 400)
			return
		}
	}
	loc := webquery.Timezone(r)
	p.Options.Timeframe = db.Timeframe{Period: db.PeriodAllTime, Timezone: loc}
	p.Timezone, p.Period, p.Section = loc.String(), "all_time", "media"
	// ISSUE-150: an administrator sees the empty state on any GET (also after reload); visitors keep the 404.
	p.AllowEmptyMedia = p.Admin
	if err := h.loadMedia(r.Context(), &p, parts[1], int32(id)); err != nil {
		status := 500
		if errors.Is(err, db.ErrNotFound) {
			status = 404
		}
		logger.FromContext(r.Context()).Err(err).Msgf("HTML media %s/%d failed", parts[1], id)
		h.fail(w, r, p, status)
		return
	}
	// A page without its image asks for one in the background; the next load shows it (ISSUE-307).
	if h.options.RequestImage != nil && parts[1] != "track" && imageurl.ID(p.Media.Item.Image) == uuid.Nil {
		h.options.RequestImage(parts[1], int32(id))
	}
	// Selected listens return to the media page, preserving its effective display zone.
	returnURL := *r.URL
	returnQuery := returnURL.Query()
	returnQuery.Set("tz", loc.String())
	returnURL.RawQuery = returnQuery.Encode()
	p.CurrentURL = returnURL.RequestURI()
	p.Title = p.Media.Title
	h.render(w, r, p)
}

// loadMedia reads personal counts; only an empty refresh may fall back to global metadata.
func (h *Pages) loadMedia(ctx context.Context, p *LivePage, kind string, id int32) error {
	slug := p.Profile.Slug
	m := &MediaPage{Kind: kind}
	var first int64
	var mbid *uuid.UUID
	switch kind {
	case "artist":
		a, err := h.store.GetArtist(ctx, db.GetArtistOpts{ID: id})
		if errors.Is(err, db.ErrNotFound) && p.AllowEmptyMedia {
			a, err = h.store.GetArtist(db.WithoutProfile(ctx), db.GetArtistOpts{ID: id})
			if err == nil {
				a.ListenCount, a.TimeListened, a.FirstListen, a.AllTimeRank = 0, 0, 0, 0
			}
		}
		if err != nil {
			return err
		}
		m.Item, m.Type, m.TimeListened, first, mbid = artistItem(slug, a, a.AllTimeRank), "Artist", a.TimeListened, a.FirstListen, a.MbzID
	case "album":
		a, err := h.store.GetAlbum(ctx, db.GetAlbumOpts{ID: id})
		if errors.Is(err, db.ErrNotFound) && p.AllowEmptyMedia {
			a, err = h.store.GetAlbum(db.WithoutProfile(ctx), db.GetAlbumOpts{ID: id})
			if err == nil {
				a.ListenCount, a.TimeListened, a.FirstListen, a.AllTimeRank = 0, 0, 0, 0
			}
		}
		if err != nil {
			return err
		}
		m.Item, m.Type, m.TimeListened, first, mbid = albumItem(slug, a, a.AllTimeRank), "Album", a.TimeListened, a.FirstListen, a.MbzID
	case "track":
		t, err := h.store.GetTrack(ctx, db.GetTrackOpts{ID: id})
		if errors.Is(err, db.ErrNotFound) && p.AllowEmptyMedia {
			t, err = h.store.GetTrack(db.WithoutProfile(ctx), db.GetTrackOpts{ID: id})
			if err == nil {
				t.ListenCount, t.TimeListened, t.FirstListen, t.AllTimeRank = 0, 0, 0, 0
			}
		}
		if err != nil {
			return err
		}
		m.Item, m.Type, m.TimeListened, first, mbid = trackItem(slug, t, t.AllTimeRank), "Track", t.TimeListened, t.FirstListen, t.MbzID
		// A release-less occurrence has a track page without an album link.
		if t.AlbumID > 0 {
			albumContext := ctx
			if p.AllowEmptyMedia && t.ListenCount == 0 {
				albumContext = db.WithoutProfile(ctx)
			}
			a, err := h.store.GetAlbum(albumContext, db.GetAlbumOpts{ID: t.AlbumID})
			if err != nil {
				return fmt.Errorf("album for track %d unavailable: %v", id, err) //nolint:errorlint // with %w a missing album would answer 404 for a track that exists
			}
			m.Album = &Link{a.Title, mediaURL(slug, "album", a.ID)}
		}
	}
	// Read the server-computed cover color without sending image analysis to the browser.
	m.Accent = imagecache.HeaderAccent(ctx, m.Image.Large)
	m.MinutesListened = m.TimeListened / 60
	if first > 0 {
		date := time.Unix(first, 0).In(p.Options.Timeframe.Timezone)
		m.FirstListen = &date
	}
	if mbid != nil && *mbid != uuid.Nil {
		entity := map[string]string{"artist": "artist", "album": "release", "track": "recording"}[kind]
		m.MusicBrainzURL = "https://musicbrainz.org/" + entity + "/" + mbid.String()
	}
	p.Media = m
	fail := func(block string, err error) bool {
		if err == nil {
			return false
		}
		p.Errors[block] = true
		logger.FromContext(ctx).Err(err).Msgf("HTML media %s/%d %s failed", kind, id, block)
		return true
	}
	// Metadata is always read in the visited profile, even on empty admin pages.
	if store, ok := h.store.(interface {
		DescriptiveValues(context.Context, string, int32) ([]db.DescriptiveValue, error)
	}); ok {
		values, metadataErr := store.DescriptiveValues(ctx, kind, id)
		if !fail("metadata", metadataErr) {
			for _, value := range values {
				switch value.Kind {
				case "genre", "tag", "recording_year", "release_date", "first_release_date", "first_recording_date", "artist_origin_country":
					flag := ""
					// Present country names and source names while preserving source identity for attribution.
					if value.Kind == "artist_origin_country" {
						flag = countryFlagURL(value.Value)
						tag := language.English
						if p.Locale != nil {
							tag = language.Make(p.Locale.Tag)
						}
						if region, countryErr := language.ParseRegion(value.Value); countryErr == nil {
							value.Value = display.Regions(tag).Name(region)
						}
					}
					source := value.Source
					switch source {
					case "manual":
						value.Source = translated(p.Locale, "metadata.source.manual", "Manual")
					case "navidrome-subsonic":
						value.Source = "Navidrome"
					case "musicbrainz", "musicbrainz-search":
						value.Source = "MusicBrainz"
					}
					m.Metadata = append(m.Metadata, MediaMetadataValue{DescriptiveValue: value, Flag: flag})
					if (value.Kind == "genre" || value.Kind == "tag") && strings.HasPrefix(source, "musicbrainz") {
						m.MetadataMusicBrainz = true
					}
				}
			}
		}
	}
	o := db.GetItemsOpts{Page: 1, Limit: 11, Timeframe: p.Options.Timeframe}
	q := url.Values{"period": {"all_time"}, kind + "_id": {strconv.FormatInt(int64(id), 10)}}
	if tz := p.Params.Get("tz"); tz != "" {
		q.Set("tz", tz)
	}
	switch kind {
	case "artist":
		o.ArtistID = int(id)
	case "album":
		o.AlbumID = int(id)
	case "track":
		o.TrackID = int(id)
	}
	activityOpts := db.ListenActivityOpts{Timezone: p.Options.Timeframe.Timezone, ArtistID: int32(o.ArtistID), AlbumID: int32(o.AlbumID), TrackID: int32(o.TrackID)}
	var err error
	p.Activity, err = readActivity(ctx, h.store, activityOpts, p.WeekStart, h.options.Now())
	fail("activity", err)
	interestOpts := db.GetInterestOpts{Buckets: db.DefaultInterestBuckets, ArtistID: int32(o.ArtistID), AlbumID: int32(o.AlbumID), TrackID: int32(o.TrackID)}
	interest, err := h.store.GetInterest(ctx, interestOpts)
	if !fail("interest", err) {
		m.Interest, err = buildInterest(interest, p.Options.Timeframe.Timezone, fmt.Sprintf("interest-%d-%s-%d", p.Profile.ID, kind, id))
		fail("interest", err)
	}
	m.HistoryURL = queryURL("/"+slug+"/listens", q)
	if kind != "track" {
		topOpts := o
		topOpts.Limit = 8
		items, _, err := h.ranking(ctx, slug, "tracks", topOpts)
		m.TopTracks = Card{Title: "Top tracks", URL: queryURL("/"+slug+"/chart/top/tracks", q), Items: items, Error: fail("tracks", err)}
	}
	recent, err := h.store.GetListensPaginated(ctx, o)
	if !fail("listens", err) {
		p.Listens = h.listens(slug, recent.Items, p.Options.Timeframe.Timezone, p.Locale)
		p.HistoryMore = recent.HasNextPage
	}
	// Match the media row token to the same playback snapshot used by live fragments.
	playing, err := listening.ReadNowPlaying(ctx, h.store)
	p.PlayingToken = playing.Token
	if !fail("playing", err) && playing.CurrentlyPlaying && mediaMatchesPlaying(kind, id, playing.Track) {
		item := trackItem(slug, &playing.Track, 0)
		p.Playing = &item
	}
	if kind == "artist" {
		albumOpts := o
		albumOpts.Limit = 99
		items, pager, err := h.ranking(ctx, slug, "albums", albumOpts)
		if !fail("albums", err) {
			m.Albums = items
			m.AlbumsMore = pager.Next != ""
		}
		m.AlbumsURL = queryURL("/"+slug+"/chart/top/albums", q)
	}
	return nil
}

func mediaMatchesPlaying(kind string, id int32, track models.Track) bool {
	switch kind {
	case "track":
		return track.ID == id
	case "album":
		return track.AlbumID == id
	case "artist":
		for _, artist := range track.Artists {
			if artist.ID == id {
				return true
			}
		}
	}
	return false
}
