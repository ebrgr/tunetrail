package engine

import (
	"context"

	"github.com/ebrgr/tunetrail/engine/handlers"
	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/adminui"
	"github.com/ebrgr/tunetrail/internal/catalog"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/importer"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/reconciliation"
	"github.com/ebrgr/tunetrail/internal/relayoutbox"
	"github.com/ebrgr/tunetrail/internal/webui"
)

// Several packages look for a store capability at runtime, because their static type is
// narrower than the production store or because tests use partial stores. A renamed method
// would only turn the feature off. These checks make it a build error instead (#106). They
// live here because only engine may import the SQLite store.

// relayStartupStore lifts the startup pauses before the delivery workers begin. Run refuses to
// start without it.
type relayStartupStore interface {
	relayoutbox.Store
	ActivateRelayDelivery(context.Context) error
}

// engine: each worker starts only when the store has its methods, so that its tests can run it
// with a small fake.
var (
	_ relayStartupStore       = (*sqlite.Sqlite)(nil)
	_ ingestResolver          = (*sqlite.Sqlite)(nil)
	_ ingestWorkSchedule      = (*sqlite.Sqlite)(nil)
	_ pendingIdentityResolver = (*sqlite.Sqlite)(nil)
	_ enrichmentResolver      = (*sqlite.Sqlite)(nil)
	_ enrichmentStartupStore  = (*sqlite.Sqlite)(nil)
	_ enrichmentHistorian     = (*sqlite.Sqlite)(nil)
	_ reconciliation.Store    = (*sqlite.Sqlite)(nil)
	_ retentionStore          = (*sqlite.Sqlite)(nil)
)

// engine/handlers
var (
	_ handlers.NowPlayingRelayStore = (*sqlite.Sqlite)(nil)
	_ handlers.RelayManagementStore = (*sqlite.Sqlite)(nil)
	_ db.ListeningImageStore        = (*sqlite.Sqlite)(nil)
)

// internal/catalog: Run refuses to start without it.
var _ catalog.PlaybackStore = (*sqlite.Sqlite)(nil)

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

// internal/importer
var (
	_ importer.ArchiveRestorer   = (*sqlite.Sqlite)(nil)
	_ importer.FeedbackRestorer  = (*sqlite.Sqlite)(nil)
	_ importer.PackageImageStore = (*sqlite.Sqlite)(nil)
)

// internal/listening
var (
	_ listening.HistoricalStatsStore = (*sqlite.Sqlite)(nil)
	_ listening.StatisticsCounter    = (*sqlite.Sqlite)(nil)
)

// internal/webui
var (
	_ webui.ExtrasStore             = (*sqlite.Sqlite)(nil)
	_ webui.MetadataChartsStore     = (*sqlite.Sqlite)(nil)
	_ webui.RankPositionStore       = (*sqlite.Sqlite)(nil)
	_ webui.ReadReuser              = (*sqlite.Sqlite)(nil)
	_ webui.DescriptiveValueStore   = (*sqlite.Sqlite)(nil)
	_ webui.ClientDistributionStore = (*sqlite.Sqlite)(nil)
	_ db.AwardsStore                = (*sqlite.Sqlite)(nil)
	_ db.FeedbackStore              = (*sqlite.Sqlite)(nil)
	_ db.RecordingFeedbackReader    = (*sqlite.Sqlite)(nil)
)
