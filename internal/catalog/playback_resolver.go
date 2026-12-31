package catalog

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/memkv"
)

const (
	playbackWorkers = 4
	// playbackTimeout covers a MusicBrainz lookup and an image search for each new entry.
	playbackTimeout = 2 * time.Minute
	// playbackAttempts bounds the restarts after another writer created the same entry first.
	playbackAttempts = 5
)

// playbackJob is the catalog resolution of one published playback.
type playbackJob struct {
	ctx     context.Context // Values of the submission, without its cancellation.
	opts    SubmitListenOpts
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
// No lock is held during external requests: the database repeats the lookup when it creates an entry.
type PlaybackResolver struct {
	store listenCatalogStore

	mu      sync.Mutex
	ready   *sync.Cond // Signals a new job, a free profile or the end.
	started bool
	stopped bool
	cancel  context.CancelFunc
	waiting []playbackJob // At most one per profile, oldest first.
	running map[int32]runningPlayback
	wg      sync.WaitGroup
}

// NewPlaybackResolver returns a resolver that publishes notices but resolves nothing until Start.
func NewPlaybackResolver(store listenCatalogStore) *PlaybackResolver {
	r := &PlaybackResolver{store: store, running: map[int32]runningPlayback{}}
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
				r.finish(job.opts.ProfileID)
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
func (r *PlaybackResolver) Publish(ctx context.Context, opts SubmitListenOpts) error {
	version, started, err := publishNowPlaying(ctx, r.store, opts)
	if err != nil || !started {
		return err // A repeat belongs to the resolution already queued for its playback.
	}
	r.submit(playbackJob{ctx: context.WithoutCancel(ctx), opts: opts, version: version})
	return nil
}

// submit replaces the waiting job of the profile and cancels the running one, whose playback is over.
func (r *PlaybackResolver) submit(job playbackJob) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.started || r.stopped {
		return
	}
	if current, ok := r.running[job.opts.ProfileID]; ok && current.version < job.version {
		current.cancel()
	}
	same := func(other playbackJob) bool { return other.opts.ProfileID == job.opts.ProfileID }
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
			_, busy := r.running[job.opts.ProfileID]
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
		r.running[job.opts.ProfileID] = runningPlayback{job.version, func() { release(); cancel() }}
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

// resolve runs the full association and links the playback if it is still the live one. On any
// failure the playback keeps what it shows until it expires.
func (r *PlaybackResolver) resolve(ctx context.Context, job playbackJob) error {
	profile := job.opts.ProfileID
	if _, version, ok := memkv.Store.GetVersioned(listening.NowPlayingKey(profile)); !ok || version != job.version {
		return nil // Already replaced, stopped or expired.
	}
	ctx = db.WithoutProfile(ctx)
	association, err := resolveListenAssociation(ctx, r.store, job.opts)
	for attempt := 1; attempt < playbackAttempts && errors.Is(err, db.ErrCatalogChanged); attempt++ {
		association, err = resolveListenAssociation(ctx, r.store, job.opts)
	}
	if err != nil {
		return err
	}
	// Read the stored track: its duration may be new, and an administrator may have merged or deleted it.
	track, err := r.store.GetTrack(ctx, db.GetTrackOpts{ID: association.track.ID, AllowUnplayed: true})
	if err != nil {
		return fmt.Errorf("read the resolved track: %w", err)
	}
	linkNowPlaying(profile, job.version, track)
	return nil
}

// logPlaybackResult reports only unexpected failures.
func logPlaybackResult(ctx context.Context, err error) {
	// A canceled resolution was superseded by another track or by the shutdown.
	if err == nil || errors.Is(ctx.Err(), context.Canceled) {
		return
	}
	l := logger.FromContext(ctx)
	if uncertainIdentity(err) {
		l.Debug().Err(err).Msg("PlaybackResolver: Track identity is uncertain; keeping the submitted labels")
		return
	}
	l.Warn().Err(err).Msg("PlaybackResolver: Track not resolved; the playback stays as published")
}
