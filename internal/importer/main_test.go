package importer_test

import (
	"log"
	"os"
	"testing"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/importer"
)

// imports is the importer shared by the tests of this package; TestMain fills it (#158).
var imports *importer.Importer

// TestMain gives the package one configuration folder: every test shares it and clears it
// before opening its own store (ISSUE-245). The values are passed to the importer and to the
// store, so no process-wide configuration is loaded (#158).
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "importer-test-*")
	if err != nil {
		log.Fatalf("could not prepare config dir: %v", err)
	}
	imports = &importer.Importer{ConfigDir: dir, Images: imagecache.New(dir)}
	code := m.Run()
	if err := os.RemoveAll(dir); err != nil {
		log.Fatalf("could not remove config dir: %v", err)
	}
	os.Exit(code)
}
