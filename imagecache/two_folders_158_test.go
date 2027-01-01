package imagecache

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestTwoCachesInOneProcess158 uses two folders in the same process, which the former global
// folder did not allow. Files, derivatives, metadata, the publication gate and the reservations
// of one cache must never reach the other.
func TestTwoCachesInOneProcess158(t *testing.T) {
	ctx := context.Background()
	rootA, rootB := t.TempDir(), t.TempDir()
	a, b := New(rootA), New(rootB)
	require.Equal(t, filepath.Join(rootA, ImageCacheDir), a.Dir())
	require.Equal(t, filepath.Join(rootB, ImageCacheDir), b.Dir())

	id := uuid.New()
	require.NoError(t, a.SaveImageContext(ctx, id, bytes.NewReader(png033(t))))
	require.FileExists(t, filepath.Join(rootA, ImageCacheDir, id.String()[:2], id.String(), "source.webp"))
	require.Equal(t, FilePresent, a.RecordedFileState(id))
	require.Equal(t, FileMissing, b.RecordedFileState(id))

	// The same image ID in the other folder is another file: nothing is shared by ID.
	_, err := b.GetImageContext(ctx, id, "128x128.webp")
	require.ErrorIs(t, err, os.ErrNotExist)
	info, err := a.GetImageContext(ctx, id, "128x128.webp")
	require.NoError(t, err)
	require.Equal(t, a.BuildImagePath(id, ImageSizeSmall), info.Path)
	url := "/image/" + id.String() + "/640x640.webp"
	require.NotEqual(t, "#253044", a.HeaderAccent(ctx, url))
	require.Equal(t, "#253044", b.HeaderAccent(ctx, url))
	b.MarkAddressGone(ctx, id)
	require.Equal(t, AddressGone, b.RecordedFileState(id))
	require.Equal(t, FilePresent, a.RecordedFileState(id))

	// The second folder was never given an image, and the first holds exactly one.
	listed := func(c *Cache) (ids []uuid.UUID) {
		require.NoError(t, c.ForEachCachedImageID(func(id uuid.UUID) { ids = append(ids, id) }))
		return ids
	}
	require.Equal(t, []uuid.UUID{id}, listed(a))
	require.NoError(t, b.DeleteImage(id))
	require.Empty(t, listed(b))
	require.Equal(t, []uuid.UUID{id}, listed(a))

	// Each cache has its own gate and reservations.
	unlockA := a.LockPublication()
	release, err := b.ReservePublication(ctx, id)
	require.NoError(t, err)
	require.False(t, a.PublicationReservedLocked(id))
	unlockA()
	unlockB := b.LockPublication()
	require.True(t, b.PublicationReservedLocked(id))
	unlockB()
	release()
}
