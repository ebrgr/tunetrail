package imagecache

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// New cover folders are private, and a folder that already exists keeps the mode its owner chose (#91).
func TestCoverFolderModes(t *testing.T) {
	c := cache033(t)
	mode := func(dir string) os.FileMode {
		info, err := os.Stat(dir)
		require.NoError(t, err)
		return info.Mode().Perm()
	}
	id := uuid.New()
	folder := filepath.Dir(c.BuildImagePath(id, ImageSizeSource))
	existing := filepath.Dir(folder)
	require.NoError(t, os.MkdirAll(existing, 0700))
	require.NoError(t, os.Chmod(existing, 0755)) // regardless of the umask
	require.NoError(t, c.saveImage(id, ImageSizeSource, strings.NewReader("image")))
	require.Equal(t, os.FileMode(0700), mode(folder))
	require.Equal(t, os.FileMode(0755), mode(existing))
}
