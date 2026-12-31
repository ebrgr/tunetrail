package engine

import (
	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/adminui"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/listening"
)

// Several packages look for a store capability at runtime, because their static type is
// narrower than the production store or because tests use partial stores. A renamed method
// would only turn the feature off. These checks make it a build error instead (#106). They
// live here because only engine may import the SQLite store.

// internal/admin
var (
	_ admin.SessionReader    = (*sqlite.Sqlite)(nil)
	_ admin.RelayStatusStore = (*sqlite.Sqlite)(nil)
	_ admin.RelayPolicyStore = (*sqlite.Sqlite)(nil)
	_ admin.ArtworkStore     = (*sqlite.Sqlite)(nil)
)

// internal/adminui: the settings capability belongs to the engine's settings adapter.
var (
	_ adminui.Store                     = (*sqlite.Sqlite)(nil)
	_ adminui.EnrichmentSettingsStore   = (*sqlite.Sqlite)(nil)
	_ adminui.EnrichmentSettingsApplier = adminSettings{}
)

// internal/listening
var (
	_ listening.HistoricalStatsStore = (*sqlite.Sqlite)(nil)
	_ listening.StatisticsCounter    = (*sqlite.Sqlite)(nil)
)
