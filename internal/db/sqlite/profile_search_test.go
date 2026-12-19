package sqlite

import (
	"testing"

	"github.com/ebrgr/tunetrail/internal/testfixtures"
	"github.com/stretchr/testify/require"
)

// TestListenBrainz352SearchProfiles pins the directory rules: case-insensitive
// slug matching, escaped LIKE wildcards and a stable, limited order.
func TestListenBrainz352SearchProfiles(t *testing.T) {
	s := mergeFixture(t)
	for _, p := range []struct {
		id   int
		slug string
	}{
		{10, "secxnd"}, {11, "second"}, {12, "alpha-2"}, {13, "under-xone"}, {14, "pct-xone"},
	} {
		testfixtures.Profile(t, s, p.id, p.slug, "Name", 1)
	}

	// Plain terms match substrings, ignoring case, in slug order.
	found, err := s.SearchListeningProfiles(t.Context(), "ALPHA", 10)
	require.NoError(t, err)
	require.Len(t, found, 2)
	require.Equal(t, "alpha", found[0].Slug)
	require.Equal(t, "alpha-2", found[1].Slug)
	found, err = s.SearchListeningProfiles(t.Context(), "sec", 10)
	require.NoError(t, err)
	require.Len(t, found, 2)
	require.Equal(t, "second", found[0].Slug)
	require.Equal(t, "secxnd", found[1].Slug)

	// "%" and "_" in the term match themselves: an unescaped pattern would
	// reach the valid placeholder slugs, so empty results prove the escaping.
	for _, term := range []string{"sec%nd", "se_ond", "pct%one", "under_one"} {
		found, err = s.SearchListeningProfiles(t.Context(), term, 10)
		require.NoError(t, err)
		require.Empty(t, found, term)
	}
	found, err = s.SearchListeningProfiles(t.Context(), "pct-xone", 10)
	require.NoError(t, err)
	require.Len(t, found, 1)
	require.Equal(t, "pct-xone", found[0].Slug)

	// The caller's limit caps the directory size in stable slug order.
	found, err = s.SearchListeningProfiles(t.Context(), "e", 2)
	require.NoError(t, err)
	require.Len(t, found, 2)
	require.Equal(t, "beta", found[0].Slug)
	require.Equal(t, "pct-xone", found[1].Slug)
}
