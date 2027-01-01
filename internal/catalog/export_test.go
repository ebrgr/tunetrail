package catalog

import (
	"context"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/google/uuid"
)

// TestCache is the image cache shared by the tests of this package. TestMain creates it (#158).
var TestCache *imagecache.Cache

// noticeOf turns the fixture options into the notice that the endpoint would build from them.
func noticeOf(opts SubmitListenOpts) PlaybackNotice {
	text := func(id uuid.UUID) string {
		if id == uuid.Nil {
			return ""
		}
		return id.String()
	}
	snapshot := ingest.Snapshot{
		Artist: opts.Artist, ArtistNames: opts.ArtistNames, Title: opts.TrackTitle, Release: opts.ReleaseTitle, Client: opts.Client,
		Recording: text(opts.RecordingMbzID), ReleaseMBID: text(opts.ReleaseMbzID), ReleaseGroupMBID: text(opts.ReleaseGroupMbzID),
		DurationMS: int64(opts.Duration) * 1000,
	}
	for _, id := range opts.ArtistMbzIDs {
		snapshot.ArtistMBIDs = append(snapshot.ArtistMBIDs, text(id))
	}
	for _, credit := range opts.ArtistMbidMappings {
		snapshot.ArtistMbidMappings = append(snapshot.ArtistMbidMappings, ingest.ArtistMapping{Name: credit.Artist, MBID: credit.Mbid.String()})
	}
	return PlaybackNotice{ProfileID: opts.ProfileID, Snapshot: snapshot, Time: opts.Time}
}

// PublishAndResolve publishes a notice and runs its background resolution in the caller, so the
// catalog tests can check the final entries. It returns the background error.
func PublishAndResolve(ctx context.Context, store PlaybackStore, opts SubmitListenOpts, adjust ...func(*PlaybackNotice)) error {
	notice := noticeOf(opts)
	for _, change := range adjust {
		change(&notice)
	}
	job, started, err := publishNowPlaying(ctx, store, notice)
	if err != nil || !started {
		return err
	}
	return NewPlaybackResolver(store, opts.MbzCaller, nil, TestCache).resolve(ctx, job)
}
