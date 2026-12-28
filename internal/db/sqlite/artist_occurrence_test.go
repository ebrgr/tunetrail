package sqlite

import (
	"context"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// artistOccurrenceFixture has one album listen and one standalone listen by the same artist.
func artistOccurrenceFixture(t *testing.T) *Sqlite {
	t.Helper()
	s := mergeFixture(t)
	execSQL(t, s, `DELETE FROM listens;
 INSERT INTO occurrences(id,recording_id,presented_title) SELECT 3,recording_id,'Standalone' FROM occurrences WHERE id=1;
 INSERT INTO occurrence_credits(occurrence_id,position,artist_id,name) VALUES(3,0,1,'One');
 INSERT INTO listens(profile_id,track_id,listened_at,duration_played) VALUES(1,1,31536100,180),(1,3,31536200,60),(2,2,31536100,120);`)
	return s
}

// TestArtistOccurrenceRegression reproduces the missing standalone contribution before the fix.
func TestArtistOccurrenceRegression(t *testing.T) {
	s := artistOccurrenceFixture(t)
	ctx := db.WithProfile(t.Context(), 1)
	opts := db.GetItemsOpts{Page: 1, Limit: 10, Timeframe: db.Timeframe{Period: db.PeriodAllTime}}
	t.Run("ranking", func(t *testing.T) {
		r, err := s.GetTopArtistsPaginated(ctx, opts)
		require.NoError(t, err)
		require.Len(t, r.Items, 1)
		require.EqualValues(t, 2, r.Items[0].Item.ListenCount)
	})
	t.Run("history", func(t *testing.T) {
		opts.ArtistID = 1
		r, err := s.GetListensPaginated(ctx, opts)
		require.NoError(t, err)
		require.EqualValues(t, 2, r.TotalCount)
		require.Len(t, r.Items, 2)
	})
}

// TestArtistOccurrenceReads covers per-profile statistics, duplicate credits and displayed names.
func TestArtistOccurrenceReads(t *testing.T) {
	s := artistOccurrenceFixture(t)
	execSQL(t, s, `INSERT INTO occurrence_credits(occurrence_id,position,artist_id,name) VALUES
 (1,0,1,'One'),(1,1,1,'One repeated'),(3,1,1,'One repeated'),(3,2,NULL,'Unknown guest');`)
	ctx := db.WithProfile(t.Context(), 1)
	other := db.WithProfile(t.Context(), 2)
	all := db.Timeframe{Period: db.PeriodAllTime}
	opts := db.GetItemsOpts{Page: 1, Limit: 10, ArtistID: 1, Timeframe: all}
	artist, err := s.GetArtist(ctx, db.GetArtistOpts{ID: 1})
	require.NoError(t, err)
	require.EqualValues(t, 2, artist.ListenCount)
	require.EqualValues(t, 240, artist.TimeListened)
	require.EqualValues(t, db.DatedListenStart+100, artist.FirstListen)
	require.EqualValues(t, 1, artist.AllTimeRank)
	_, err = s.GetArtist(other, db.GetArtistOpts{ID: 1})
	require.ErrorIs(t, err, db.ErrNotFound)
	count, err := s.CountArtists(ctx, all)
	require.NoError(t, err)
	require.EqualValues(t, 1, count)
	count, err = s.CountNewArtists(ctx, db.Timeframe{FromUnix: db.DatedListenStart + 150, ToUnix: db.DatedListenStart + 300})
	require.NoError(t, err)
	require.Zero(t, count)
	count, err = s.CountNewArtists(ctx, all)
	require.NoError(t, err)
	require.EqualValues(t, 1, count)
	for _, profile := range []struct {
		ctx            context.Context
		count, seconds int64
	}{{ctx, 2, 240}, {other, 0, 0}} {
		item := db.TimeListenedOpts{ArtistID: 1, Timeframe: all}
		count, err = s.CountListensToItem(profile.ctx, item)
		require.NoError(t, err)
		require.Equal(t, profile.count, count)
		seconds, err := s.CountTimeListenedToItem(profile.ctx, item)
		require.NoError(t, err)
		require.Equal(t, profile.seconds, seconds)
		history, err := s.GetListensPaginated(profile.ctx, opts)
		require.NoError(t, err)
		require.Equal(t, profile.count, history.TotalCount)
		tracks, err := s.GetTopTracksPaginated(profile.ctx, opts)
		require.NoError(t, err)
		var total int64
		for _, row := range tracks.Items {
			total += row.Item.ListenCount
		}
		require.Equal(t, profile.count, total)
		activity, err := s.GetListenActivity(profile.ctx, db.ListenActivityOpts{ArtistID: 1, Year: 1971})
		require.NoError(t, err)
		total = 0
		for _, day := range activity {
			total += day.Listens
		}
		require.Equal(t, profile.count, total)
		interest, err := s.GetInterest(profile.ctx, db.GetInterestOpts{ArtistID: 1, Buckets: 4})
		require.NoError(t, err)
		total = 0
		for _, bucket := range interest {
			total += bucket.ListenCount
		}
		require.Equal(t, profile.count, total)
	}
	for _, grouping := range []string{db.TrackByRecording, db.TrackByRelease} {
		opts.TrackGrouping = grouping
		tracks, err := s.GetTopTracksPaginated(ctx, opts)
		require.NoError(t, err)
		var total int64
		for _, row := range tracks.Items {
			total += row.Item.ListenCount
		}
		require.EqualValues(t, 2, total)
	}
	activityOpts := db.ListenActivityOpts{ArtistID: 1, Now: time.Unix(db.DatedListenStart+86400, 0), Timezone: time.UTC}
	streak, err := s.GetListenStreak(ctx, activityOpts)
	require.NoError(t, err)
	require.Equal(t, 1, streak)
	streak, err = s.GetLongestListenStreak(ctx, activityOpts)
	require.NoError(t, err)
	require.Equal(t, 1, streak)
	found, err := s.SearchArtists(ctx, "One", db.SearchLimit)
	require.NoError(t, err)
	require.Len(t, found, 1)
	found, err = s.SearchArtists(other, "One", db.SearchLimit)
	require.NoError(t, err)
	require.Empty(t, found)
	credits, err := s.GetArtistsForTrack(ctx, 3)
	require.NoError(t, err)
	require.Len(t, credits, 2)
	require.EqualValues(t, 1, credits[0].ID)
	require.Equal(t, "One", credits[0].Name)
	require.Zero(t, credits[1].ID)
	require.Equal(t, "Unknown guest", credits[1].Name)
	track, err := s.GetTrack(ctx, db.GetTrackOpts{ID: 3})
	require.NoError(t, err)
	require.Equal(t, []models.SimpleArtist{{ID: 1, Name: "One"}, {ID: 0, Name: "Unknown guest"}}, track.Artists)
	history, err := s.GetListensPaginated(ctx, opts)
	require.NoError(t, err)
	require.Equal(t, track.Artists, history.Items[0].Track.Artists)
	_, err = s.GetArtistsForTrack(other, 3)
	require.ErrorIs(t, err, db.ErrNotFound)
}

// TestArtistOccurrenceStandaloneOnly checks first discovery and tied ranks without a legacy relation.
func TestArtistOccurrenceStandaloneOnly(t *testing.T) {
	s := artistOccurrenceFixture(t)
	execSQL(t, s, `DELETE FROM listens WHERE track_id=1;
 INSERT INTO listens(profile_id,track_id,listened_at) VALUES(1,2,31536200);
 INSERT INTO artists(id) VALUES(3);
 INSERT INTO artist_aliases VALUES(3,'Three','User',1);
 INSERT INTO occurrence_credits(occurrence_id,position,artist_id,name) VALUES(3,1,3,'Three'),(3,2,1,'One');`)
	ctx := db.WithProfile(t.Context(), 1)
	period := db.Timeframe{FromUnix: db.DatedListenStart + 150, ToUnix: db.DatedListenStart + 300}
	count, err := s.CountArtists(ctx, period)
	require.NoError(t, err)
	require.EqualValues(t, 3, count)
	count, err = s.CountNewArtists(ctx, period)
	require.NoError(t, err)
	require.EqualValues(t, 3, count)
	artist, err := s.GetArtist(ctx, db.GetArtistOpts{ID: 1})
	require.NoError(t, err)
	require.EqualValues(t, 1, artist.ListenCount)
	require.EqualValues(t, 60, artist.TimeListened)
	require.EqualValues(t, db.DatedListenStart+200, artist.FirstListen)
	found, err := s.SearchArtists(ctx, "One", db.SearchLimit)
	require.NoError(t, err)
	require.Len(t, found, 1)
	ranks, err := s.GetTopArtistsPaginated(ctx, db.GetItemsOpts{Page: 1, Limit: 10, Timeframe: period})
	require.NoError(t, err)
	require.EqualValues(t, 3, ranks.TotalCount)
	for i, row := range ranks.Items {
		require.EqualValues(t, i+1, row.Item.ID)
		require.EqualValues(t, 1, row.Rank)
		require.EqualValues(t, 1, row.Item.ListenCount)
	}
	// A second event shares the top rank with a collaboration; the next position is three.
	execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at) VALUES(1,3,31536201);`)
	ranks, err = s.GetTopArtistsPaginated(ctx, db.GetItemsOpts{Page: 1, Limit: 10, Timeframe: period})
	require.NoError(t, err)
	require.Equal(t, []int64{1, 1, 3}, []int64{ranks.Items[0].Rank, ranks.Items[1].Rank, ranks.Items[2].Rank})
	require.EqualValues(t, 1, ranks.Items[0].Item.ID)
	require.EqualValues(t, 3, ranks.Items[1].Item.ID)
}

// TestArtistOccurrenceMutations checks impact previews, personal deletion and catalog credit preservation.
func TestArtistOccurrenceMutations(t *testing.T) {
	t.Run("personal deletion", func(t *testing.T) {
		s := artistOccurrenceFixture(t)
		ctx := db.WithProfile(t.Context(), 1)
		execSQL(t, s, `INSERT INTO occurrence_credits(occurrence_id,position,artist_id,name) VALUES(3,1,1,'Repeated');`)
		p, err := s.PreviewProfileDelete(ctx, 1, "artist", 1)
		require.NoError(t, err)
		require.EqualValues(t, 2, p.Count)
		n, err := s.ApplyProfileDelete(ctx, p)
		require.NoError(t, err)
		require.EqualValues(t, 2, n)
		require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM listens WHERE profile_id=2`))
	})
	t.Run("unlinked guest survives", func(t *testing.T) {
		s := artistOccurrenceFixture(t)
		ctx := db.WithProfile(t.Context(), 1)
		execSQL(t, s, `INSERT INTO occurrence_credits(occurrence_id,position,name) VALUES(3,1,'Guest');`)
		p, err := s.PreviewProfileDelete(ctx, 1, "artist", 1)
		require.NoError(t, err)
		require.EqualValues(t, 1, p.Count)
		n, err := s.ApplyProfileDelete(ctx, p)
		require.NoError(t, err)
		require.EqualValues(t, 1, n)
		require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM listens WHERE track_id=3`))
	})
	t.Run("standalone track deletion", func(t *testing.T) {
		s := artistOccurrenceFixture(t)
		ctx := db.WithProfile(t.Context(), 1)
		p, err := s.PreviewProfileDelete(ctx, 1, "track", 3)
		require.NoError(t, err)
		require.EqualValues(t, 1, p.Count)
		execSQL(t, s, `INSERT INTO occurrence_credits(occurrence_id,position,name) VALUES(3,1,'Guest');`)
		_, err = s.ApplyProfileDelete(ctx, p)
		require.ErrorIs(t, err, db.ErrConflict)
		p, err = s.PreviewProfileDelete(ctx, 1, "track", 3)
		require.NoError(t, err)
		n, err := s.ApplyProfileDelete(ctx, p)
		require.NoError(t, err)
		require.EqualValues(t, 1, n)
	})
	t.Run("merge", func(t *testing.T) {
		s := artistOccurrenceFixture(t)
		ctx := t.Context()
		p, err := s.PreviewCatalogMutation(ctx, db.CatalogPlan{Action: "merge", Kind: "artist", From: 1, To: 2})
		require.NoError(t, err)
		require.EqualValues(t, 2, p.SourceListens)
		require.Equal(t, []int32{1, 3}, p.AffectedTrackIDs)
		require.Len(t, p.Profiles, 1)
		require.EqualValues(t, 1, p.Profiles[0].ID)
		require.Len(t, p.DestinationProfiles, 1)
		require.EqualValues(t, 2, p.DestinationProfiles[0].ID)
		execSQL(t, s, `UPDATE occurrence_credits SET name='Changed' WHERE occurrence_id=3;`)
		require.ErrorIs(t, s.ApplyCatalogMutation(ctx, p), db.ErrConflict)
		p, err = s.PreviewCatalogMutation(ctx, db.CatalogPlan{Action: "merge", Kind: "artist", From: 1, To: 2})
		require.NoError(t, err)
		require.NoError(t, s.ApplyCatalogMutation(ctx, p))
		a, err := s.GetArtist(db.WithProfile(ctx, 1), db.GetArtistOpts{ID: 2})
		require.NoError(t, err)
		require.EqualValues(t, 2, a.ListenCount)
		require.Equal(t, 2, scalar(t, s, `SELECT artist_id FROM occurrence_credits WHERE occurrence_id=3`))
	})
	t.Run("catalog delete", func(t *testing.T) {
		s := artistOccurrenceFixture(t)
		ctx := t.Context()
		// Direct artist deletion preserves standalone credits as unresolved names.
		require.NoError(t, s.DeleteArtist(ctx, 1))
		track, err := s.GetTrack(db.WithProfile(ctx, 1), db.GetTrackOpts{ID: 3})
		require.NoError(t, err)
		require.Equal(t, []models.SimpleArtist{{Name: "One"}}, track.Artists)
	})
	t.Run("track preview credits", func(t *testing.T) {
		s := artistOccurrenceFixture(t)
		execSQL(t, s, `INSERT INTO occurrence_credits(occurrence_id,position,name) VALUES(3,1,'Guest');`)
		p, err := s.PreviewCatalogMutation(t.Context(), db.CatalogPlan{Action: "merge", Kind: "track", From: 3, To: 2})
		require.NoError(t, err)
		require.Len(t, p.SourceArtists, 2)
		require.Equal(t, "One", p.SourceArtists[0].Name)
		require.Equal(t, "Guest", p.SourceArtists[1].Name)
		require.Zero(t, p.SourceArtists[1].ID)
	})
}

// TestArtistOccurrenceStandaloneDays exercises the standalone contribution to day sequences and first listens.
func TestArtistOccurrenceStandaloneDays(t *testing.T) {
	s := artistOccurrenceFixture(t)
	ctx := db.WithProfile(t.Context(), 1)
	execSQL(t, s, `UPDATE listens SET listened_at=31636000 WHERE track_id=1;`)
	opts := db.ListenActivityOpts{ArtistID: 1, Now: time.Unix(db.DatedListenStart+172800, 0), Timezone: time.UTC}
	n, err := s.GetListenStreak(ctx, opts)
	require.NoError(t, err)
	require.Equal(t, 2, n)
	n, err = s.GetLongestListenStreak(ctx, opts)
	require.NoError(t, err)
	require.Equal(t, 2, n)
	a, err := s.GetArtist(ctx, db.GetArtistOpts{ID: 1})
	require.NoError(t, err)
	require.EqualValues(t, db.DatedListenStart+200, a.FirstListen)
}

// TestArtistOccurrenceRecordingMerge keeps occurrence credits and artist counts after a recording merge.
func TestArtistOccurrenceRecordingMerge(t *testing.T) {
	s := artistOccurrenceFixture(t)
	ctx := db.WithProfile(t.Context(), 1)
	execSQL(t, s, `UPDATE occurrences SET recording_id=(SELECT recording_id FROM occurrences WHERE id=2) WHERE id=3;`)
	require.NoError(t, s.MergeTracks(ctx, 3, 1))
	rows, err := s.GetTopTracksPaginated(ctx, db.GetItemsOpts{Page: 1, Limit: 10, ArtistID: 1, Timeframe: db.Timeframe{Period: db.PeriodAllTime}})
	require.NoError(t, err)
	require.Len(t, rows.Items, 1)
	require.EqualValues(t, 2, rows.Items[0].Item.ListenCount)
	require.Equal(t, []models.SimpleArtist{{ID: 1, Name: "One"}}, rows.Items[0].Item.Artists)
}

// TestArtistOccurrenceImageScope permits the linked artist image only for a profile that heard the credit.
func TestArtistOccurrenceImageScope(t *testing.T) {
	s := artistOccurrenceFixture(t)
	ctx := t.Context()
	image := uuid.MustParse("114611a8-4137-4cc8-bd82-64bdf6a7c427")
	execSQL(t, s, `UPDATE artists SET image=? WHERE id=1; DELETE FROM listens WHERE track_id=1;`, image.String())
	for _, tt := range []struct {
		profile int32
		want    bool
	}{{1, true}, {2, false}} {
		ok, err := s.ListeningImageExists(ctx, image, tt.profile, 0)
		require.NoError(t, err)
		require.Equal(t, tt.want, ok)
	}
}

// TestArtistOccurrenceAggregatePeriod preserves event multiplicity and artist discovery across occurrences.
func TestArtistOccurrenceAggregatePeriod(t *testing.T) {
	s := artistOccurrenceFixture(t)
	execSQL(t, s, `INSERT INTO occurrence_credits(occurrence_id,position,artist_id,name) VALUES(3,1,2,'Two');
 INSERT INTO listens(profile_id,track_id,listened_at,duration_played) VALUES(1,2,31536050,120);
 INSERT INTO listens(profile_id,track_id,listened_at,duration_played,origin) VALUES(1,3,31536200,60,'listenbrainz_api');`)
	ctx := db.WithProfile(t.Context(), 1)
	period := db.Timeframe{FromUnix: db.DatedListenStart + 150, ToUnix: db.DatedListenStart + 300}
	count, err := s.CountArtists(ctx, period)
	require.NoError(t, err)
	require.EqualValues(t, 2, count)
	count, err = s.CountNewArtists(ctx, period)
	require.NoError(t, err)
	require.Zero(t, count)
	ranks, err := s.GetTopArtistsPaginated(ctx, db.GetItemsOpts{Page: 1, Limit: 10, Timeframe: period})
	require.NoError(t, err)
	require.Len(t, ranks.Items, 2)
	for i, row := range ranks.Items {
		require.EqualValues(t, i+1, row.Item.ID)
		require.EqualValues(t, 1, row.Rank)
		require.EqualValues(t, 2, row.Item.ListenCount)
	}
	count, err = s.CountArtists(db.WithProfile(t.Context(), 2), period)
	require.NoError(t, err)
	require.Zero(t, count)
	execSQL(t, s, `DELETE FROM listens WHERE profile_id=1 AND track_id=2`)
	count, err = s.CountNewArtists(ctx, period)
	require.NoError(t, err)
	require.EqualValues(t, 1, count)
	a, err := s.GetArtist(ctx, db.GetArtistOpts{ID: 2})
	require.NoError(t, err)
	require.EqualValues(t, db.DatedListenStart+200, a.FirstListen)
	require.EqualValues(t, 2, a.ListenCount)
	require.EqualValues(t, 2, a.AllTimeRank)
}

// TestArtistOccurrenceCreditOrder preserves received secondary order in both simple and full reads.
func TestArtistOccurrenceCreditOrder(t *testing.T) {
	s := artistOccurrenceFixture(t)
	execSQL(t, s, `INSERT INTO occurrence_credits(occurrence_id,position,artist_id,name) VALUES(3,1,NULL,'Z guest'),(3,2,2,'Two');`)
	ctx := db.WithProfile(t.Context(), 1)
	full, err := s.GetArtistsForTrack(ctx, 3)
	require.NoError(t, err)
	require.Len(t, full, 3)
	track, err := s.GetTrack(ctx, db.GetTrackOpts{ID: 3})
	require.NoError(t, err)
	for i, name := range []string{"One", "Z guest", "Two"} {
		require.Equal(t, name, full[i].Name)
		require.Equal(t, name, track.Artists[i].Name)
	}
}
