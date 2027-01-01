package catalog

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/images"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/google/uuid"
)

const (
	playbackWorkers = 4
	// playbackTimeout covers the MusicBrainz lookups and an image search for each new entry.
	playbackTimeout = 2 * time.Minute
)

// playbackJob is the catalog resolution of one published playback.
type playbackJob struct {
	ctx     context.Context // Values of the submission, without its cancellation.
	notice  PlaybackNotice
	version uint64 // Playback that may receive the result.
}

// runningPlayback lets a newer playback of the profile cancel the resolution in progress.
type runningPlayback struct {
	version uint64
	cancel  context.CancelFunc
}

// PlaybackResolver publishes playing-now notices at once and resolves their tracks afterwards,
// creating catalog entries and asking MusicBrainz and the image sources (#102). Each profile has at
// most one resolution running and one waiting, so a slow source for one does not hold the others.
// No lock is held during external requests: the store identifies the track again when it creates it (#152).
type PlaybackResolver struct {
	store   PlaybackStore
	mbzc    mbz.MusicBrainzCaller
	sources *images.Registry
	cache   *imagecache.Cache // Where the cover of a new album is kept (#158).

	mu      sync.Mutex
	ready   *sync.Cond // Signals a new job, a free profile or the end.
	started bool
	stopped bool
	cancel  context.CancelFunc
	waiting []playbackJob // At most one per profile, oldest first.
	running map[int32]runningPlayback
	wg      sync.WaitGroup
}

// NewPlaybackResolver returns a resolver that publishes notices but resolves nothing until Start. New albums
// and artists get their images from sources (#109), and the cover files are kept in cache (#158).
func NewPlaybackResolver(store PlaybackStore, mbzc mbz.MusicBrainzCaller, sources *images.Registry, cache *imagecache.Cache) *PlaybackResolver {
	r := &PlaybackResolver{store: store, mbzc: mbzc, sources: sources, cache: cache, running: map[int32]runningPlayback{}}
	r.ready = sync.NewCond(&r.mu)
	return r
}

// Start launches the workers; the context ends them.
func (r *PlaybackResolver) Start(ctx context.Context) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.started || r.stopped {
		return
	}
	r.started = true
	ctx, r.cancel = context.WithCancel(ctx)
	// Workers wait on the condition, so the end of the context has to wake them.
	context.AfterFunc(ctx, r.stop)
	for range playbackWorkers {
		r.wg.Go(func() {
			for {
				job, jobCtx, ok := r.next(ctx)
				if !ok {
					return
				}
				logPlaybackResult(jobCtx, r.resolve(jobCtx, job))
				r.finish(job.notice.ProfileID)
			}
		})
	}
}

// stop drops the waiting jobs and wakes the workers so they can leave.
func (r *PlaybackResolver) stop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stopped = true
	r.waiting = nil
	r.ready.Broadcast()
}

// Shutdown cancels the resolutions and returns a channel closed once the workers are gone.
func (r *PlaybackResolver) Shutdown() <-chan struct{} {
	r.stop()
	r.mu.Lock()
	if r.cancel != nil {
		r.cancel()
	}
	r.mu.Unlock()
	done := make(chan struct{})
	go func() { r.wg.Wait(); close(done) }()
	return done
}

// Idle reports that no resolution is waiting or running. Only used for testing.
func (r *PlaybackResolver) Idle() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.waiting) == 0 && len(r.running) == 0
}

// Publish shows the playback from local reads and queues the rest of its resolution. It never
// waits for an external source or for another profile.
func (r *PlaybackResolver) Publish(ctx context.Context, notice PlaybackNotice) error {
	job, started, err := publishNowPlaying(ctx, r.store, notice)
	if err != nil || !started {
		return err // A repeat belongs to the resolution already queued for its playback.
	}
	job.ctx = context.WithoutCancel(ctx)
	r.submit(job)
	return nil
}

// submit replaces the waiting job of the profile and cancels the running one, whose playback is over.
func (r *PlaybackResolver) submit(job playbackJob) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.started || r.stopped {
		return
	}
	if current, ok := r.running[job.notice.ProfileID]; ok && current.version < job.version {
		current.cancel()
	}
	same := func(other playbackJob) bool { return other.notice.ProfileID == job.notice.ProfileID }
	if i := slices.IndexFunc(r.waiting, same); i < 0 {
		r.waiting = append(r.waiting, job)
	} else if r.waiting[i].version < job.version {
		// Concurrent notices of one profile can arrive here out of order.
		r.waiting[i] = job
	}
	r.ready.Signal()
}

// next waits for a job of a profile without a running one and registers it.
func (r *PlaybackResolver) next(ctx context.Context) (playbackJob, context.Context, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for !r.stopped {
		i := slices.IndexFunc(r.waiting, func(job playbackJob) bool {
			_, busy := r.running[job.notice.ProfileID]
			return !busy
		})
		if i < 0 {
			r.ready.Wait()
			continue
		}
		job := r.waiting[i]
		r.waiting = slices.Delete(r.waiting, i, i+1)
		jobCtx, cancel := context.WithTimeout(job.ctx, playbackTimeout)
		release := context.AfterFunc(ctx, cancel)
		r.running[job.notice.ProfileID] = runningPlayback{job.version, func() { release(); cancel() }}
		return job, jobCtx, true
	}
	return playbackJob{}, nil, false
}

// finish frees the profile, which may have a newer job waiting.
func (r *PlaybackResolver) finish(profile int32) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.running[profile].cancel()
	delete(r.running, profile)
	r.ready.Signal()
}

// resolve identifies or creates the track by the history rules and links the playback if it is still the
// live one, with the cover of a new album. Photos and artist IDs come after, because they do not change what
// the playback links to. On a failure the playback keeps what it shows until it expires (#152).
func (r *PlaybackResolver) resolve(ctx context.Context, job playbackJob) error {
	notice := job.notice
	if entry, _, _, ok := livePlayback(notice.ProfileID); !ok || !entry.ReceivedAt.Equal(notice.ReceivedAt) || entry.Submitted != submittedIdentity(notice.Snapshot) {
		return nil // Already replaced, stopped or expired.
	}
	ctx = db.WithoutProfile(ctx)
	resolved, err := r.store.ResolvePlayback(ctx, notice.ProfileID, notice.Snapshot, r.mbzc)
	if errors.Is(err, db.ErrUncertainPlayback) {
		linkNowPlaying(notice, unlinkedPlaybackTrack(notice.Snapshot), false)
	}
	if err != nil {
		return err
	}
	newCover := resolved.NewAlbum != 0 && r.completeAlbum(ctx, resolved, notice.Snapshot)
	// An administrator may have merged or deleted the track since.
	track, err := r.store.GetTrack(ctx, db.GetTrackOpts{ID: resolved.TrackID, AllowUnplayed: true})
	if err != nil {
		return fmt.Errorf("read the resolved track: %w", err)
	}
	r.completeDuration(ctx, track, notice.Snapshot)
	linkNowPlaying(notice, track, newCover)
	r.completeArtists(ctx, resolved)
	return nil
}

// completeAlbum finds the cover of a new album and keeps its file, which the live page reads for its colors.
// A confirmed release also gets the other titles of its group. It reports whether a cover was stored.
func (r *PlaybackResolver) completeAlbum(ctx context.Context, resolved db.PlaybackResolution, snapshot ingest.Snapshot) bool {
	l := logger.FromContext(ctx)
	album, err := r.store.GetAlbum(ctx, db.GetAlbumOpts{ID: resolved.NewAlbum})
	if err != nil {
		l.Warn().Err(err).Msg("PlaybackResolver: New album not read; its cover stays pending")
		return false
	}
	if group, err := uuid.Parse(snapshot.ReleaseGroupMBID); err == nil && group != uuid.Nil && resolved.ReleaseConfirmed {
		// A group that does not know the album is not evidence about it.
		if titles, err := r.mbzc.GetReleaseTitles(ctx, group); err != nil {
			l.Debug().Err(err).Msg("PlaybackResolver: Release group not read")
		} else if slices.Contains(titles, album.Title) {
			if err := r.store.SaveAlbumAliases(ctx, album.ID, titles, "MusicBrainz"); err != nil {
				l.Warn().Err(err).Msg("PlaybackResolver: Album titles not saved")
			}
		}
	}
	if !fetchAlbumImage(ctx, r.store, r.sources, album, nil) {
		return false
	}
	record, err := r.store.ImageRecord(ctx, "album", album.ID)
	if err != nil {
		l.Warn().Err(err).Msg("PlaybackResolver: Cover record not read")
		return false
	}
	if id, err := uuid.Parse(record.Image); err == nil && record.Source != "" {
		if err := r.cache.DownloadRecordedImage(ctx, id, record.Source); err != nil {
			l.Warn().Err(err).Msg("PlaybackResolver: Cover not cached; the source remains available for retry")
		}
	}
	return true
}

// completeDuration fills a missing catalog duration with the submitted one, else with the length of the
// recording that the catalog holds. A track without an album has no place to store it.
func (r *PlaybackResolver) completeDuration(ctx context.Context, track *models.Track, snapshot ingest.Snapshot) {
	if track.Duration != 0 || track.AlbumID == 0 {
		return
	}
	l := logger.FromContext(ctx)
	duration := unlinkedPlaybackTrack(snapshot).Duration
	if duration <= 0 && track.MbzID != nil && *track.MbzID != uuid.Nil {
		recording, err := r.mbzc.GetTrack(ctx, *track.MbzID)
		if err != nil {
			l.Debug().Err(err).Msg("PlaybackResolver: Recording length not read")
			return
		}
		duration = recording.DurationSeconds() // An unusable length is 0 (#91).
	}
	if duration <= 0 {
		return
	}
	if err := r.store.UpdateTrack(ctx, db.UpdateTrackOpts{ID: track.ID, Duration: duration}); err != nil {
		l.Warn().Err(err).Msg("PlaybackResolver: Duration not saved")
		return
	}
	track.Duration = duration
}

// completeArtists stores the declared MusicBrainz IDs that MusicBrainz confirms by name, and then searches
// the photo of each new artist, by that ID first (#104).
func (r *PlaybackResolver) completeArtists(ctx context.Context, resolved db.PlaybackResolution) {
	l := logger.FromContext(ctx)
	for _, artist := range resolved.UnconfirmedArtists {
		names, err := r.mbzc.GetArtistPrimaryAliases(ctx, artist.MusicBrainzID)
		if err != nil || !slices.ContainsFunc(names, func(name string) bool { return strings.EqualFold(name, artist.Name) }) {
			l.Debug().AnErr("error", err).Msg("PlaybackResolver: Artist ID not confirmed")
			continue
		}
		if _, err := r.store.ConfirmArtist(ctx, artist.ID, artist.MusicBrainzID, names); err != nil {
			l.Warn().Err(err).Msg("PlaybackResolver: Artist ID not saved")
		}
	}
	for _, id := range resolved.NewArtists {
		if ctx.Err() != nil {
			return
		}
		artist, err := r.store.GetArtist(ctx, db.GetArtistOpts{ID: id})
		if err != nil {
			l.Warn().Err(err).Msg("PlaybackResolver: New artist not read; the photo stays pending")
			continue
		}
		fetchArtistImage(ctx, r.store, r.sources, artist, nil)
	}
}

// logPlaybackResult reports only unexpected failures.
func logPlaybackResult(ctx context.Context, err error) {
	// A canceled resolution was superseded by another track or by the shutdown.
	if err == nil || errors.Is(ctx.Err(), context.Canceled) {
		return
	}
	l := logger.FromContext(ctx)
	if errors.Is(err, db.ErrUncertainPlayback) {
		l.Debug().Err(err).Msg("PlaybackResolver: Track identity is uncertain; keeping the submitted labels")
		return
	}
	l.Warn().Err(err).Msg("PlaybackResolver: Track not resolved; the playback stays as published")
}
