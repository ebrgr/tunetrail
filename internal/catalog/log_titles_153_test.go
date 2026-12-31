package catalog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/images"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
)

// TestTitlesOnlyInDebugLogs153 runs the image and duration lookups with every outcome. Lines above debug
// identify the entry by its ID, and a failure keeps its reason.
func TestTitlesOnlyInDebugLogs153(t *testing.T) {
	for name, outcome := range map[string]struct {
		url string
		err error
	}{
		"found":     {url: "https://images.example.test/fictional.jpg"},
		"not found": {},
		"failed":    {err: errors.New("provider unavailable")},
	} {
		t.Run(name, func(t *testing.T) {
			store, artists, albums := fictionalCatalog(t, 1)
			recording := uuid.New()
			_, err := store.SaveTrack(t.Context(), db.SaveTrackOpts{
				Title: "Fictional track", AlbumID: albums[0], ArtistIDs: []int32{artists[0]}, RecordingMbzID: recording})
			require.NoError(t, err)
			tracks := map[uuid.UUID]*mbz.MusicBrainzTrack{}
			if outcome.err == nil {
				tracks[recording] = &mbz.MusicBrainzTrack{ID: recording.String(), Title: "Fictional track", LengthMs: 180000}
			}

			var output bytes.Buffer
			log := zerolog.New(&output).Level(zerolog.DebugLevel)
			ctx := logger.NewContext(&log)
			sources := fixtureImages(imageFixture{
				artist: func(context.Context, images.ArtistImageOpts) (string, error) { return outcome.url, outcome.err },
				album:  func(context.Context, images.AlbumImageOpts) (string, error) { return outcome.url, outcome.err },
			})
			require.NoError(t, FetchMissingArtistImages(ctx, store, sources))
			require.NoError(t, FetchMissingAlbumImages(ctx, store, sources))
			require.NoError(t, BackfillTrackDurationsFromMusicBrainz(ctx, store, &mbz.MbzMockCaller{Tracks: tracks}))

			seen := map[string]bool{}
			for line := range strings.Lines(output.String()) {
				var entry map[string]any
				require.NoError(t, json.Unmarshal([]byte(line), &entry))
				if entry["level"] == "debug" {
					continue
				}
				require.NotContains(t, strings.ToLower(line), "fictional")
				for _, key := range []string{"artist_id", "album_id", "track_id"} {
					if entry[key] != nil {
						seen[key] = true
						// The photo chain logs each provider's reason itself, at debug.
						if outcome.err != nil && key != "artist_id" {
							require.NotEmpty(t, entry["error"], line)
						}
					}
				}
			}
			require.Len(t, seen, 3, output.String())
			if outcome.err != nil {
				require.Contains(t, output.String(), `"error":"provider unavailable","provider":"fixture","message":"GetArtistImage`)
			}
		})
	}
}
