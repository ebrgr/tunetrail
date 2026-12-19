package listening

import (
	"context"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/memkv"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/stretchr/testify/require"
)

type delayedPlayback356 struct {
	db.TrackStore
	started, resume chan struct{}
}

// GetTrack holds the catalog lookup while a newer playback replaces the snapshot.
func (s delayedPlayback356) GetTrack(context.Context, db.GetTrackOpts) (*models.Track, error) {
	close(s.started)
	<-s.resume
	return &models.Track{ID: 7}, nil
}

// TestPlaybackRevision356 pairs old metadata with its own revision during concurrent replacement.
func TestPlaybackRevision356(t *testing.T) {
	const profile = 356
	const key = "now-playing:356"
	t.Cleanup(func() { memkv.Store.Delete(key) })
	entry := NowPlayingEntry{TrackID: 7, StartedAt: time.Now().Truncate(time.Second), Metadata: SubmittedMetadata{TrackMeta: []byte(`{"release_name":"First"}`)}}
	memkv.Store.Set(key, entry)
	first, _ := State(profile)
	store := delayedPlayback356{started: make(chan struct{}), resume: make(chan struct{})}
	type result struct {
		playing NowPlaying
		err     error
	}
	done := make(chan result, 1)
	go func() {
		playing, err := ReadNowPlaying(db.WithProfile(context.Background(), profile), store)
		done <- result{playing, err}
	}()
	<-store.started
	entry.Metadata.TrackMeta = []byte(`{"release_name":"Second"}`)
	memkv.Store.Set(key, entry)
	second, _ := State(profile)
	close(store.resume)
	got := <-done
	require.NoError(t, got.err)
	require.Equal(t, first, got.playing.Token)
	require.JSONEq(t, `{"release_name":"First"}`, string(got.playing.Submitted.TrackMeta))
	require.NotEqual(t, first, second)
	// Identical starts within one second must still announce a new submission.
	memkv.Store.Set(key, entry)
	third, _ := State(profile)
	require.NotEqual(t, second, third)
	require.Regexp(t, `^v[0-9a-f-]+\.[0-9]+$`, third)
}
