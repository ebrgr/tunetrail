package importer_test

import (
	"log"
	"os"
	"testing"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/ebrgr/tunetrail/internal/importer"
)

// imports is the importer shared by the tests of this package; TestMain fills it (#158).
var imports *importer.Importer

// TestMain pins the process-wide configuration once (cfg.Load is a sync.Once):
// every test in this package shares one config directory and clears it before
// opening its own store (ISSUE-245).
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "importer-test-*")
	if err != nil {
		log.Fatalf("could not prepare config dir: %v", err)
	}
	err = cfg.Load(func(key string) string {
		switch key {
		case cfg.CONFIG_DIR_ENV:
			return dir
		case cfg.DISABLE_DEEZER_ENV, cfg.DISABLE_COVER_ART_ARCHIVE_ENV, cfg.DISABLE_MUSICBRAINZ_ENV, cfg.SKIP_IMPORT_ENV:
			return "true"
		case cfg.DEFAULT_PASSWORD_ENV:
			return "fictional-password"
		}
		return ""
	}, "test")
	if err != nil {
		log.Fatalf("could not load cfg: %v", err)
	}
	imports = &importer.Importer{ConfigDir: dir, Images: imagecache.New(dir)}
	code := m.Run()
	if err := os.RemoveAll(dir); err != nil {
		log.Fatalf("could not remove config dir: %v", err)
	}
	os.Exit(code)
}
