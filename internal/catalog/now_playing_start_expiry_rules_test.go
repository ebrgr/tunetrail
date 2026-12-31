package catalog

import (
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/memkv"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/stretchr/testify/require"
)

// playback189 reads the published value without a catalog or historical listen.
func playback189(t *testing.T, profile int32) listening.NowPlayingEntry {
	t.Helper()
	value, found := memkv.Store.Get(fmt.Sprintf("now-playing:%d", profile))
	require.True(t, found)
	entry, ok := value.(listening.NowPlayingEntry)
	require.True(t, ok)
	return entry
}

// TestNowPlayingPlausibility covers receipt time, clock skew and track lifetime boundaries.
func TestNowPlayingPlausibility(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		receivedAt := time.Now()
		t.Cleanup(func() { memkv.Store.Delete("now-playing:18901") })
		for _, tc := range []struct {
			name      string
			duration  int32
			requested time.Time
			want      time.Time
		}{
			{"missing timestamp", 180, time.Time{}, receivedAt},
			{"plausible timestamp", 180, receivedAt.Add(-30 * time.Second), receivedAt.Add(-30 * time.Second)},
			{"future tolerance inclusive", 180, receivedAt.Add(5 * time.Second), receivedAt.Add(5 * time.Second)},
			{"too far in future", 180, receivedAt.Add(5*time.Second + time.Nanosecond), receivedAt},
			{"older than duration", 180, receivedAt.Add(-180*time.Second - time.Nanosecond), receivedAt},
			{"unknown duration plausible", 0, receivedAt.Add(-9 * time.Minute), receivedAt.Add(-9 * time.Minute)},
			{"unknown duration too old", 0, receivedAt.Add(-11 * time.Minute), receivedAt},
			{"negative duration fallback", -1, time.Time{}, receivedAt},
		} {
			memkv.Store.Delete("now-playing:18901")
			setNowPlaying(18901, &models.Track{ID: 1, Duration: tc.duration}, tc.requested, receivedAt, listening.SubmittedMetadata{}, listening.SubmittedIdentity{})
			require.Equal(t, tc.want, playback189(t, 18901).StartedAt, tc.name)
		}
		// An exactly exhausted duration is plausible, but already expired.
		memkv.Store.Delete("now-playing:18901")
		setNowPlaying(18901, &models.Track{ID: 1, Duration: 180}, receivedAt.Add(-180*time.Second), receivedAt, listening.SubmittedMetadata{}, listening.SubmittedIdentity{})
		_, found := memkv.Store.Get("now-playing:18901")
		require.False(t, found)
	})
}

// TestNowPlayingRepeatsAndChanges verifies that a live repeat is ignored, and
// track changes and profile scope (ISSUE-393).
func TestNowPlayingRepeatsAndChanges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t.Cleanup(func() { memkv.Store.Delete("now-playing:18902"); memkv.Store.Delete("now-playing:18903") })
		a := &models.Track{ID: 1, Duration: 180}
		b := &models.Track{ID: 2, Duration: 180}
		first := time.Now()
		setNowPlaying(18902, a, time.Time{}, first, listening.SubmittedMetadata{}, listening.SubmittedIdentity{})
		token, deadline := listening.State(18902)
		time.Sleep(10 * time.Second)
		// Neither a newer timestamp nor new metadata changes a live repeat.
		meta := listening.SubmittedMetadata{TrackMeta: []byte(`{"additional_info":{"duration":600}}`)}
		setNowPlaying(18902, a, time.Now(), time.Now(), meta, listening.SubmittedIdentity{})
		require.Equal(t, listening.NowPlayingEntry{TrackID: 1, StartedAt: first, ReceivedAt: first}, playback189(t, 18902))
		sameToken, sameDeadline := listening.State(18902)
		require.Equal(t, token, sameToken)
		require.Equal(t, deadline, sameDeadline)
		setNowPlaying(18903, a, time.Time{}, time.Now(), listening.SubmittedMetadata{}, listening.SubmittedIdentity{})
		require.Equal(t, time.Now(), playback189(t, 18903).StartedAt)
		setNowPlaying(18902, b, time.Time{}, time.Now(), listening.SubmittedMetadata{}, listening.SubmittedIdentity{})
		require.Equal(t, listening.NowPlayingEntry{TrackID: 2, StartedAt: time.Now(), ReceivedAt: time.Now()}, playback189(t, 18902))
		explicit := time.Now().Add(-5 * time.Second)
		setNowPlaying(18902, a, explicit, time.Now(), listening.SubmittedMetadata{}, listening.SubmittedIdentity{})
		require.Equal(t, explicit, playback189(t, 18902).StartedAt)
	})
}

// TestNowPlayingExpiry covers the deadline by duration source, which repeats do
// not extend (ISSUE-393).
func TestNowPlayingExpiry(t *testing.T) {
	for _, tc := range []struct {
		name     string
		catalog  int32
		meta     string
		lifetime time.Duration
	}{
		{"catalog duration", 180, "", 180 * time.Second},
		{"unknown duration", 0, "", 10 * time.Minute},
		{"submitted seconds beat catalog", 22, `{"additional_info":{"duration":600}}`, 600 * time.Second},
		{"submitted milliseconds beat catalog", 600, `{"additional_info":{"duration_ms":266000}}`, 266 * time.Second},
		{"invalid submission uses catalog", 180, `{"additional_info":{"duration":-1,"duration_ms":999}}`, 180 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				t.Cleanup(func() { memkv.Store.Delete("now-playing:18904") })
				a := &models.Track{ID: 1, Duration: tc.catalog}
				meta := listening.SubmittedMetadata{TrackMeta: []byte(tc.meta)}
				first := time.Now()
				setNowPlaying(18904, a, time.Time{}, first, meta, listening.SubmittedIdentity{})
				_, expiresAt := listening.State(18904)
				require.Equal(t, first.Add(tc.lifetime), expiresAt)
				time.Sleep(tc.lifetime - time.Second)
				setNowPlaying(18904, a, time.Time{}, time.Now(), meta, listening.SubmittedIdentity{})
				_, expiresAt = listening.State(18904)
				require.Equal(t, first.Add(tc.lifetime), expiresAt)
				time.Sleep(time.Second)
				_, found := memkv.Store.Get("now-playing:18904")
				require.False(t, found)
				setNowPlaying(18904, a, time.Time{}, time.Now(), meta, listening.SubmittedIdentity{})
				require.Equal(t, time.Now(), playback189(t, 18904).StartedAt)
			})
		})
	}
}

// TestNowPlayingConcurrentRepeats preserves the first live start under concurrent notifications.
func TestNowPlayingConcurrentRepeats(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t.Cleanup(func() { memkv.Store.Delete("now-playing:18905") })
		a := &models.Track{ID: 1, Duration: 180}
		first := time.Now()
		setNowPlaying(18905, a, time.Time{}, first, listening.SubmittedMetadata{}, listening.SubmittedIdentity{})
		time.Sleep(time.Second)
		var wg sync.WaitGroup
		for range 32 {
			wg.Go(func() {
				setNowPlaying(18905, a, time.Time{}, time.Now(), listening.SubmittedMetadata{}, listening.SubmittedIdentity{})
			})
		}
		wg.Wait()
		require.Equal(t, first, playback189(t, 18905).StartedAt)
	})
}
