package catalog_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/catalog"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/ebrgr/tunetrail/internal/memkv"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// publishCatalogFixture checks catalog identity through the live association path
// and adds a manual listen for the history assertions.
func publishCatalogFixture(t *testing.T, ctx context.Context, store *sqlite.Sqlite, opts catalog.SubmitListenOpts) error {
	t.Helper()
	opts.ProfileID = 1
	const cacheKey = "now-playing:1"
	memkv.Store.Delete(cacheKey)
	t.Cleanup(func() { memkv.Store.Delete(cacheKey) })
	if err := catalog.PublishAndResolve(ctx, store, opts); err != nil {
		return err
	}
	value, ok := memkv.Store.Get(cacheKey)
	require.True(t, ok)
	entry, ok := value.(listening.NowPlayingEntry)
	require.True(t, ok)
	_, err := store.SaveManualListen(ctx, db.SaveListenOpts{TrackID: entry.TrackID, ProfileID: 1, Time: opts.Time, Client: opts.Client})
	return err
}

func TestNowPlayingCatalog_KeepsSubmittedMetadata(t *testing.T) {
	store := newTestDB()
	ctx := context.Background()
	mbzc := &mbz.MbzMockCaller{}
	opts := catalog.SubmitListenOpts{
		MbzCaller:      mbzc,
		Artist:         "Echo Artist",
		TrackTitle:     "Echo Track",
		ReleaseTitle:   "",
		Time:           time.Now(),
		UserID:         1,
		NowPlayingMeta: listening.SubmittedMetadata{TrackMeta: json.RawMessage(`{"artist_name":"Echo Artist","track_name":"Echo Track","custom_top":"keep-top"}`)},
	}
	if err := publishCatalogFixture(t, ctx, store, opts); err != nil {
		t.Fatal(err)
	}
	value, ok := memkv.Store.Get("now-playing:1")
	require.True(t, ok)
	entry, ok := value.(listening.NowPlayingEntry)
	require.True(t, ok)
	require.JSONEq(t, `{"artist_name":"Echo Artist","track_name":"Echo Track","custom_top":"keep-top"}`, string(entry.Metadata.TrackMeta))
}

func TestNowPlayingCatalog_CreateAllMbzIDs(t *testing.T) {
	store := newTestDB()

	// artist gets created with musicbrainz id
	// release group gets created with mbz id
	// track gets created with mbz id
	// test listen time is opts time

	ctx := context.Background()
	mbzc := &mbz.MbzMockCaller{
		Artists:       mbzArtistData,
		ReleaseGroups: mbzReleaseGroupData,
		Releases:      mbzReleaseData,
		Tracks:        mbzTrackData,
	}
	artistMbzID := uuid.MustParse("00000000-0000-0000-0000-000000000001")
	releaseGroupMbzID := uuid.MustParse("00000000-0000-0000-0000-000000000011")
	releaseMbzID := uuid.MustParse("00000000-0000-0000-0000-000000000101")
	trackMbzID := uuid.MustParse("00000000-0000-0000-0000-000000001001")
	opts := catalog.SubmitListenOpts{
		MbzCaller:   mbzc,
		ArtistNames: []string{"ATARASHII GAKKO!"},
		Artist:      "ATARASHII GAKKO!",
		ArtistMbzIDs: []uuid.UUID{
			artistMbzID,
		},
		TrackTitle:        "Tokyo Calling",
		RecordingMbzID:    trackMbzID,
		ReleaseTitle:      "AG! Calling",
		ReleaseMbzID:      releaseMbzID,
		ReleaseGroupMbzID: releaseGroupMbzID,
		Time:              time.Now(),
		UserID:            1,
	}

	err := publishCatalogFixture(t, ctx, store, opts)
	require.NoError(t, err)

	// Verify that the listen was saved
	exists, err := store.RowExists(`
    SELECT EXISTS (
      SELECT 1 FROM listens
      WHERE track_id = $1
    )`, 1)
	require.NoError(t, err)
	assert.True(t, exists, "expected listen row to exist")

	// Verify that listen time is correct
	p, err := store.GetListensPaginated(ctx, db.GetItemsOpts{Limit: 1, Page: 1, Timeframe: db.Timeframe{Period: db.PeriodAllTime}})
	require.NoError(t, err)
	require.Len(t, p.Items, 1)
	l := p.Items[0]
	EqualTime(t, opts.Time.Truncate(time.Second), l.Time)
}

func TestNowPlayingCatalog_CreateAllMbzIDsNoReleaseGroupID(t *testing.T) {
	store := newTestDB()

	// release group gets created with release id

	ctx := context.Background()
	mbzc := &mbz.MbzMockCaller{
		Artists:       mbzArtistData,
		ReleaseGroups: mbzReleaseGroupData,
		Releases:      mbzReleaseData,
		Tracks:        mbzTrackData,
	}
	artistMbzID := uuid.MustParse("00000000-0000-0000-0000-000000000001")
	releaseMbzID := uuid.MustParse("00000000-0000-0000-0000-000000000101")
	trackMbzID := uuid.MustParse("00000000-0000-0000-0000-000000001001")
	opts := catalog.SubmitListenOpts{
		MbzCaller:   mbzc,
		ArtistNames: []string{"ATARASHII GAKKO!"},
		Artist:      "ATARASHII GAKKO!",
		ArtistMbzIDs: []uuid.UUID{
			artistMbzID,
		},
		TrackTitle:     "Tokyo Calling",
		RecordingMbzID: trackMbzID,
		ReleaseTitle:   "AG! Calling",
		ReleaseMbzID:   releaseMbzID,
		Time:           time.Now(),
		UserID:         1,
	}

	err := publishCatalogFixture(t, ctx, store, opts)
	require.NoError(t, err)

	// Verify that the listen was saved
	exists, err := store.RowExists(`
    SELECT EXISTS (
      SELECT 1 FROM listens
      WHERE track_id = $1
    )`, 1)
	require.NoError(t, err)
	assert.True(t, exists, "expected listen row to exist")
	exists, err = store.RowExists(`
    SELECT EXISTS (
      SELECT 1 FROM releases_with_title
      WHERE title = $1
    )`, "AG! Calling")
	require.NoError(t, err)
	assert.True(t, exists, "expected release to be created")
}

func TestNowPlayingCatalog_CreateAllNoMbzIDs(t *testing.T) {
	store := newTestDB()

	// artist gets created with artist names
	// release group gets created with artist and title
	// track gets created with title and artist

	ctx := context.Background()
	mbzc := &mbz.MbzMockCaller{}
	opts := catalog.SubmitListenOpts{
		MbzCaller:    mbzc,
		ArtistNames:  []string{"ATARASHII GAKKO!"},
		Artist:       "ATARASHII GAKKO!",
		TrackTitle:   "Tokyo Calling",
		ReleaseTitle: "AG! Calling",
		Time:         time.Now(),
		UserID:       1,
	}

	err := publishCatalogFixture(t, ctx, store, opts)
	require.NoError(t, err)

	// Verify that the listen was saved
	exists, err := store.RowExists(`
    SELECT EXISTS (
      SELECT 1 FROM listens
      WHERE track_id = $1
    )`, 1)
	require.NoError(t, err)
	assert.True(t, exists, "expected listen row to exist")
}

func TestNowPlayingCatalog_CreateAllNoMbzIDsNoArtistNamesNoReleaseTitle(t *testing.T) {
	store := newTestDB()

	// artists get created with artist and track title
	// release group gets created with artist and track title

	ctx := context.Background()
	mbzc := &mbz.MbzMockCaller{}
	opts := catalog.SubmitListenOpts{
		MbzCaller: mbzc,
		ArtistMbzIDs: []uuid.UUID{
			uuid.MustParse("00000000-0000-0000-0000-000000000000"),
		},
		Artist:     "Rat Tally",
		TrackTitle: "In My Car feat. Madeline Kenney",
		Time:       time.Now(),
		UserID:     1,
	}

	err := publishCatalogFixture(t, ctx, store, opts)
	require.NoError(t, err)

	// Verify that the listen was saved
	exists, err := store.RowExists(`
    SELECT EXISTS (
      SELECT 1 FROM listens
      WHERE track_id = $1
    )`, 1)
	require.NoError(t, err)
	assert.True(t, exists, "expected listen row to exist")
	exists, err = store.RowExists(`
    SELECT EXISTS (
      SELECT 1 FROM releases_with_title
      WHERE title = $1
    )`, opts.TrackTitle)
	require.NoError(t, err)
	assert.True(t, exists, "expected created release to have track title as title")
	exists, err = store.RowExists(`
    SELECT EXISTS (
      SELECT 1 FROM artists_with_name
      WHERE name = $1
    )`, "Rat Tally")
	require.NoError(t, err)
	assert.True(t, exists, "expected primary artist to be created")
	exists, err = store.RowExists(`
    SELECT EXISTS (
      SELECT 1 FROM artists_with_name
      WHERE name = $1
    )`, "Madeline Kenney")
	require.NoError(t, err)
	assert.True(t, exists, "expected featured artist to be created")

	// assert that Rat Tally is the primary artist
	exists, err = store.RowExists(`
    SELECT EXISTS (
      SELECT 1 FROM artist_tracks
      WHERE artist_id = $1 AND is_primary = $2
    )`, 1, true)
	require.NoError(t, err)
	assert.True(t, exists, "expected primary artist to be marked as primary for track")
	exists, err = store.RowExists(`
    SELECT EXISTS (
      SELECT 1 FROM artist_releases
      WHERE artist_id = $1 AND is_primary = $2
    )`, 1, true)
	require.NoError(t, err)
	assert.True(t, exists, "expected primary artist to be marked as primary for release")
}

func TestNowPlayingCatalog_MatchAllMbzIDs(t *testing.T) {
	store := newTestDB()
	setupTestDataWithMbzIDs(store, t)

	// artist gets matched with musicbrainz id
	// release gets matched with mbz id
	// track gets matched with mbz id

	ctx := context.Background()
	mbzc := &mbz.MbzMockCaller{
		Artists:  mbzArtistData,
		Releases: mbzReleaseData,
		Tracks:   mbzTrackData,
	}
	artistMbzID := uuid.MustParse("00000000-0000-0000-0000-000000000001")
	releaseMbzID := uuid.MustParse("00000000-0000-0000-0000-000000000101")
	trackMbzID := uuid.MustParse("00000000-0000-0000-0000-000000001001")
	opts := catalog.SubmitListenOpts{
		MbzCaller:   mbzc,
		ArtistNames: []string{"ATARASHII GAKKO!"},
		Artist:      "ATARASHII GAKKO!",
		ArtistMbzIDs: []uuid.UUID{
			artistMbzID,
		},
		TrackTitle:     "Tokyo Calling",
		RecordingMbzID: trackMbzID,
		ReleaseTitle:   "AG! Calling",
		ReleaseMbzID:   releaseMbzID,
		Time:           time.Now(),
		UserID:         1,
	}

	err := publishCatalogFixture(t, ctx, store, opts)
	require.NoError(t, err)

	// Verify that the listen was saved
	exists, err := store.RowExists(`
    SELECT EXISTS (
      SELECT 1 FROM listens
      WHERE track_id = $1
    )`, 1)
	require.NoError(t, err)
	assert.True(t, exists, "expected listen row to exist")

	// verify that track, release group, and artist are existing ones and not duplicates
	count, err := store.Count(`
	SELECT COUNT(*) FROM tracks_with_title WHERE title = $1
	`, "Tokyo Calling")
	require.NoError(t, err)
	assert.Equal(t, 1, count, "duplicate track created")
	count, err = store.Count(`
	SELECT COUNT(*) FROM releases_with_title WHERE title = $1
	`, "AG! Calling")
	require.NoError(t, err)
	assert.Equal(t, 1, count, "duplicate release group created")
	count, err = store.Count(`
	SELECT COUNT(*) FROM artists_with_name WHERE name = $1
	`, "ATARASHII GAKKO!")
	require.NoError(t, err)
	assert.Equal(t, 1, count, "duplicate artist created")
}

// TestNowPlayingCatalog_ReleaseMBIDDisagreement88 compares live and durable album association.
func TestNowPlayingCatalog_ReleaseMBIDDisagreement88(t *testing.T) {
	const storedReleaseMBID = "00000000-0000-0000-0000-000000000101"
	for _, tc := range []struct {
		name, submittedTitle, returnedTitle string
		redirect                            bool
		wantAlbum                           int32
	}{
		{"unconfirmed ID", "AG! Calling", "", false, 1},
		{"confirmed same-title edition", "AG! Calling", "AG! Calling", false, 2},
		{"confirmed different title", "AG! Calling", "Different Album", false, 1},
		{"canonical redirect without matching title", "Player's album label", "AG! Calling", true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := db.WithProfile(t.Context(), 1)
			store := newTestDB()
			t.Cleanup(func() { store.Close(context.Background()) })
			const cacheKey = "now-playing:1"
			memkv.Store.Delete(cacheKey)
			t.Cleanup(func() { memkv.Store.Delete(cacheKey) })
			setupTestDataWithMbzIDs(store, t)
			cover := uuid.NewString()
			require.NoError(t, store.Exec("UPDATE releases SET image=? WHERE id=1", cover))
			received := uuid.New()
			client := &mbz.MbzMockCaller{}
			if tc.returnedTitle != "" {
				canonical := received.String()
				if tc.redirect {
					canonical = storedReleaseMBID
				}
				client.Releases = map[uuid.UUID]*mbz.MusicBrainzRelease{
					received: {ID: canonical, Title: tc.returnedTitle},
				}
			}
			for i, song := range []string{"Tokyo Calling", "Next Song"} {
				at := time.Unix(1700000000+int64(i)*200, 0)
				opts := catalog.SubmitListenOpts{
					MbzCaller: client, Artist: "ATARASHII GAKKO!", ProfileID: 1,
					TrackTitle: song, ReleaseTitle: tc.submittedTitle, ReleaseMbzID: received, Duration: 180,
				}
				require.NoError(t, catalog.PublishAndResolve(ctx, store, opts))
				playing, err := listening.ReadNowPlaying(ctx, store)
				require.NoError(t, err)
				require.True(t, playing.CurrentlyPlaying)

				receipts, err := store.AdmitOccurrence(ctx, ingest.Batch{
					ProfileID: 1, Source: ingest.ShadowSourceListenBrainz, Operation: "single",
					ClientKey: fmt.Sprintf("release-disagreement-%d", i), ReceivedAt: time.Now(),
					Items: []ingest.Item{{ListenedAt: at, Snapshot: ingest.Snapshot{
						Artist: opts.Artist, Title: song, Release: opts.ReleaseTitle, ReleaseMBID: received.String(),
					}}},
				})
				require.NoError(t, err)
				require.Len(t, receipts, 1)
				resolved, err := store.ResolveNextIngest(ctx, client)
				require.NoError(t, err)
				require.True(t, resolved)
				var state string
				var albumID int32
				require.NoError(t, store.QueryRow(`SELECT e.state, o.release_id FROM ingest_events e
					JOIN listens l ON l.event_id=e.event_id JOIN occurrences o ON o.id=l.track_id
					WHERE e.receipt_id=?`, receipts[0].ReceiptID).Scan(&state, &albumID))
				require.Equal(t, "accepted", state)
				require.Equal(t, tc.wantAlbum, albumID)
				assert.NotZero(t, playing.Track.ID)
				assert.Equal(t, albumID, playing.Track.AlbumID, song)
				if tc.wantAlbum == 1 {
					assert.Contains(t, playing.Track.Image.Small, cover)
				}
			}
			count, err := store.Count("SELECT count(*) FROM releases")
			require.NoError(t, err)
			require.EqualValues(t, tc.wantAlbum, count)
			var stored string
			require.NoError(t, store.QueryRow("SELECT musicbrainz_id FROM releases WHERE id=1").Scan(&stored))
			require.Equal(t, storedReleaseMBID, stored)
			if tc.wantAlbum == 2 {
				require.NoError(t, store.QueryRow("SELECT musicbrainz_id FROM releases WHERE id=2").Scan(&stored))
				require.Equal(t, received.String(), stored)
			}
		})
	}
}

// TestNowPlayingCatalog_ReleaseMBIDTie88 keeps equally eligible albums unlinked.
func TestNowPlayingCatalog_ReleaseMBIDTie88(t *testing.T) {
	ctx := db.WithProfile(t.Context(), 1)
	store := newTestDB()
	t.Cleanup(func() { store.Close(context.Background()) })
	memkv.Store.Delete("now-playing:1")
	t.Cleanup(func() { memkv.Store.Delete("now-playing:1") })
	setupTestDataSansMbzIDs(store, t)
	_, err := store.SaveAlbum(db.WithoutProfile(ctx), db.SaveAlbumOpts{Title: "AG! Calling", ArtistIDs: []int32{1}})
	require.NoError(t, err)

	received := uuid.New()
	for _, client := range []*mbz.MbzMockCaller{
		{},
		{Releases: map[uuid.UUID]*mbz.MusicBrainzRelease{received: {ID: received.String(), Title: "AG! Calling"}}},
	} {
		opts := catalog.SubmitListenOpts{
			MbzCaller: client, Artist: "ATARASHII GAKKO!", ProfileID: 1,
			TrackTitle: "Tokyo Calling", ReleaseTitle: "AG! Calling", ReleaseMbzID: received,
		}
		memkv.Store.Delete("now-playing:1") // Each client resolves its own playback.
		require.ErrorIs(t, catalog.PublishAndResolve(ctx, store, opts), db.ErrUncertainAlbum)
		playing, err := listening.ReadNowPlaying(ctx, store)
		require.NoError(t, err)
		require.True(t, playing.CurrentlyPlaying)
		require.Zero(t, playing.Track.ID)
	}
	count, err := store.Count("SELECT count(*) FROM releases WHERE musicbrainz_id IS NOT NULL")
	require.NoError(t, err)
	require.Zero(t, count)
	count, err = store.Count("SELECT count(*) FROM releases")
	require.NoError(t, err)
	require.Equal(t, 2, count)
	count, err = store.Count("SELECT count(*) FROM tracks")
	require.NoError(t, err)
	require.Equal(t, 1, count)
}

func TestNowPlayingCatalog_DoNotOverwriteMbzIDs(t *testing.T) {
	store := newTestDB()
	setupTestDataWithMbzIDs(store, t)

	// An unconfirmed release ID falls back to the existing album, where the recording mismatch is still rejected.

	ctx := context.Background()
	mbzc := &mbz.MbzMockCaller{
		Artists:  mbzArtistData,
		Releases: mbzReleaseData,
		Tracks:   mbzTrackData,
	}
	artistMbzID := uuid.MustParse("10000000-0000-0000-0000-000000000000")
	releaseMbzID := uuid.MustParse("01000000-0000-0000-0000-000000000000")
	existingReleaseMbzID := uuid.MustParse("00000000-0000-0000-0000-000000000101")
	trackMbzID := uuid.MustParse("00100000-0000-0000-0000-000000000000")
	opts := catalog.SubmitListenOpts{
		MbzCaller:   mbzc,
		ArtistNames: []string{"ATARASHII GAKKO!"},
		Artist:      "ATARASHII GAKKO!",
		ArtistMbzIDs: []uuid.UUID{
			artistMbzID,
		},
		TrackTitle:     "Tokyo Calling",
		RecordingMbzID: trackMbzID,
		ReleaseTitle:   "AG! Calling",
		ReleaseMbzID:   releaseMbzID,
		Time:           time.Now(),
		UserID:         1,
	}

	err := publishCatalogFixture(t, ctx, store, opts)
	require.ErrorIs(t, err, db.ErrTrackIdentityConflict)

	// Rejecting the recording mismatch leaves history and catalog IDs untouched.
	exists, err := store.RowExists(`
    SELECT EXISTS (
      SELECT 1 FROM listens
      WHERE track_id = $1
    )`, 1)
	require.NoError(t, err)
	assert.False(t, exists, "conflicting recording must not be saved")

	// verify that track, release group, and artist are existing ones and not duplicates
	count, err := store.Count(`
	SELECT COUNT(*) FROM tracks_with_title WHERE musicbrainz_id = $1
	`, trackMbzID)
	require.NoError(t, err)
	assert.Equal(t, 0, count, "duplicate track created")
	count, err = store.Count(`
	SELECT COUNT(*) FROM releases_with_title WHERE musicbrainz_id = $1
	`, releaseMbzID)
	require.NoError(t, err)
	assert.Equal(t, 0, count, "duplicate release group created")
	count, err = store.Count(`
	SELECT COUNT(*) FROM releases_with_title WHERE musicbrainz_id = $1
	`, existingReleaseMbzID)
	require.NoError(t, err)
	assert.Equal(t, 1, count, "existing release group should not be overwritten")
	count, err = store.Count(`
	SELECT COUNT(*) FROM artists_with_name WHERE musicbrainz_id = $1
	`, artistMbzID)
	require.NoError(t, err)
	assert.Equal(t, 0, count, "duplicate artist created")
}

func TestNowPlayingCatalog_MatchTrackFromMbzTitle(t *testing.T) {
	store := newTestDB()
	setupTestDataSansMbzIDs(store, t)

	ctx := context.Background()
	mbzc := &mbz.MbzMockCaller{
		Tracks: mbzTrackData,
	}
	trackMbzID := uuid.MustParse("00000000-0000-0000-0000-000000001001")
	opts := catalog.SubmitListenOpts{
		MbzCaller:      mbzc,
		ArtistNames:    []string{"ATARASHII GAKKO!"},
		Artist:         "ATARASHII GAKKO!",
		TrackTitle:     "Tokyo Calling - Alt Title",
		RecordingMbzID: trackMbzID,
		ReleaseTitle:   "AG! Calling",
		Time:           time.Now(),
		UserID:         1,
	}

	err := publishCatalogFixture(t, ctx, store, opts)
	require.NoError(t, err)

	// Verify that the listen was saved
	exists, err := store.RowExists(`
    SELECT EXISTS (
      SELECT 1 FROM listens
      WHERE track_id = $1
    )`, 1)
	require.NoError(t, err)
	assert.True(t, exists, "expected listen row to exist")

	// verify that track, release group, and artist are existing ones and not duplicates
	count, err := store.Count(`
	SELECT COUNT(*) FROM tracks_with_title WHERE title = $1
	`, "Tokyo Calling")
	require.NoError(t, err)
	assert.Equal(t, 1, count, "duplicate track created")
	count, err = store.Count(`
	SELECT COUNT(*) FROM releases_with_title WHERE title = $1
	`, "AG! Calling")
	require.NoError(t, err)
	assert.Equal(t, 1, count, "duplicate release group created")
	count, err = store.Count(`
	SELECT COUNT(*) FROM artists_with_name WHERE name = $1
	`, "ATARASHII GAKKO!")
	require.NoError(t, err)
	assert.Equal(t, 1, count, "duplicate artist created")
}

func TestNowPlayingCatalog_VariousArtistsRelease(t *testing.T) {
	store := newTestDB()

	ctx := context.Background()
	mbzc := &mbz.MbzMockCaller{
		Releases: mbzReleaseData,
	}
	releaseMbzID := uuid.MustParse("00000000-0000-0000-0000-000000000202")
	opts := catalog.SubmitListenOpts{
		MbzCaller:    mbzc,
		ArtistNames:  []string{"ARIANNE"},
		Artist:       "ARIANNE",
		TrackTitle:   "KOMM, SUSSER TOD (M-10 Director's Edit version)",
		ReleaseTitle: "Evangelion Finally",
		ReleaseMbzID: releaseMbzID,
		Time:         time.Now(),
		UserID:       1,
	}

	err := publishCatalogFixture(t, ctx, store, opts)
	require.NoError(t, err)

	// Verify that the listen was saved
	exists, err := store.RowExists(`
    SELECT EXISTS (
      SELECT 1 FROM listens
      WHERE track_id = $1
    )`, 1)
	require.NoError(t, err)
	assert.True(t, exists, "expected listen row to exist")

	// verify that track, release group, and artist are existing ones and not duplicates
	count, err := store.Count(`
	SELECT COUNT(*) FROM releases WHERE various_artists = $1
	`, 1)
	require.NoError(t, err)
	assert.EqualValues(t, 1, count)
}

func TestNowPlayingCatalog_MatchOneArtistMbzIDOneArtistName(t *testing.T) {
	store := newTestDB()
	setupTestDataWithMbzIDs(store, t)

	// artist gets matched with musicbrainz id
	// release gets matched with mbz id
	// track gets matched with mbz id

	ctx := context.Background()
	mbzc := &mbz.MbzMockCaller{
		Artists:  mbzArtistData,
		Releases: mbzReleaseData,
		Tracks:   mbzTrackData,
	}
	// i really do want to use real tracks for tests but i dont wanna set up all the data for one test
	artistMbzID := uuid.MustParse("00000000-0000-0000-0000-000000000001")
	releaseMbzID := uuid.MustParse("00000000-0000-0000-0000-000000000101")
	trackMbzID := uuid.MustParse("00000000-0000-0000-0000-000000001001")
	opts := catalog.SubmitListenOpts{
		MbzCaller:   mbzc,
		ArtistNames: []string{"ATARASHII GAKKO!", "Fake Artist"},
		Artist:      "ATARASHII GAKKO! feat. Fake Artist",
		ArtistMbzIDs: []uuid.UUID{
			artistMbzID,
		},
		TrackTitle:     "Tokyo Calling",
		RecordingMbzID: trackMbzID,
		ReleaseTitle:   "AG! Calling",
		ReleaseMbzID:   releaseMbzID,
		Time:           time.Now(),
		UserID:         1,
	}

	err := publishCatalogFixture(t, ctx, store, opts)
	require.NoError(t, err)

	// Verify that the listen was saved
	exists, err := store.RowExists(`
    SELECT EXISTS (
      SELECT 1 FROM listens
      WHERE track_id = $1
    )`, 1)
	require.NoError(t, err)
	assert.True(t, exists, "expected listen row to exist")

	// verify that track, release group, and artist are existing ones and not duplicates
	count, err := store.Count(`
	SELECT COUNT(*) FROM tracks_with_title WHERE title = $1
	`, "Tokyo Calling")
	require.NoError(t, err)
	assert.Equal(t, 1, count, "duplicate track created")
	count, err = store.Count(`
	SELECT COUNT(*) FROM releases_with_title WHERE title = $1
	`, "AG! Calling")
	require.NoError(t, err)
	assert.Equal(t, 1, count, "duplicate release group created")
	count, err = store.Count(`
	SELECT COUNT(*) FROM artists_with_name WHERE name = $1
	`, "ATARASHII GAKKO!")
	require.NoError(t, err)
	assert.Equal(t, 1, count, "duplicate artist created")
	count, err = store.Count(`
	SELECT COUNT(*) FROM artists_with_name WHERE name = $1
	`, "Fake Artist")
	require.NoError(t, err)
	assert.Equal(t, 1, count, "expected featured artist to be created")
}

func TestNowPlayingCatalog_MatchAllMbzIDsNoReleaseGroupIDNoTrackID(t *testing.T) {
	store := newTestDB()
	setupTestDataWithMbzIDs(store, t)

	// release group gets matched with release id
	// track gets matched with title and artist

	ctx := context.Background()
	mbzc := &mbz.MbzMockCaller{
		Artists:       mbzArtistData,
		ReleaseGroups: mbzReleaseGroupData,
		Releases:      mbzReleaseData,
		Tracks:        mbzTrackData,
	}
	artistMbzID := uuid.MustParse("00000000-0000-0000-0000-000000000001")
	releaseMbzID := uuid.MustParse("00000000-0000-0000-0000-000000000101")
	opts := catalog.SubmitListenOpts{
		MbzCaller:   mbzc,
		ArtistNames: []string{"ATARASHII GAKKO!"},
		Artist:      "ATARASHII GAKKO!",
		ArtistMbzIDs: []uuid.UUID{
			artistMbzID,
		},
		TrackTitle:   "Tokyo Calling",
		ReleaseTitle: "AG! Calling",
		ReleaseMbzID: releaseMbzID,
		Time:         time.Now(),
		UserID:       1,
	}

	err := publishCatalogFixture(t, ctx, store, opts)
	require.NoError(t, err)

	// Verify that the listen was saved
	exists, err := store.RowExists(`
    SELECT EXISTS (
      SELECT 1 FROM listens
      WHERE track_id = $1
    )`, 1)
	require.NoError(t, err)
	assert.True(t, exists, "expected listen row to exist")

	// verify that track, release group, and artist are existing ones and not duplicates
	count, err := store.Count(`
	SELECT COUNT(*) FROM releases_with_title WHERE title = $1
	`, "AG! Calling")
	require.NoError(t, err)
	assert.Equal(t, 1, count, "duplicate release created")
	count, err = store.Count(`
	SELECT COUNT(*) FROM tracks_with_title WHERE title = $1
	`, "Tokyo Calling")
	require.NoError(t, err)
	assert.Equal(t, 1, count, "duplicate track created")
}

func TestNowPlayingCatalog_MatchNoMbzIDs(t *testing.T) {
	store := newTestDB()
	setupTestDataSansMbzIDs(store, t)

	ctx := context.Background()
	mbzc := &mbz.MbzMockCaller{}
	opts := catalog.SubmitListenOpts{
		MbzCaller:    mbzc,
		ArtistNames:  []string{"ATARASHII GAKKO!"},
		Artist:       "ATARASHII GAKKO!",
		TrackTitle:   "Tokyo Calling",
		ReleaseTitle: "AG! Calling",
		Time:         time.Now(),
		UserID:       1,
	}

	err := publishCatalogFixture(t, ctx, store, opts)
	require.NoError(t, err)

	// Verify that the listen was saved
	exists, err := store.RowExists(`
    SELECT EXISTS (
      SELECT 1 FROM listens
      WHERE track_id = $1
    )`, 1)
	require.NoError(t, err)
	assert.True(t, exists, "expected listen row to exist")

	// verify that track, release group, and artist are existing ones and not duplicates
	count, err := store.Count(`
	SELECT COUNT(*) FROM artists_with_name WHERE name = $1 AND musicbrainz_id IS NULL
	`, "ATARASHII GAKKO!")
	require.NoError(t, err)
	assert.Equal(t, 1, count, "duplicate artist created or has been associated with fake musicbrainz id")
	count, err = store.Count(`
	SELECT COUNT(*) FROM releases_with_title WHERE title = $1 AND musicbrainz_id IS NULL
	`, "AG! Calling")
	require.NoError(t, err)
	assert.Equal(t, 1, count, "duplicate release created or has been associated with fake musicbrainz id")
	count, err = store.Count(`
	SELECT COUNT(*) FROM tracks_with_title WHERE title = $1 AND musicbrainz_id IS NULL
	`, "Tokyo Calling")
	require.NoError(t, err)
	assert.Equal(t, 1, count, "duplicate track created or has been associated with fake musicbrainz id")
}

func TestNowPlayingCatalog_UpdateTrackDuration(t *testing.T) {
	store := newTestDB()
	setupTestDataSansMbzIDs(store, t)

	ctx := context.Background()
	mbzc := &mbz.MbzMockCaller{}
	opts := catalog.SubmitListenOpts{
		MbzCaller:    mbzc,
		ArtistNames:  []string{"ATARASHII GAKKO!"},
		Artist:       "ATARASHII GAKKO!",
		TrackTitle:   "Tokyo Calling",
		ReleaseTitle: "AG! Calling",
		Time:         time.Now(),
		Duration:     191,
		UserID:       1,
	}

	err := publishCatalogFixture(t, ctx, store, opts)
	require.NoError(t, err)

	// Verify that the listen was saved
	exists, err := store.RowExists(`
    SELECT EXISTS (
      SELECT 1 FROM listens
      WHERE track_id = $1
    )`, 1)
	require.NoError(t, err)
	assert.True(t, exists, "expected listen row to exist")

	count, err := store.Count(`
	SELECT COUNT(*) FROM tracks_with_title WHERE title = $1 AND duration = 191
	`, "Tokyo Calling")
	require.NoError(t, err)
	assert.Equal(t, 1, count, "expected duration to be updated")
}

func TestNowPlayingCatalog_UpdateTrackDurationWithMbz(t *testing.T) {
	store := newTestDB()
	setupTestDataSansMbzIDs(store, t)

	ctx := context.Background()
	mbzc := &mbz.MbzMockCaller{
		Tracks: mbzTrackData,
	}
	opts := catalog.SubmitListenOpts{
		MbzCaller:      mbzc,
		ArtistNames:    []string{"ATARASHII GAKKO!"},
		Artist:         "ATARASHII GAKKO!",
		TrackTitle:     "Tokyo Calling",
		RecordingMbzID: uuid.MustParse("00000000-0000-0000-0000-000000001001"),
		ReleaseTitle:   "AG! Calling",
		Time:           time.Now(),
		UserID:         1,
	}

	err := publishCatalogFixture(t, ctx, store, opts)
	require.NoError(t, err)

	// Verify that the listen was saved
	exists, err := store.RowExists(`
    SELECT EXISTS (
      SELECT 1 FROM listens
      WHERE track_id = $1
    )`, 1)
	require.NoError(t, err)
	assert.True(t, exists, "expected listen row to exist")

	count, err := store.Count(`
	SELECT COUNT(*) FROM tracks_with_title WHERE title = $1 AND duration = 191
	`, "Tokyo Calling")
	require.NoError(t, err)
	assert.Equal(t, 1, count, "expected duration to be updated")
}

func TestNowPlayingCatalog_MatchFromTrackTitleNoMbzIDs(t *testing.T) {
	store := newTestDB()
	setupTestDataSansMbzIDs(store, t)

	ctx := context.Background()
	mbzc := &mbz.MbzMockCaller{
		Artists: mbzArtistData,
	}
	opts := catalog.SubmitListenOpts{
		MbzCaller: mbzc,
		ArtistMbzIDs: []uuid.UUID{
			uuid.MustParse("00000000-0000-0000-0000-000000000001"),
		},
		Artist:       "ATARASHII GAKKO!",
		TrackTitle:   "Tokyo Calling",
		ReleaseTitle: "AG! Calling",
		Time:         time.Now(),
		UserID:       1,
	}

	err := publishCatalogFixture(t, ctx, store, opts)
	require.NoError(t, err)

	// Verify that the listen was saved
	exists, err := store.RowExists(`
    SELECT EXISTS (
      SELECT * FROM listens
      WHERE track_id = $1
    )`, 1)
	require.NoError(t, err)
	assert.True(t, exists, "expected listen row to exist")

	// verify that track, release group, and artist are existing ones and not duplicates
	count, err := store.Count(`
	SELECT COUNT(*) FROM artists_with_name WHERE name = $1
	`, "ATARASHII GAKKO!")
	require.NoError(t, err)
	assert.Equal(t, 1, count, "duplicate artist created")
	count, err = store.Count(`
	SELECT COUNT(*) FROM releases_with_title WHERE title = $1
	`, "AG! Calling")
	require.NoError(t, err)
	assert.Equal(t, 1, count, "duplicate release created")
}

func TestNowPlayingCatalog_AssociateAllMbzIDs(t *testing.T) {
	store := newTestDB()
	setupTestDataSansMbzIDs(store, t)

	// existing artist gets associated with mbz id (also updates aliases)
	// exisiting release gets associated with mbz id
	// existing track gets associated with mbz id (with new artist association)

	ctx := context.Background()
	mbzc := &mbz.MbzMockCaller{
		Artists:  mbzArtistData,
		Releases: mbzReleaseData,
		Tracks:   mbzTrackData,
	}
	artistMbzID := uuid.MustParse("00000000-0000-0000-0000-000000000001")
	releaseMbzID := uuid.MustParse("00000000-0000-0000-0000-000000000101")
	trackMbzID := uuid.MustParse("00000000-0000-0000-0000-000000001001")
	opts := catalog.SubmitListenOpts{
		MbzCaller:   mbzc,
		ArtistNames: []string{"ATARASHII GAKKO!"},
		Artist:      "ATARASHII GAKKO!",
		ArtistMbzIDs: []uuid.UUID{
			artistMbzID,
		},
		TrackTitle:     "Tokyo Calling",
		RecordingMbzID: trackMbzID,
		ReleaseTitle:   "AG! Calling",
		ReleaseMbzID:   releaseMbzID,
		Time:           time.Now(),
		UserID:         1,
	}

	err := publishCatalogFixture(t, ctx, store, opts)
	require.NoError(t, err)

	// Verify that the listen was saved
	exists, err := store.RowExists(`
    SELECT EXISTS (
      SELECT 1 FROM listens
      WHERE track_id = $1
    )`, 1)
	require.NoError(t, err)
	assert.True(t, exists, "expected listen row to exist")

	// verify that track, release group, and artist are existing ones and not duplicates
	count, err := store.Count(`
	SELECT COUNT(*) FROM tracks_with_title WHERE title = $1
	`, "Tokyo Calling")
	require.NoError(t, err)
	assert.Equal(t, 1, count, "duplicate track created")
	count, err = store.Count(`
	SELECT COUNT(*) FROM releases_with_title WHERE title = $1
	`, "AG! Calling")
	require.NoError(t, err)
	assert.Equal(t, 1, count, "duplicate release created")
	count, err = store.Count(`
	SELECT COUNT(*) FROM artists_with_name WHERE name = $1
	`, "ATARASHII GAKKO!")
	require.NoError(t, err)
	assert.Equal(t, 1, count, "duplicate artist created")

	// Verify that the mbz ids were saved
	exists, err = store.RowExists(`
    SELECT EXISTS (
      SELECT 1 FROM tracks
      WHERE musicbrainz_id = $1
    )`, trackMbzID)
	require.NoError(t, err)
	assert.True(t, exists, "expected track row with mbz id to exist")
	exists, err = store.RowExists(`
    SELECT EXISTS (
      SELECT 1 FROM artists
      WHERE musicbrainz_id = $1
    )`, artistMbzID)
	require.NoError(t, err)
	assert.True(t, exists, "expected artist row with mbz id to exist")
	exists, err = store.RowExists(`
    SELECT EXISTS (
      SELECT 1 FROM releases
      WHERE musicbrainz_id = $1
    )`, releaseMbzID)
	require.NoError(t, err)
	assert.True(t, exists, "expected release row with mbz id to exist")
}

func TestNowPlayingCatalog_AssociateAllMbzIDsWithMbzUnreachable(t *testing.T) {
	store := newTestDB()
	setupTestDataSansMbzIDs(store, t)

	// existing artist gets associated with mbz id (also updates aliases)
	// exisiting release gets associated with mbz id
	// existing track gets associated with mbz id (with new artist association)

	ctx := context.Background()
	mbzc := &mbz.MbzErrorCaller{}
	artistMbzID := uuid.MustParse("00000000-0000-0000-0000-000000000001")
	releaseMbzID := uuid.MustParse("00000000-0000-0000-0000-000000000101")
	trackMbzID := uuid.MustParse("00000000-0000-0000-0000-000000001001")
	opts := catalog.SubmitListenOpts{
		MbzCaller:   mbzc,
		ArtistNames: []string{"ATARASHII GAKKO!"},
		Artist:      "ATARASHII GAKKO!",
		ArtistMbzIDs: []uuid.UUID{
			artistMbzID,
		},
		TrackTitle:     "Tokyo Calling",
		RecordingMbzID: trackMbzID,
		ReleaseTitle:   "AG! Calling",
		ReleaseMbzID:   releaseMbzID,
		Time:           time.Now(),
		UserID:         1,
	}

	err := publishCatalogFixture(t, ctx, store, opts)
	require.NoError(t, err)

	// Verify that the listen was saved
	exists, err := store.RowExists(`
    SELECT EXISTS (
      SELECT 1 FROM listens
      WHERE track_id = $1
    )`, 1)
	require.NoError(t, err)
	assert.True(t, exists, "expected listen row to exist")

	// verify that track, release group, and artist are existing ones and not duplicates
	count, err := store.Count(`
	SELECT COUNT(*) FROM tracks_with_title WHERE title = $1
	`, "Tokyo Calling")
	require.NoError(t, err)
	assert.Equal(t, 1, count, "duplicate track created")
	count, err = store.Count(`
	SELECT COUNT(*) FROM releases_with_title WHERE title = $1
	`, "AG! Calling")
	require.NoError(t, err)
	assert.Equal(t, 1, count, "duplicate release created")
	count, err = store.Count(`
	SELECT COUNT(*) FROM artists_with_name WHERE name = $1
	`, "ATARASHII GAKKO!")
	require.NoError(t, err)
	assert.Equal(t, 1, count, "duplicate artist created")

	// Verify that the mbz ids were saved
	exists, err = store.RowExists(`
    SELECT EXISTS (
      SELECT 1 FROM tracks
      WHERE musicbrainz_id = $1
    )`, trackMbzID)
	require.NoError(t, err)
	assert.True(t, exists, "expected track row with mbz id to exist")
	exists, err = store.RowExists(`
    SELECT EXISTS (
      SELECT 1 FROM artists
      WHERE musicbrainz_id = $1
    )`, artistMbzID)
	require.NoError(t, err)
	// as artist names and mbz ids can be ids with unknown order
	assert.False(t, exists, "artists cannot be associated with mbz ids when mbz is unreachable")
	exists, err = store.RowExists(`
    SELECT EXISTS (
      SELECT 1 FROM releases
      WHERE musicbrainz_id = $1
    )`, releaseMbzID)
	require.NoError(t, err)
	assert.True(t, exists, "expected release row with mbz id to exist")
}

func TestNowPlayingCatalog_AssociateReleaseAliases(t *testing.T) {
	store := newTestDB()
	setupTestDataSansMbzIDs(store, t)

	// existing artist gets associated with mbz id (also updates aliases)
	// exisiting release group gets associated with mbz id
	// existing track gets associated with mbz id (with new artist association)

	ctx := context.Background()
	mbzc := &mbz.MbzMockCaller{
		Artists:       mbzArtistData,
		Releases:      mbzReleaseData,
		Tracks:        mbzTrackData,
		ReleaseGroups: mbzReleaseGroupData,
	}
	artistMbzID := uuid.MustParse("00000000-0000-0000-0000-000000000001")
	releaseGroupMbzID := uuid.MustParse("00000000-0000-0000-0000-000000000011")
	releaseMbzID := uuid.MustParse("00000000-0000-0000-0000-000000000101")
	trackMbzID := uuid.MustParse("00000000-0000-0000-0000-000000001001")
	opts := catalog.SubmitListenOpts{
		MbzCaller:   mbzc,
		ArtistNames: []string{"ATARASHII GAKKO!"},
		Artist:      "ATARASHII GAKKO!",
		ArtistMbzIDs: []uuid.UUID{
			artistMbzID,
		},
		TrackTitle:        "Tokyo Calling",
		RecordingMbzID:    trackMbzID,
		ReleaseTitle:      "AG! Calling",
		ReleaseMbzID:      releaseMbzID,
		ReleaseGroupMbzID: releaseGroupMbzID,
		Time:              time.Now(),
		UserID:            1,
	}

	err := publishCatalogFixture(t, ctx, store, opts)
	require.NoError(t, err)

	// Verify that the listen was saved
	exists, err := store.RowExists(`
    SELECT EXISTS (
      SELECT 1 FROM listens
      WHERE track_id = $1
    )`, 1)
	require.NoError(t, err)
	assert.True(t, exists, "expected listen row to exist")

	// verify that track, release group, and artist are existing ones and not duplicates
	count, err := store.Count(`
	SELECT COUNT(*) FROM release_aliases WHERE alias = $1
	`, "AG! Calling - Alt Title")
	require.NoError(t, err)
	assert.Equal(t, 1, count, "expected release alias to exist")
}

func TestNowPlayingCatalog_MusicBrainzUnreachable(t *testing.T) {
	store := newTestDB()

	// test don't fail when mbz unreachable

	ctx := context.Background()
	mbzc := &mbz.MbzErrorCaller{}
	artistMbzID := uuid.MustParse("00000000-0000-0000-0000-000000000001")
	releaseGroupMbzID := uuid.MustParse("00000000-0000-0000-0000-000000000011")
	releaseMbzID := uuid.MustParse("00000000-0000-0000-0000-000000000101")
	trackMbzID := uuid.MustParse("00000000-0000-0000-0000-000000001001")
	opts := catalog.SubmitListenOpts{
		MbzCaller:   mbzc,
		ArtistNames: []string{"ATARASHII GAKKO!"},
		Artist:      "ATARASHII GAKKO!",
		ArtistMbzIDs: []uuid.UUID{
			artistMbzID,
		},
		TrackTitle:        "Tokyo Calling",
		RecordingMbzID:    trackMbzID,
		ReleaseTitle:      "AG! Calling",
		ReleaseMbzID:      releaseMbzID,
		ReleaseGroupMbzID: releaseGroupMbzID,
		Time:              time.Now(),
		UserID:            1,
	}

	err := publishCatalogFixture(t, ctx, store, opts)
	require.NoError(t, err)

	// Verify that the listen was saved
	exists, err := store.RowExists(`
    SELECT EXISTS (
      SELECT 1 FROM listens
      WHERE track_id = $1
    )`, 1)
	require.NoError(t, err)
	assert.True(t, exists, "expected listen row to exist")
}

func TestNowPlayingCatalog_MusicBrainzUnreachableMBIDMappings(t *testing.T) {
	store := newTestDB()

	// correctly associate MBID when musicbrainz unreachable, but map provided

	ctx := context.Background()
	mbzc := &mbz.MbzErrorCaller{}
	artistMbzID := uuid.MustParse("00000000-0000-0000-0000-000000000001")
	artist2MbzID := uuid.MustParse("00000000-0000-0000-0000-000000000002")
	releaseGroupMbzID := uuid.MustParse("00000000-0000-0000-0000-000000000011")
	releaseMbzID := uuid.MustParse("00000000-0000-0000-0000-000000000101")
	trackMbzID := uuid.MustParse("00000000-0000-0000-0000-000000001001")
	artistMbzIdMap := []catalog.ArtistMbidMap{{Artist: "ATARASHII GAKKO!", Mbid: artistMbzID}, {Artist: "Featured Artist", Mbid: artist2MbzID}}
	opts := catalog.SubmitListenOpts{
		MbzCaller:   mbzc,
		ArtistNames: []string{"ATARASHII GAKKO!", "Featured Artist"},
		Artist:      "ATARASHII GAKKO! feat. Featured Artist",
		ArtistMbzIDs: []uuid.UUID{
			artistMbzID,
		},
		TrackTitle:         "Tokyo Calling",
		RecordingMbzID:     trackMbzID,
		ReleaseTitle:       "AG! Calling",
		ReleaseMbzID:       releaseMbzID,
		ReleaseGroupMbzID:  releaseGroupMbzID,
		ArtistMbidMappings: artistMbzIdMap,
		Time:               time.Now(),
		UserID:             1,
	}

	err := publishCatalogFixture(t, ctx, store, opts)
	require.NoError(t, err)

	// Verify that the listen was saved
	exists, err := store.RowExists(`
    SELECT EXISTS (
      SELECT 1 FROM listens
      WHERE track_id = $1
    )`, 1)
	require.NoError(t, err)
	assert.True(t, exists, "expected listen row to exist")

	// Verify that the artist has the mbid saved
	exists, err = store.RowExists(`
    SELECT EXISTS (
      SELECT 1 FROM artists
      WHERE musicbrainz_id = $1
    )`, artistMbzID)
	require.NoError(t, err)
	assert.True(t, exists, "expected artist to have correct musicbrainz id")

	// Verify that the artist has the mbid saved
	exists, err = store.RowExists(`
    SELECT EXISTS (
      SELECT 1 FROM artists
      WHERE musicbrainz_id = $1
    )`, artist2MbzID)
	require.NoError(t, err)
	assert.True(t, exists, "expected artist to have correct musicbrainz id")
}
