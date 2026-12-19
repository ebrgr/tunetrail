package summary

import (
	"context"
	"fmt"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/models"
)

type Summary struct {
	// Discoveries are internal HTML data and do not extend the public JSON response.
	TrackDiscovery   db.Discovery                    `json:"-"`
	AlbumDiscovery   db.Discovery                    `json:"-"`
	ArtistDiscovery  db.Discovery                    `json:"-"`
	Title            string                          `json:"title,omitempty"`
	IntervalFrom     time.Time                       `json:"-"`
	IntervalTo       time.Time                       `json:"-"`
	TopArtists       []db.RankedItem[*models.Artist] `json:"top_artists"` // ListenCount and TimeListened are overriden with stats from timeframe
	TopAlbums        []db.RankedItem[*models.Album]  `json:"top_albums"`  // ListenCount and TimeListened are overriden with stats from timeframe
	TopTracks        []db.RankedItem[*models.Track]  `json:"top_tracks"`  // ListenCount and TimeListened are overriden with stats from timeframe
	MinutesListened  int                             `json:"minutes_listened"`
	AvgMinutesPerDay int                             `json:"avg_minutes_listened_per_day"`
	Plays            int                             `json:"plays"`
	AvgPlaysPerDay   float32                         `json:"avg_plays_per_day"`
	UniqueTracks     int                             `json:"unique_tracks"`
	UniqueAlbums     int                             `json:"unique_albums"`
	UniqueArtists    int                             `json:"unique_artists"`
	NewTracks        int                             `json:"new_tracks"`
	NewAlbums        int                             `json:"new_albums"`
	NewArtists       int                             `json:"new_artists"`
}

type summaryStore interface {
	db.ArtistStore
	db.AlbumStore
	db.TrackStore
	db.ListenStore
}

func GenerateSummary(ctx context.Context, store summaryStore, userId int32, timeframe db.Timeframe, title string, now time.Time) (summary *Summary, err error) {
	if userId <= 0 {
		return nil, fmt.Errorf("profile required")
	}
	ctx = db.WithProfile(ctx, userId)
	allTime := timeframe.AllTime()
	// One captured clock resolves the bounds, the day count and the in-progress cap.
	timeframe, daycount, err := resolveInterval(ctx, store, timeframe, now)
	if err != nil {
		return nil, fmt.Errorf("GenerateSummary: %w", err)
	}

	summary = &Summary{Title: title, IntervalFrom: timeframe.From, IntervalTo: timeframe.To}

	topArtists, err := store.GetTopArtistsPaginated(ctx, db.GetItemsOpts{Page: 1, Limit: 5, Timeframe: timeframe})
	if err != nil {
		return nil, fmt.Errorf("GenerateSummary: %w", err)
	}
	summary.TopArtists = topArtists.Items
	// replace ListenCount and TimeListened with stats from timeframe
	for i, artist := range summary.TopArtists {
		timelistened, err := store.CountTimeListenedToItem(ctx, db.TimeListenedOpts{ArtistID: artist.Item.ID, Timeframe: timeframe})
		if err != nil {
			return nil, fmt.Errorf("GenerateSummary: %w", err)
		}
		listens, err := store.CountListensToItem(ctx, db.TimeListenedOpts{ArtistID: artist.Item.ID, Timeframe: timeframe})
		if err != nil {
			return nil, fmt.Errorf("GenerateSummary: %w", err)
		}
		summary.TopArtists[i].Item.TimeListened = timelistened
		summary.TopArtists[i].Item.ListenCount = listens
	}

	topAlbums, err := store.GetTopAlbumsPaginated(ctx, db.GetItemsOpts{Page: 1, Limit: 5, Timeframe: timeframe})
	if err != nil {
		return nil, fmt.Errorf("GenerateSummary: %w", err)
	}
	summary.TopAlbums = topAlbums.Items
	// replace ListenCount and TimeListened with stats from timeframe
	for i, album := range summary.TopAlbums {
		timelistened, err := store.CountTimeListenedToItem(ctx, db.TimeListenedOpts{AlbumID: album.Item.ID, Timeframe: timeframe})
		if err != nil {
			return nil, fmt.Errorf("GenerateSummary: %w", err)
		}
		listens, err := store.CountListensToItem(ctx, db.TimeListenedOpts{AlbumID: album.Item.ID, Timeframe: timeframe})
		if err != nil {
			return nil, fmt.Errorf("GenerateSummary: %w", err)
		}
		summary.TopAlbums[i].Item.TimeListened = timelistened
		summary.TopAlbums[i].Item.ListenCount = listens
	}

	topTracks, err := store.GetTopTracksPaginated(ctx, db.GetItemsOpts{Page: 1, Limit: 5, Timeframe: timeframe})
	if err != nil {
		return nil, fmt.Errorf("GenerateSummary: %w", err)
	}
	summary.TopTracks = topTracks.Items
	// replace ListenCount and TimeListened with stats from timeframe
	for i, track := range summary.TopTracks {
		timelistened, err := store.CountTimeListenedToItem(ctx, db.TimeListenedOpts{TrackID: track.Item.ID, Timeframe: timeframe})
		if err != nil {
			return nil, fmt.Errorf("GenerateSummary: %w", err)
		}
		listens, err := store.CountListensToItem(ctx, db.TimeListenedOpts{TrackID: track.Item.ID, Timeframe: timeframe})
		if err != nil {
			return nil, fmt.Errorf("GenerateSummary: %w", err)
		}
		summary.TopTracks[i].Item.TimeListened = timelistened
		summary.TopTracks[i].Item.ListenCount = listens
	}

	// The all-time Rewind shares the Home panel, including its invalidation rules.
	if allTime {
		stats, err := listening.ReadStatsAt(ctx, store, db.Timeframe{Period: db.PeriodAllTime, Timezone: timeframe.Timezone}, now)
		if err != nil {
			return nil, fmt.Errorf("GenerateSummary: %w", err)
		}
		summary.MinutesListened = int(stats.MinutesListened)
		summary.AvgMinutesPerDay = int(stats.DatedMinutesListened / daycount)
		summary.Plays = int(stats.ListenCount)
		summary.AvgPlaysPerDay = stats.AvgDailyPlays
		summary.UniqueTracks, summary.NewTracks = int(stats.TrackCount), int(stats.TrackCount)
		summary.UniqueAlbums, summary.NewAlbums = int(stats.AlbumCount), int(stats.AlbumCount)
		summary.UniqueArtists, summary.NewArtists = int(stats.ArtistCount), int(stats.ArtistCount)
	} else {
		tmp, err := store.CountTimeListened(ctx, timeframe)
		if err != nil {
			return nil, fmt.Errorf("GenerateSummary: %w", err)
		}
		summary.MinutesListened = int(tmp) / 60
		summary.AvgMinutesPerDay = int(int64(summary.MinutesListened) / daycount)
		tmp, err = store.CountListens(ctx, timeframe)
		if err != nil {
			return nil, fmt.Errorf("GenerateSummary: %w", err)
		}
		summary.Plays = int(tmp)
		summary.AvgPlaysPerDay = float32(summary.Plays) / float32(daycount)
		// Each category derives its denominator, discovery count and leader from one candidate set.
		discoveryTrack, err := store.NewTrackDiscovery(ctx, timeframe)
		if err != nil {
			return nil, fmt.Errorf("GenerateSummary: %w", err)
		}
		summary.NewTracks = int(discoveryTrack.Count)
		summary.TrackDiscovery = discoveryTrack
		summary.UniqueTracks = int(discoveryTrack.Unique)
		discoveryAlbum, err := store.NewAlbumDiscovery(ctx, timeframe)
		if err != nil {
			return nil, fmt.Errorf("GenerateSummary: %w", err)
		}
		summary.NewAlbums = int(discoveryAlbum.Count)
		summary.AlbumDiscovery = discoveryAlbum
		summary.UniqueAlbums = int(discoveryAlbum.Unique)
		discoveryArtist, err := store.NewArtistDiscovery(ctx, timeframe)
		if err != nil {
			return nil, fmt.Errorf("GenerateSummary: %w", err)
		}
		summary.NewArtists = int(discoveryArtist.Count)
		summary.ArtistDiscovery = discoveryArtist
		summary.UniqueArtists = int(discoveryArtist.Unique)
	}

	return summary, nil
}
