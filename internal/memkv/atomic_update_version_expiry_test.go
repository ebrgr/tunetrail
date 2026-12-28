package memkv

import (
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

// TestUpdateAtomicAndVersioned exercises concurrent read-modify-write and stale deletion.
func TestUpdateAtomicAndVersioned(t *testing.T) {
	s := NewStore(time.Minute)
	defer s.Close()
	s.Set("key", 0)
	_, old, _ := s.GetVersioned("key")
	var wg sync.WaitGroup
	for range 100 {
		wg.Go(func() {
			s.Update("key", func(value any, found bool) (any, time.Time) {
				if !found {
					return 1, time.Now().Add(time.Minute)
				}
				return value.(int) + 1, time.Now().Add(time.Minute)
			})
		})
	}
	wg.Wait()
	value, found := s.Get("key")
	require.True(t, found)
	require.Equal(t, 100, value)
	require.False(t, s.DeleteVersion("key", old))
}

// TestUpdateExpiredIsAbsent uses the exact deadline and never revives an expired value.
func TestUpdateExpiredIsAbsent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := NewStore(time.Minute)
		defer s.Close()
		s.Set("key", 1, time.Second)
		time.Sleep(time.Second)
		s.Update("key", func(value any, found bool) (any, time.Time) {
			require.False(t, found)
			require.Nil(t, value)
			return 2, time.Now().Add(time.Second)
		})
		got, found := s.Get("key")
		require.True(t, found)
		require.Equal(t, 2, got)
		time.Sleep(time.Second)
		_, found = s.Get("key")
		require.False(t, found)
	})
}
