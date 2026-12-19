package sqlite

import (
	"context"
	"testing"

	"github.com/ebrgr/tunetrail/internal/testfixtures"
	"github.com/stretchr/testify/require"
)

// TestAvatarColorStore round-trips the colour with the photo and icon, clears it with nil, and lets the
// column CHECK refuse any value that is not a lower-case #rrggbb.
func TestAvatarColorStore(t *testing.T) {
	s, err := NewInMemory()
	require.NoError(t, err)
	t.Cleanup(func() { s.Close(context.Background()) })
	ctx := context.Background()
	testfixtures.Profile(t, s, 1, "one", "One", 0)

	icon, color := "disc", "#1d4ed8"
	require.NoError(t, s.SetProfileAvatar(ctx, 1, nil, &icon, &color))
	p, err := s.GetListeningProfileByID(ctx, 1)
	require.NoError(t, err)
	require.NotNil(t, p.AvatarColor)
	require.Equal(t, "#1d4ed8", *p.AvatarColor)
	require.Equal(t, "disc", *p.AvatarIcon)
	list, err := s.ListListeningProfiles(ctx)
	require.NoError(t, err)
	require.Equal(t, "#1d4ed8", *list[0].AvatarColor)

	require.NoError(t, s.SetProfileAvatar(ctx, 1, nil, &icon, nil))
	p, err = s.GetListeningProfileByID(ctx, 1)
	require.NoError(t, err)
	require.Nil(t, p.AvatarColor)

	for _, bad := range []string{"red", "#FFFFFF", "#00000", "#0000000", "000000", "#12345g", ""} {
		_, err := s.db.Exec(`UPDATE listening_profiles SET avatar_color=? WHERE id=1`, bad)
		require.Error(t, err, "%q must violate the column CHECK", bad)
	}
}
