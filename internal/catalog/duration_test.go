package catalog_test

import (
	"context"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/catalog"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBackfillDuration(t *testing.T) {
	store := newTestDB()

	setupTestDataWithMbzIDs(store, t)

	ctx := context.Background()
	mbzc := &mbz.MbzMockCaller{
		Artists:  mbzArtistData,
		Releases: mbzReleaseData,
		Tracks:   mbzTrackData,
	}

	var err error

	err = catalog.BackfillTrackDurationsFromMusicBrainz(context.Background(), store, &mbz.MbzErrorCaller{})
	assert.NoError(t, err)

	err = catalog.BackfillTrackDurationsFromMusicBrainz(ctx, store, mbzc)
	assert.NoError(t, err)

	count, err := store.Count(`
		SELECT COUNT(*) FROM tracks_with_title WHERE title = $1 AND duration > 0
		`, "Tokyo Calling")
	require.NoError(t, err)
	assert.Equal(t, 1, count, "track was not updated with duration")
}

// A length that the catalog cannot store stays unknown in both paths that ask MusicBrainz (#91).
func TestUnusableMusicBrainzLengthStaysUnknown(t *testing.T) {
	recording := uuid.MustParse("00000000-0000-0000-0000-000000001001")
	for name, length := range map[string]int{"too long": 3_000_000_000_000, "negative": -5000} {
		mbzc := &mbz.MbzMockCaller{
			Artists:       mbzArtistData,
			ReleaseGroups: mbzReleaseGroupData,
			Releases:      mbzReleaseData,
			Tracks:        map[uuid.UUID]*mbz.MusicBrainzTrack{recording: {Title: "Tokyo Calling", LengthMs: length}},
		}
		unknown := func(t *testing.T, store *sqlite.Sqlite) {
			t.Helper()
			count, err := store.Count(`SELECT COUNT(*) FROM tracks_with_title WHERE title = $1 AND duration = 0`, "Tokyo Calling")
			require.NoError(t, err)
			require.Equal(t, 1, count)
		}
		t.Run(name+" in the backfill", func(t *testing.T) {
			store := newTestDB()
			setupTestDataWithMbzIDs(store, t)
			require.NoError(t, catalog.BackfillTrackDurationsFromMusicBrainz(t.Context(), store, mbzc))
			unknown(t, store)
		})
		t.Run(name+" while playing", func(t *testing.T) {
			store := newTestDB()
			require.NoError(t, publishCatalogFixture(t, t.Context(), store, catalog.SubmitListenOpts{
				MbzCaller:         mbzc,
				ArtistNames:       []string{"ATARASHII GAKKO!"},
				Artist:            "ATARASHII GAKKO!",
				ArtistMbzIDs:      []uuid.UUID{uuid.MustParse("00000000-0000-0000-0000-000000000001")},
				TrackTitle:        "Tokyo Calling",
				RecordingMbzID:    recording,
				ReleaseTitle:      "AG! Calling",
				ReleaseMbzID:      uuid.MustParse("00000000-0000-0000-0000-000000000101"),
				ReleaseGroupMbzID: uuid.MustParse("00000000-0000-0000-0000-000000000011"),
				Time:              time.Now(),
				UserID:            1,
			}))
			unknown(t, store)
		})
	}
}
