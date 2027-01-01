package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"strings"
	"time"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/importer"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/ebrgr/tunetrail/internal/utils"
	"github.com/google/uuid"
)

// newImporter reads the import settings of the server once, after the configuration is loaded
// (#158). images is the cache that receives the covers of an image package.
func newImporter(images *imagecache.Cache) *importer.Importer {
	before, after := cfg.ImportWindow()
	return &importer.Importer{
		ConfigDir: cfg.ConfigDir(),
		Pause:     time.Duration(cfg.ThrottleImportMs()) * time.Millisecond,
		Before:    before,
		After:     after,
		Images:    images,
	}
}

// importProfileFile imports one file and returns its per-reason counters (ISSUE-297).
// imports carries the import settings of the server (#158).
func importProfileFile(ctx context.Context, store db.DB, mbzc mbz.MusicBrainzCaller, imports *importer.Importer, filename string) (importer.Result, error) {
	ctx, result := importer.WithResult(ctx)
	err := importProfileFormat(ctx, store, mbzc, imports, filename)
	return *result, err
}

func importProfileFormat(ctx context.Context, store db.DB, mbzc mbz.MusicBrainzCaller, imports *importer.Importer, filename string) error {
	switch {
	case strings.Contains(filename, "Streaming_History_Audio"):
		return imports.ImportSpotifyFile(ctx, store, mbzc, filename)
	case strings.Contains(filename, "maloja"):
		return imports.ImportMalojaFile(ctx, store, mbzc, filename)
	case strings.Contains(filename, "recenttracks"):
		return imports.ImportLastFMFile(ctx, store, mbzc, filename)
	case strings.Contains(filename, "listenbrainz"):
		return imports.ImportListenBrainzExport(ctx, store, mbzc, filename)
	// TuneTrail exports keep the Koito JSON schema; both names are accepted (ISSUE-111).
	case strings.Contains(filename, "tunetrail"), strings.Contains(filename, "koito"):
		return imports.ImportKoitoFile(ctx, store, filename)
	default:
		return fmt.Errorf("%w: unrecognized import format", importer.ErrInvalidFile)
	}
}

// quarantineImportFile moves a failed file into import_failed/<profile>/ of the configuration
// folder and returns an error when the file could not be preserved there.
func quarantineImportFile(configDir, src string, profileID int32, name string) error {
	root := path.Join(configDir, "import_failed")
	failedDir := path.Join(root, fmt.Sprint(profileID))
	err := os.MkdirAll(root, 0700)
	if err == nil {
		var info os.FileInfo
		info, err = os.Lstat(root)
		if err == nil && !info.IsDir() {
			err = fmt.Errorf("invalid failed import directory")
		}
	}
	if err == nil {
		err = os.Mkdir(failedDir, 0700)
		if errors.Is(err, os.ErrExist) {
			err = nil
		}
	}
	if err == nil {
		var info os.FileInfo
		info, err = os.Lstat(failedDir)
		if err == nil && !info.IsDir() {
			err = fmt.Errorf("invalid profile failed import directory")
		}
	}
	if err == nil {
		err = utils.MoveFile(src, path.Join(failedDir, uuid.NewString()+"-"+name))
	}
	return err
}
