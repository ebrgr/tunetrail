package memkv

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

// TestReplaceVersion only writes over the observed live entry (#102).
func TestReplaceVersion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := NewStore(time.Minute)
		defer s.Close()
		keep := func(any) bool { return true }
		first, written := s.SetUnless("key", keep, 1, time.Now().Add(time.Second))
		require.True(t, written)
		kept, written := s.SetUnless("key", keep, 2, time.Now().Add(time.Hour))
		require.False(t, written)
		require.Equal(t, first, kept)
		require.True(t, s.ReplaceVersion("key", first, 3, time.Now().Add(time.Second)))
		require.False(t, s.ReplaceVersion("key", first, 4, time.Now().Add(time.Hour)))
		value, second, ok := s.GetVersioned("key")
		require.True(t, ok)
		require.Equal(t, 3, value)
		// Expired but not yet swept, and then removed.
		time.Sleep(time.Second)
		require.False(t, s.ReplaceVersion("key", second, 5, time.Now().Add(time.Hour)))
		s.Delete("key")
		require.False(t, s.ReplaceVersion("key", second, 5, time.Now().Add(time.Hour)))
		require.False(t, s.ReplaceVersion("key", 0, 5, time.Now().Add(time.Hour)))
	})
}
