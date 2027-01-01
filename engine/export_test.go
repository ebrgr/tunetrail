package engine

import (
	"sync"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/ebrgr/tunetrail/internal/importer"
)

// TestImageCache returns the image cache that the tests of this package share. It is created on
// first use, after TestMain has loaded the test configuration, over the same folder the running
// test server uses (#158).
var TestImageCache = sync.OnceValue(func() *imagecache.Cache { return imagecache.New(cfg.ConfigDir()) })

// TestImports returns the import settings that the tests of this package share (#158).
var TestImports = sync.OnceValue(func() *importer.Importer { return &importer.Importer{Images: TestImageCache()} })
