package engine

import (
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/listening"
)

// Several packages look for a store capability at runtime, because their static type is
// narrower than the production store or because tests use partial stores. A renamed method
// would only turn the feature off. These checks make it a build error instead (#106). They
// live here because only engine may import the SQLite store.

// internal/listening
var (
	_ listening.HistoricalStatsStore = (*sqlite.Sqlite)(nil)
	_ listening.StatisticsCounter    = (*sqlite.Sqlite)(nil)
)
