package sqlite

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/models"
	relaypolicy "github.com/ebrgr/tunetrail/internal/relay/policy"
	"github.com/stretchr/testify/require"
)

// TestTwoStoresInOneProcess158 opens two stores with different folders and relay network policies
// in the same process, which the former global configuration did not allow. Each one keeps its own
// database file and follows the policy it was given.
func TestTwoStoresInOneProcess158(t *testing.T) {
	ctx := t.Context()
	first, second := t.TempDir(), t.TempDir()
	open := func(dir string) *Sqlite {
		s, err := New(dir)
		require.NoError(t, err)
		t.Cleanup(func() { s.Close(context.Background()) })
		require.FileExists(t, filepath.Join(dir, "tunetrail.db"))
		return s
	}
	a, b := open(first), open(second)

	// Folder: a write reaches only the database of its own folder.
	_, err := a.SaveUser(ctx, db.SaveUserOpts{Username: "first", Password: "fictional-password", Role: models.UserRoleAdmin})
	require.NoError(t, err)
	users := func(s *Sqlite) int64 {
		n, err := s.CountUsers(ctx)
		require.NoError(t, err)
		return n
	}
	require.EqualValues(t, 1, users(a))
	require.Zero(t, users(b))
	// The constructor that never creates a database follows the same folder.
	empty := t.TempDir()
	_, err = NewExisting(empty)
	require.Error(t, err)
	require.NoFileExists(t, filepath.Join(empty, "tunetrail.db"))
	again, err := NewExisting(first)
	require.NoError(t, err)
	require.EqualValues(t, 1, users(again))
	again.Close(ctx)

	// Relay network policy: it arrives with the relay runtime, one per store.
	runtime := func(allowHTTP, allowPrivate bool) RelayRuntime {
		return RelayRuntime{
			Probe:        func(context.Context, relaypolicy.NetworkPolicy, string, string) error { return nil },
			Log:          func(context.Context, int32, relaypolicy.Diagnostic, time.Time) {},
			AllowHTTP:    allowHTTP,
			AllowPrivate: allowPrivate,
		}
	}
	require.NoError(t, a.ConfigureRelayRuntime(runtime(true, false)))
	require.NoError(t, b.ConfigureRelayRuntime(runtime(false, true)))
	policy := func(s *Sqlite) (bool, bool) {
		p, err := s.RelayNetworkPolicyForProfile(ctx, 1)
		require.NoError(t, err)
		return p.AllowHTTP, p.AllowPrivate
	}
	allowHTTP, allowPrivate := policy(a)
	require.True(t, allowHTTP)
	require.False(t, allowPrivate)
	allowHTTP, allowPrivate = policy(b)
	require.False(t, allowHTTP)
	require.True(t, allowPrivate)
	// A store that received no runtime, as in reset-password, allows neither.
	bare, err := NewInMemory()
	require.NoError(t, err)
	t.Cleanup(func() { bare.Close(context.Background()) })
	allowHTTP, allowPrivate = policy(bare)
	require.False(t, allowHTTP)
	require.False(t, allowPrivate)
}
