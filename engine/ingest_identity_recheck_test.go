package engine

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/stretchr/testify/require"
)

// TestPendingIdentityRecoveryWakes covers a production worker waking after a committed catalog edit.
func TestPendingIdentityRecoveryWakes(t *testing.T) {
	a := newProfileTestApp(t)
	ctx, cancel := context.WithCancel(t.Context())
	done := startPendingIdentityRecovery(ctx, a.store, nil, time.Millisecond)
	t.Cleanup(func() {
		cancel()
		<-done
	})
	submitAlbumIdentity(t, a, "single", "First Album", "Song", 1700000000, "Host")
	submitAlbumIdentity(t, a, "single", "Second Album", "Song", 1700000300, "Host")
	require.NoError(t, a.store.Exec(`UPDATE release_aliases SET alias='Album' WHERE alias IN ('First Album','Second Album')`))
	submitAlbumIdentity(t, a, "single", "Album", "Song", 1700000600, "Host")
	checkAlbumIdentityCounts(t, a, 2, 2, 2, 1)

	require.NoError(t, a.store.SaveAlbumAliases(ctx, 2, []string{"Renamed Album"}, "User"))
	require.NoError(t, a.store.SetPrimaryAlbumAlias(ctx, 2, "Renamed Album"))
	require.Eventually(t, func() bool {
		n, err := a.store.Count(`SELECT count(*) FROM listens l JOIN occurrences o ON o.id=l.track_id
			WHERE l.listened_at=1700000600 AND o.release_id=1`)
		return err == nil && n == 1
	}, 3*time.Second, 10*time.Millisecond)
	checkAlbumIdentityCounts(t, a, 2, 2, 3, 0)
}

// pendingIdentityProbe counts passes while the test advances the worker's clock.
type pendingIdentityProbe struct {
	wake   chan struct{}
	passes atomic.Int32
}

func (p *pendingIdentityProbe) PendingIdentityWake() <-chan struct{} { return p.wake }

func (p *pendingIdentityProbe) RecheckPendingIdentity(context.Context, mbz.MusicBrainzCaller) error {
	p.passes.Add(1)
	return nil
}

// TestPendingIdentityRecoveryCoalescesWakes checks the final wake in a burst and idle behavior.
func TestPendingIdentityRecoveryCoalescesWakes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		probe := &pendingIdentityProbe{wake: make(chan struct{}, 1)}
		done := startPendingIdentityRecovery(ctx, probe, nil, pendingIdentityRecoveryInterval)
		defer func() {
			cancel()
			<-done
		}()
		synctest.Wait()
		require.EqualValues(t, 1, probe.passes.Load())

		for range 40 {
			select {
			case probe.wake <- struct{}{}:
			default:
			}
			time.Sleep(50 * time.Millisecond)
		}
		synctest.Wait()
		require.EqualValues(t, 1, probe.passes.Load())
		time.Sleep(pendingIdentityRecoveryInterval - 2*time.Second)
		synctest.Wait()
		require.EqualValues(t, 2, probe.passes.Load())

		time.Sleep(2 * pendingIdentityRecoveryInterval)
		synctest.Wait()
		require.EqualValues(t, 2, probe.passes.Load())
		probe.wake <- struct{}{}
		synctest.Wait()
		require.EqualValues(t, 3, probe.passes.Load())
	})
}
