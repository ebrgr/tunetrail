package catalog

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/images"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

const (
	release152   = "c0000000-0000-4000-8000-000000000152"
	recording152 = "e0000000-0000-4000-8000-000000000152"
)

func admit152(t *testing.T, store *sqlite.Sqlite, snapshot ingest.Snapshot) {
	t.Helper()
	_, err := store.AdmitOccurrence(t.Context(), ingest.Batch{
		ProfileID: 1, Source: ingest.ShadowSourceListenBrainz, Operation: "single", ReceivedAt: time.Now(),
		Items: []ingest.Item{{ListenedAt: time.Unix(1700000000, 0), Snapshot: snapshot}},
	})
	require.NoError(t, err)
}

// TestListenAndNoticesAtOnce152 sends a listen and the notices of two profiles for one new track together.
func TestListenAndNoticesAtOnce152(t *testing.T) {
	for _, album := range []string{"Fictional Album", ""} {
		t.Run("album="+album, func(t *testing.T) {
			fakeLookups(t, false, nil)
			for round := range 12 {
				store := store102(t)
				r := resolver102(t, store, &mbz.MbzErrorCaller{})
				snapshot := ingest.Snapshot{Artist: "Fictional Artist", Title: fmt.Sprintf("Track %d", round), Release: album}
				var wg sync.WaitGroup
				start := make(chan struct{})
				errs := make(chan error, 3)
				for _, profile := range []int32{1, 2} {
					wg.Go(func() {
						<-start
						errs <- r.Publish(context.Background(), PlaybackNotice{ProfileID: profile, Snapshot: snapshot})
					})
				}
				admit152(t, store, snapshot)
				wg.Go(func() {
					<-start
					_, err := store.ResolveNextIngest(context.Background(), &mbz.MbzErrorCaller{})
					errs <- err
				})
				close(start)
				wg.Wait()
				close(errs)
				for err := range errs {
					require.NoError(t, err)
				}
				require.Eventually(t, r.Idle, wait102, time.Millisecond)
				for _, table := range []string{"occurrences", "recordings", "artists"} {
					n, err := store.Count("SELECT count(*) FROM " + table)
					require.NoError(t, err)
					require.Equal(t, 1, n, table)
				}
				var heard int32
				require.NoError(t, store.QueryRow("SELECT track_id FROM listens").Scan(&heard))
				require.Equal(t, heard, playback189(t, 1).TrackID)
				require.Equal(t, heard, playback189(t, 2).TrackID)
			}
		})
	}
}

// TestListenDuringMusicBrainzLookup152 processes the listen while the notice still waits for MusicBrainz.
// The listen would fail on a busy database if the lookup held a transaction.
func TestListenDuringMusicBrainzLookup152(t *testing.T) {
	fakeLookups(t, false, nil)
	store := store102(t)
	caller := &blockedMbz{release: make(chan struct{})}
	r := resolver102(t, store, caller)
	notice := notice102(1, "New Track")
	require.NoError(t, r.Publish(t.Context(), notice))
	require.Eventually(t, func() bool { return caller.calls.Load() == 1 }, wait102, time.Millisecond)
	admit152(t, store, notice.Snapshot)
	started := time.Now()
	_, err := store.ResolveNextIngest(t.Context(), &mbz.MbzErrorCaller{})
	require.NoError(t, err)
	require.Less(t, time.Since(started), 2*time.Second)
	var heard int32
	require.NoError(t, store.QueryRow("SELECT track_id FROM listens").Scan(&heard))
	close(caller.release)
	require.Eventually(t, r.Idle, wait102, time.Millisecond)
	requireCatalog102(t, store, 1, 1, 1)
	require.Equal(t, heard, playback189(t, 1).TrackID)
}

// TestContradictedPlaybackStaysUnlinked152 starts linked from local reads, until MusicBrainz says that the
// declared recording is not on the declared release. Repeats must not link it again; the next track works.
func TestContradictedPlaybackStaysUnlinked152(t *testing.T) {
	fakeLookups(t, false, nil)
	store := store102(t)
	ctx := t.Context()
	artist, err := store.SaveArtist(ctx, db.SaveArtistOpts{Name: "Fictional Artist"})
	require.NoError(t, err)
	album, err := store.SaveAlbum(ctx, db.SaveAlbumOpts{Title: "Fictional Album", ArtistIDs: []int32{artist.ID}, MusicBrainzID: uuid.MustParse(release152)})
	require.NoError(t, err)
	for _, title := range []string{"Song", "Next"} {
		_, err = store.SaveTrack(ctx, db.SaveTrackOpts{Title: title, AlbumID: album.ID, ArtistIDs: []int32{artist.ID}})
		require.NoError(t, err)
	}
	onRelease := mbz.MusicBrainzReleaseTrack{ID: uuid.NewString(), Title: "Song", Position: 1}
	onRelease.Recording.ID = uuid.NewString()
	caller := &mbz.MbzMockCaller{
		Releases: map[uuid.UUID]*mbz.MusicBrainzRelease{uuid.MustParse(release152): {ID: release152, Title: "Fictional Album",
			Media: []mbz.MusicBrainzMedium{{Position: 1, Tracks: []mbz.MusicBrainzReleaseTrack{onRelease}}}}},
		Tracks: map[uuid.UUID]*mbz.MusicBrainzTrack{uuid.MustParse(recording152): {ID: recording152, Title: "Song"}},
	}
	r := resolver102(t, store, caller)
	notice := notice102(1, "Song")
	notice.Snapshot.ReleaseMBID, notice.Snapshot.Recording = release152, recording152
	job, _, err := publishNowPlaying(ctx, store, notice)
	require.NoError(t, err)
	first := playback189(t, 1)
	require.NotZero(t, first.TrackID, "the local rules alone link it")
	require.ErrorIs(t, r.resolve(ctx, job), db.ErrUncertainPlayback)
	unlinked := playback189(t, 1)
	require.Zero(t, unlinked.TrackID)
	require.Equal(t, "Song", unlinked.UnlinkedTrack.Title)
	require.Equal(t, "Fictional Artist", unlinked.UnlinkedTrack.Artists[0].Name)
	require.Equal(t, first.StartedAt, unlinked.StartedAt)

	token, _ := listening.State(1)
	require.NoError(t, r.Publish(ctx, notice))
	require.Eventually(t, r.Idle, wait102, time.Millisecond)
	same, _ := listening.State(1)
	require.Equal(t, token, same)
	require.Zero(t, playback189(t, 1).TrackID)
	requireCatalog102(t, store, 1, 1, 2)

	notice.Snapshot.Title, notice.Snapshot.Recording = "Next", ""
	require.NoError(t, r.Publish(ctx, notice))
	require.Eventually(t, r.Idle, wait102, time.Millisecond)
	require.NotZero(t, playback189(t, 1).TrackID)
}

// TestNewTrackCoverIsCachedBeforeLink152 checks, when the playback gets its link, that the cover of the new
// album is stored and its file is already there.
func TestNewTrackCoverIsCachedBeforeLink152(t *testing.T) {
	fakeLookups(t, false, nil)
	store := store102(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(png037(t)) }))
	defer server.Close()
	cover := make(chan struct{})
	lookupAlbumImage = func(context.Context, images.AlbumImageOpts) (string, error) { <-cover; return server.URL, nil }
	r := resolver102(t, store, &mbz.MbzErrorCaller{})
	notice := notice102(1, "New Track")
	notice.Snapshot.ReleaseMBID = ""
	require.NoError(t, r.Publish(t.Context(), notice))
	signal, release, ok := listening.Subscribe(1, "test-152")
	require.True(t, ok)
	defer release()
	require.Zero(t, playback189(t, 1).TrackID)
	close(cover)
	select {
	case <-signal:
	case <-time.After(wait102):
		t.Fatal("the playback was not linked")
	}
	linked := playback189(t, 1)
	track, err := store.GetTrack(t.Context(), db.GetTrackOpts{ID: linked.TrackID, AllowUnplayed: true})
	require.NoError(t, err)
	record, err := store.ImageRecord(t.Context(), "album", track.AlbumID)
	require.NoError(t, err)
	id, err := uuid.Parse(record.Image)
	require.NoError(t, err)
	t.Cleanup(func() { _ = imagecache.DeleteImage(id) })
	_, err = os.Stat(imagecache.BuildImagePath(id, imagecache.ImageSizeSource))
	require.NoError(t, err)
	require.Eventually(t, r.Idle, wait102, time.Millisecond)
}

// TestUnplayedEntriesStay152 deletes the only listen and prunes covers: the track of a notice, which has no
// listen yet, stays and receives its own listen later.
func TestUnplayedEntriesStay152(t *testing.T) {
	fakeLookups(t, false, nil)
	store := store102(t)
	r := resolver102(t, store, &mbz.MbzErrorCaller{})
	notice := notice102(1, "Unplayed")
	notice.Snapshot.ReleaseMBID = ""
	require.NoError(t, r.Publish(t.Context(), notice))
	require.Eventually(t, r.Idle, wait102, time.Millisecond)
	shown := playback189(t, 1).TrackID
	require.NotZero(t, shown)

	admitListen102(t, store, "Heard")
	var other int32
	require.NoError(t, store.QueryRow("SELECT track_id FROM listens").Scan(&other))
	require.NoError(t, store.DeleteListen(db.WithProfile(t.Context(), 1), other, time.Unix(1700000000, 0)))
	require.NoError(t, PruneOrphanedImages(t.Context(), store))
	state, err := listening.ReadNowPlaying(db.WithProfile(t.Context(), 1), store)
	require.NoError(t, err)
	require.True(t, state.CurrentlyPlaying)
	require.Equal(t, shown, state.Track.ID)

	admitListen102(t, store, "Unplayed")
	var heard int32
	require.NoError(t, store.QueryRow("SELECT track_id FROM listens").Scan(&heard))
	require.Equal(t, shown, heard)
}
