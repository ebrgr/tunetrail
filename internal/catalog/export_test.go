package catalog

import "context"

// PublishAndResolve publishes a notice and runs its background resolution in the caller, so the
// association tests can check the final catalog. It returns the background error.
func PublishAndResolve(ctx context.Context, store listenCatalogStore, opts SubmitListenOpts) error {
	version, started, err := publishNowPlaying(ctx, store, opts)
	if err != nil || !started {
		return err
	}
	return NewPlaybackResolver(store).resolve(ctx, playbackJob{opts: opts, version: version})
}
