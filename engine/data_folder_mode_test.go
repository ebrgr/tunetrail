package engine_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/stretchr/testify/require"
)

// The server of TestMain created both folders, so they must be private to its account (#91).
func TestNewDataFoldersArePrivate(t *testing.T) {
	for _, dir := range []string{cfg.ConfigDir(), filepath.Join(cfg.ConfigDir(), "import")} {
		info, err := os.Stat(dir)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0700), info.Mode().Perm(), dir)
	}
}
