package catalog

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/images"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/ebrgr/tunetrail/internal/memkv"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/ebrgr/tunetrail/internal/testfixtures"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

const wait102 = 5 * time.Second

// blockedMbz holds every release lookup until release is closed or the caller gives up.
type blockedMbz struct {
	mbz.MbzErrorCaller
	calls   atomic.Int32
	release chan struct{}
}

func (b *blockedMbz) GetRelease(ctx context.Context, id uuid.UUID) (*mbz.MusicBrainzRelease, error) {
	b.calls.Add(1)
	select {
	case <-b.release:
		return nil, errors.New("not found")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// store102 opens a catalog with two profiles and clears their playbacks.
func store102(t *testing.T) *sqlite.Sqlite {
	t.Helper()
	store, err := sqlite.NewInMemory()
	require.NoError(t, err)
	t.Cleanup(func() { store.Close(context.Background()) })
	testfixtures.Profile(t, store, 1, "alpha", "Alpha", 1)
	testfixtures.Profile(t, store, 2, "beta", "Beta", 1)
	clearPlaying := func() {
		memkv.Store.Delete(listening.NowPlayingKey(1))
		memkv.Store.Delete(listening.NowPlayingKey(2))
	}
	clearPlaying()
	t.Cleanup(clearPlaying)
	return store
}

func resolver102(t *testing.T, store PlaybackStore, caller mbz.MusicBrainzCaller) *PlaybackResolver {
	t.Helper()
	r := NewPlaybackResolver(store, caller)
	r.Start(context.Background())
	t.Cleanup(func() { <-r.Shutdown() })
	return r
}

// notice102 names an unknown release, so only MusicBrainz can tell which edition it is.
func notice102(profile int32, title string) PlaybackNotice {
	return PlaybackNotice{ProfileID: profile, Snapshot: ingest.Snapshot{
		Artist: "Fictional Artist", Title: title, Release: "Fictional Album",
		ReleaseMBID: "00000000-0000-0000-0000-000000000102", DurationMS: 200000,
	}}
}

func requireCatalog102(t *testing.T, store *sqlite.Sqlite, artists, releases, tracks int) {
	t.Helper()
	for table, want := range map[string]int{"artists": artists, "releases": releases, "tracks": tracks} {
		got, err := store.Count("SELECT count(*) FROM " + table)
		require.NoError(t, err)
		require.Equal(t, want, got, table)
	}
}

// TestPublishDoesNotWaitForExternalSources blocks MusicBrainz for two profiles on the same new track.
func TestPublishDoesNotWaitForExternalSources(t *testing.T) {
	fakeLookups(t, false, nil)
	store := store102(t)
	known, err := store.SaveArtist(context.Background(), db.SaveArtistOpts{Name: "Known Artist"})
	require.NoError(t, err)
	album, err := store.SaveAlbum(context.Background(), db.SaveAlbumOpts{Title: "Known Album", ArtistIDs: []int32{known.ID}})
	require.NoError(t, err)
	track, err := store.SaveTrack(context.Background(), db.SaveTrackOpts{Title: "Known Track", AlbumID: album.ID, ArtistIDs: []int32{known.ID}, Duration: 90})
	require.NoError(t, err)

	caller := &blockedMbz{release: make(chan struct{})}
	r := resolver102(t, store, caller)
	signal, release, ok := listening.Subscribe(1, "test-102")
	require.True(t, ok)
	defer release()
	for _, profile := range []int32{1, 2} {
		require.NoError(t, r.Publish(t.Context(), notice102(profile, "New Track")))
	}
	<-signal
	require.Eventually(t, func() bool { return caller.calls.Load() == 2 }, wait102, time.Millisecond)
	first := playback189(t, 1)
	require.Zero(t, first.TrackID)
	require.Equal(t, "New Track", first.UnlinkedTrack.Title)
	require.Equal(t, "Fictional Artist", first.UnlinkedTrack.Artists[0].Name)
	token, deadline := listening.State(1)

	// A known track is linked by the notice itself, while the lookups are still blocked.
	require.NoError(t, r.Publish(t.Context(), PlaybackNotice{ProfileID: 2, Snapshot: ingest.Snapshot{Artist: "Known Artist", Title: "Known Track", Release: "Known Album"}}))
	require.Equal(t, track.ID, playback189(t, 2).TrackID)
	require.NoError(t, r.Publish(t.Context(), notice102(2, "New Track")))
	require.Empty(t, signal)

	close(caller.release)
	require.Eventually(t, r.Idle, wait102, time.Millisecond)
	linked := playback189(t, 1)
	require.NotZero(t, linked.TrackID)
	require.Nil(t, linked.UnlinkedTrack)
	require.Equal(t, first.StartedAt, linked.StartedAt)
	require.Equal(t, linked.TrackID, playback189(t, 2).TrackID)
	newToken, newDeadline := listening.State(1)
	require.NotEqual(t, token, newToken)
	require.Equal(t, deadline, newDeadline)
	<-signal
	require.Empty(t, signal, "linking wakes the stream once")
	requireCatalog102(t, store, 2, 2, 2)
	listens, err := store.Count("SELECT count(*) FROM listens")
	require.NoError(t, err)
	require.Zero(t, listens)
}

// TestLocalResolutionNeitherAsksNorWrites leaves enrichment of a known track to the background.
func TestLocalResolutionNeitherAsksNorWrites(t *testing.T) {
	artistCalls, albumCalls := fakeLookups(t, false, nil)
	store := store102(t)
	ctx := t.Context()
	recording := uuid.New()
	artist, err := store.SaveArtist(ctx, db.SaveArtistOpts{Name: "Fictional Artist"})
	require.NoError(t, err)
	album, err := store.SaveAlbum(ctx, db.SaveAlbumOpts{Title: "Fictional Album", ArtistIDs: []int32{artist.ID}})
	require.NoError(t, err)
	track, err := store.SaveTrack(ctx, db.SaveTrackOpts{Title: "Track", AlbumID: album.ID, ArtistIDs: []int32{artist.ID}, RecordingMbzID: recording})
	require.NoError(t, err)
	caller := &mbz.MbzMockCaller{Tracks: map[uuid.UUID]*mbz.MusicBrainzTrack{recording: {Title: "Track", LengthMs: 180000}}}
	declared := uuid.New()
	caller.Artists = map[uuid.UUID]*mbz.MusicBrainzArtist{declared: {Name: "Fictional Artist"}}
	job, started, err := publishNowPlaying(ctx, store, PlaybackNotice{ProfileID: 1, Snapshot: ingest.Snapshot{
		Artist: "Fictional Artist", Title: "Track", Release: "Fictional Album", Recording: recording.String(), ArtistMBIDs: []string{declared.String()},
	}})
	require.NoError(t, err)
	require.True(t, started)
	before := playback189(t, 1)
	require.Equal(t, track.ID, before.TrackID)
	_, deadline := listening.State(1)
	require.Equal(t, before.StartedAt.Add(10*time.Minute), deadline)
	written, err := store.Count(`SELECT (SELECT count(*) FROM artists WHERE musicbrainz_id IS NOT NULL)
		+(SELECT count(*) FROM tracks WHERE duration>0)`)
	require.NoError(t, err)
	require.Zero(t, written)

	// The background fills the artist ID and the duration, which then sets the deadline.
	require.NoError(t, NewPlaybackResolver(store, caller).resolve(ctx, job))
	confirmed, err := store.Count("SELECT count(*) FROM artists WHERE musicbrainz_id=?", declared.String())
	require.NoError(t, err)
	require.Equal(t, 1, confirmed)
	after := playback189(t, 1)
	require.Equal(t, track.ID, after.TrackID)
	require.Equal(t, before.StartedAt, after.StartedAt)
	_, deadline = listening.State(1)
	require.Equal(t, before.StartedAt.Add(3*time.Minute), deadline)
	require.Zero(t, artistCalls.Load()+albumCalls.Load())
}

// TestRepeatedNoticeBeforeAndAfterLinking keeps one start and queues one resolution.
func TestRepeatedNoticeBeforeAndAfterLinking(t *testing.T) {
	fakeLookups(t, false, nil)
	store := store102(t)
	caller := &blockedMbz{release: make(chan struct{})}
	r := resolver102(t, store, caller)
	opts := notice102(1, "New Track")
	require.NoError(t, r.Publish(t.Context(), opts))
	first := playback189(t, 1)
	token, _ := listening.State(1)
	require.NoError(t, r.Publish(t.Context(), opts))
	same, _ := listening.State(1)
	require.Equal(t, token, same)
	require.Eventually(t, func() bool { return caller.calls.Load() == 1 }, wait102, time.Millisecond)
	close(caller.release)
	require.Eventually(t, r.Idle, wait102, time.Millisecond)
	require.EqualValues(t, 1, caller.calls.Load())
	token, deadline := listening.State(1)
	require.NotZero(t, playback189(t, 1).TrackID)

	// Found locally, and then with a release ID that would need MusicBrainz again.
	require.NoError(t, r.Publish(t.Context(), opts))
	require.NoError(t, store.Exec("UPDATE releases SET musicbrainz_id=NULL"))
	require.NoError(t, r.Publish(t.Context(), opts))
	same, sameDeadline := listening.State(1)
	require.Equal(t, token, same)
	require.Equal(t, deadline, sameDeadline)
	require.Equal(t, first.StartedAt, playback189(t, 1).StartedAt)

	// Without a catalog track, equal labels with another recording ID or position are another track.
	unlinked := &models.Track{Title: "Intro"}
	labels := listening.SubmittedIdentity{Title: "Intro", RecordingID: uuid.New(), Disc: 1, Position: 1}
	byRecording, byDisc := labels, labels
	byRecording.RecordingID, byDisc.Disc = uuid.New(), 2
	for _, other := range []listening.SubmittedIdentity{byRecording, byDisc} {
		require.True(t, listening.ClearNowPlaying(1, ""))
		_, outcome := setNowPlaying(1, unlinked, time.Time{}, time.Now(), listening.SubmittedMetadata{}, labels)
		require.Equal(t, playbackStarted, outcome)
		_, outcome = setNowPlaying(1, unlinked, time.Time{}, time.Now(), listening.SubmittedMetadata{}, other)
		require.Equal(t, playbackStarted, outcome)
	}
}

// TestRepeatLinksTrackThatReachedTheCatalog covers a failed lookup followed by the listen of the track.
func TestRepeatLinksTrackThatReachedTheCatalog(t *testing.T) {
	store := store102(t)
	r := NewPlaybackResolver(store, &mbz.MbzErrorCaller{})
	opts := notice102(1, "New Track")
	opts.Snapshot.ReleaseMBID = ""
	require.NoError(t, r.Publish(t.Context(), opts))
	first := playback189(t, 1)
	require.Zero(t, first.TrackID)
	admitListen102(t, store, "New Track")
	require.NoError(t, r.Publish(t.Context(), opts))
	require.NotZero(t, playback189(t, 1).TrackID)
	require.Equal(t, first.StartedAt, playback189(t, 1).StartedAt)
}

// TestLateResultChangesNothing releases a lookup after the playback it belongs to is over.
func TestLateResultChangesNothing(t *testing.T) {
	for name, end := range map[string]func(*testing.T, *sqlite.Sqlite, mbz.MusicBrainzCaller){
		"another track": func(t *testing.T, store *sqlite.Sqlite, caller mbz.MusicBrainzCaller) {
			// Published without the resolver, so its job does not cancel the late one.
			other := NewPlaybackResolver(store, caller)
			require.NoError(t, other.Publish(t.Context(), notice102(1, "Next Track")))
		},
		"stopped": func(t *testing.T, _ *sqlite.Sqlite, _ mbz.MusicBrainzCaller) {
			require.True(t, listening.ClearNowPlaying(1, ""))
		},
		"expired": func(t *testing.T, _ *sqlite.Sqlite, _ mbz.MusicBrainzCaller) {
			require.Eventually(t, func() bool { token, _ := listening.State(1); return token == "none" }, wait102, time.Millisecond)
		},
	} {
		t.Run(name, func(t *testing.T) {
			fakeLookups(t, false, nil)
			store := store102(t)
			caller := &blockedMbz{release: make(chan struct{})}
			r := resolver102(t, store, caller)
			opts := notice102(1, "Late Track")
			if name == "expired" {
				opts.Snapshot.DurationMS = 1000
			}
			require.NoError(t, r.Publish(t.Context(), opts))
			require.Eventually(t, func() bool { return caller.calls.Load() == 1 }, wait102, time.Millisecond)
			end(t, store, caller)
			token, deadline := listening.State(1)
			close(caller.release)
			require.Eventually(t, r.Idle, wait102, time.Millisecond)
			requireCatalog102(t, store, 1, 1, 1) // The late lookup did finish.
			same, sameDeadline := listening.State(1)
			require.Equal(t, token, same)
			require.Equal(t, deadline, sameDeadline)
			if name == "another track" {
				require.Equal(t, "Next Track", playback189(t, 1).UnlinkedTrack.Title)
			}
		})
	}
}

// TestSkippedTracksKeepOneJob cancels the running lookup and keeps only the newest waiting one.
func TestSkippedTracksKeepOneJob(t *testing.T) {
	fakeLookups(t, false, nil)
	store := store102(t)
	r := NewPlaybackResolver(store, &mbz.MbzErrorCaller{})
	r.started = true // Without workers, only the queue is observed.
	canceled := false
	r.running[1] = runningPlayback{0, func() { canceled = true }}
	for i := range 5 {
		require.NoError(t, r.Publish(t.Context(), notice102(1, fmt.Sprintf("Track %d", i))))
	}
	require.NoError(t, r.Publish(t.Context(), notice102(2, "Other")))
	require.True(t, canceled)
	require.Len(t, r.waiting, 2)
	require.Equal(t, "Track 4", r.waiting[0].notice.Snapshot.Title)
	job, ctx, ok := r.next(context.Background())
	require.True(t, ok)
	require.EqualValues(t, 2, job.notice.ProfileID, "a busy profile waits for its running job")
	_, limited := ctx.Deadline()
	require.True(t, limited)
	r.finish(2)
}

// TestRequestCancellationKeepsResolution ends the request before the lookup answers.
func TestRequestCancellationKeepsResolution(t *testing.T) {
	fakeLookups(t, false, nil)
	store := store102(t)
	caller := &blockedMbz{release: make(chan struct{})}
	r := resolver102(t, store, caller)
	ctx, cancel := context.WithCancel(context.Background())
	require.NoError(t, r.Publish(ctx, notice102(1, "New Track")))
	cancel()
	close(caller.release)
	require.Eventually(t, r.Idle, wait102, time.Millisecond)
	require.NotZero(t, playback189(t, 1).TrackID)
}

// TestShutdownEndsBlockedLookup joins the workers and leaves the labels in place.
func TestShutdownEndsBlockedLookup(t *testing.T) {
	fakeLookups(t, false, nil)
	store := store102(t)
	caller := &blockedMbz{release: make(chan struct{})}
	r := resolver102(t, store, caller)
	require.NoError(t, r.Publish(t.Context(), notice102(1, "New Track")))
	require.Eventually(t, func() bool { return caller.calls.Load() == 1 }, wait102, time.Millisecond)
	select {
	case <-r.Shutdown():
	case <-time.After(wait102):
		t.Fatal("blocked lookup held the shutdown")
	}
	require.Zero(t, playback189(t, 1).TrackID)
	require.NoError(t, r.Publish(t.Context(), notice102(2, "New Track")))
	require.True(t, r.Idle())
	require.EqualValues(t, 1, caller.calls.Load())
}

// goneTrack simulates a track merged or deleted while its resolution was finishing.
type goneTrack struct{ *sqlite.Sqlite }

func (s goneTrack) GetTrack(ctx context.Context, opts db.GetTrackOpts) (*models.Track, error) {
	if opts.AllowUnplayed {
		return nil, db.ErrNotFound
	}
	return s.Sqlite.GetTrack(ctx, opts)
}

func TestTrackRemovedDuringResolutionKeepsLabels(t *testing.T) {
	fakeLookups(t, false, nil)
	store := goneTrack{store102(t)}
	job, _, err := publishNowPlaying(t.Context(), store, notice102(1, "New Track"))
	require.NoError(t, err)
	err = NewPlaybackResolver(store, &mbz.MbzErrorCaller{}).resolve(t.Context(), job)
	require.ErrorIs(t, err, db.ErrNotFound)
	require.Zero(t, playback189(t, 1).TrackID)
}

func admitListen102(t *testing.T, store *sqlite.Sqlite, title string) {
	t.Helper()
	_, err := store.AdmitOccurrence(t.Context(), ingest.Batch{
		ProfileID: 1, Source: ingest.ShadowSourceListenBrainz, Operation: "single", ReceivedAt: time.Now(),
		Items: []ingest.Item{{ListenedAt: time.Unix(1700000000, 0), Snapshot: ingest.Snapshot{Artist: "Fictional Artist", Title: title, Release: "Fictional Album"}}},
	})
	require.NoError(t, err)
	found, err := store.ResolveNextIngest(t.Context(), nil)
	require.NoError(t, err)
	require.True(t, found)
}

// TestListenIngestedDuringLookupCreatesNoDuplicate admits the listen while an image source is blocked,
// before the artist exists and between the artist and the album.
func TestListenIngestedDuringLookupCreatesNoDuplicate(t *testing.T) {
	for _, stage := range []string{"artist", "album"} {
		t.Run(stage, func(t *testing.T) {
			fakeLookups(t, false, nil)
			store := store102(t)
			entered, release := make(chan struct{}, 8), make(chan struct{})
			block := func(at string) (string, error) {
				if at == stage {
					entered <- struct{}{}
					<-release
				}
				return "", nil
			}
			lookupArtistImage = func(context.Context, images.ArtistImageOpts) (string, error) { return block("artist") }
			lookupAlbumImage = func(context.Context, images.AlbumImageOpts) (string, error) { return block("album") }
			r := resolver102(t, store, &mbz.MbzErrorCaller{})
			opts := notice102(1, "New Track")
			opts.Snapshot.ReleaseMBID = ""
			require.NoError(t, r.Publish(t.Context(), opts))
			<-entered
			admitListen102(t, store, "New Track")
			close(release)
			require.Eventually(t, r.Idle, wait102, time.Millisecond)
			requireCatalog102(t, store, 1, 1, 1)
			var heard int32
			require.NoError(t, store.QueryRow("SELECT track_id FROM listens").Scan(&heard))
			require.Equal(t, heard, playback189(t, 1).TrackID)
		})
	}
}

// TestLinkedDuration fixes the deadline when the duration is only known after linking.
func TestLinkedDuration(t *testing.T) {
	for _, tc := range []struct {
		name            string
		meta            string
		catalog         int32
		elapsed, expiry time.Duration // An expiry of zero means the playback has ended.
	}{
		{"still unknown", "", 0, time.Minute, 10 * time.Minute},
		{"shorter", "", 180, time.Minute, 3 * time.Minute},
		{"longer", "", 1200, time.Minute, 20 * time.Minute},
		{"already over", "", 180, 4 * time.Minute, 0},
		{"submitted wins", `{"additional_info":{"duration":600}}`, 180, 4 * time.Minute, 10 * time.Minute},
		{"expired before", "", 1200, 10 * time.Minute, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const profile = 10201
				t.Cleanup(func() { memkv.Store.Delete(listening.NowPlayingKey(profile)) })
				start := time.Now()
				version, _ := setNowPlaying(profile, &models.Track{Title: "New"}, time.Time{}, start,
					listening.SubmittedMetadata{TrackMeta: []byte(tc.meta)}, listening.SubmittedIdentity{Title: "New"})
				time.Sleep(tc.elapsed)
				linkRepeatedPlayback(profile, version, &models.Track{ID: 7, Duration: tc.catalog})
				token, expiresAt := listening.State(profile)
				if tc.expiry == 0 {
					require.Equal(t, "none", token)
					return
				}
				require.Equal(t, start.Add(tc.expiry), expiresAt)
				entry := playback189(t, profile)
				require.EqualValues(t, 7, entry.TrackID)
				require.Equal(t, start, entry.StartedAt)
			})
		})
	}
}

// TestRepeatAfterDurationBecomesKnown repeats a notice 4 minutes into a playback published without a
// duration, after the catalog learned that the track has 3 or 20 minutes.
func TestRepeatAfterDurationBecomesKnown(t *testing.T) {
	for _, tc := range []struct {
		name     string
		linked   bool
		duration int32
		restarts bool
	}{
		{"linked keeps its deadline", true, 180, false},
		{"unlinked and over starts again", false, 180, true},
		{"unlinked and live is linked", false, 1200, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := store102(t)
			ctx := t.Context()
			opts := PlaybackNotice{
				ProfileID: 1, Snapshot: ingest.Snapshot{Artist: "Fictional Artist", Title: "Track", Release: "Fictional Album"},
				ReceivedAt: time.Now().Add(-4 * time.Minute),
			}
			saveTrack := func() {
				artist, err := store.SaveArtist(ctx, db.SaveArtistOpts{Name: "Fictional Artist"})
				require.NoError(t, err)
				album, err := store.SaveAlbum(ctx, db.SaveAlbumOpts{Title: "Fictional Album", ArtistIDs: []int32{artist.ID}})
				require.NoError(t, err)
				_, err = store.SaveTrack(ctx, db.SaveTrackOpts{Title: "Track", AlbumID: album.ID, ArtistIDs: []int32{artist.ID}})
				require.NoError(t, err)
			}
			if tc.linked {
				saveTrack()
			}
			_, _, err := publishNowPlaying(ctx, store, opts)
			require.NoError(t, err)
			token, deadline := listening.State(1)
			first := playback189(t, 1)
			require.Equal(t, tc.linked, first.TrackID != 0)
			if !tc.linked {
				saveTrack()
			}
			require.NoError(t, store.Exec("UPDATE tracks SET duration=?", tc.duration))

			opts.ReceivedAt = time.Now()
			_, started, err := publishNowPlaying(ctx, store, opts)
			require.NoError(t, err)
			require.Equal(t, tc.restarts, started)
			entry := playback189(t, 1)
			require.NotZero(t, entry.TrackID)
			same, sameDeadline := listening.State(1)
			switch {
			case tc.linked:
				require.Equal(t, token, same)
				require.Equal(t, deadline, sameDeadline)
			case tc.restarts:
				require.Equal(t, opts.ReceivedAt, entry.StartedAt)
			default:
				require.Equal(t, first.StartedAt, entry.StartedAt)
				require.Equal(t, first.StartedAt.Add(20*time.Minute), sameDeadline)
			}
		})
	}
}

// TestOlderNoticeArrivingLateIsIgnored ends the local reads of two notices out of order.
func TestOlderNoticeArrivingLateIsIgnored(t *testing.T) {
	store := store102(t)
	r := NewPlaybackResolver(store, &mbz.MbzErrorCaller{})
	r.started = true // Without workers, only the queue is observed.
	newer := notice102(1, "Newer")
	newer.ReceivedAt = time.Now()
	older := notice102(1, "Older")
	older.ReceivedAt = newer.ReceivedAt.Add(-time.Second)
	require.NoError(t, r.Publish(t.Context(), newer))
	token, _ := listening.State(1)
	require.NoError(t, r.Publish(t.Context(), older))
	same, _ := listening.State(1)
	require.Equal(t, token, same)
	require.Len(t, r.waiting, 1)
	require.Equal(t, "Newer", r.waiting[0].notice.Snapshot.Title)
}
