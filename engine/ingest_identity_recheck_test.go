package engine

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestPendingIdentityRecoveryWakes covers a production worker waking after a committed catalog edit.
func TestPendingIdentityRecoveryWakes(t *testing.T) {
	a := newProfileTestApp(t)
	ctx, cancel := context.WithCancel(t.Context())
	done := startPendingIdentityRecovery(ctx, a.store, nil)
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
