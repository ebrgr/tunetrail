package catalog

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type uploadedImages struct {
	db.ImageStore
	ids []uuid.UUID
}

func (s uploadedImages) GetUserUploadedImageIDs(context.Context) ([]uuid.UUID, error) {
	return s.ids, nil
}

// A cover moved from the old cache layout gets a private folder, like a new cover (#91).
func TestMigratedCoverFolderIsPrivate(t *testing.T) {
	id := uuid.New()
	old := filepath.Join(cfg.ConfigDir(), imagecache.ImageCacheDir, "large")
	require.NoError(t, os.MkdirAll(old, 0700))
	require.NoError(t, os.WriteFile(filepath.Join(old, id.String()), []byte("cover"), 0600))
	t.Cleanup(func() { _ = TestCache.DeleteImage(id) })
	require.NoError(t, MigrateImageCache(t.Context(), uploadedImages{ids: []uuid.UUID{id}}, TestCache))
	file := TestCache.BuildImagePath(id, imagecache.ImageSizeSource)
	require.FileExists(t, file)
	info, err := os.Stat(filepath.Dir(file))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0700), info.Mode().Perm())
}
