package sqlite

import (
	"context"
	"testing"

	"github.com/ebrgr/tunetrail/internal/enrichment"
	appsettings "github.com/ebrgr/tunetrail/internal/settings"
	"github.com/stretchr/testify/require"
)

// TestEnrichmentSettingsSync checks replacement of stored choices and atomic failure.
func TestEnrichmentSettingsSync(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	r := enrichment.NewRegistry()
	require.NoError(t, r.Register(chainDescriptor("first", 100, enrichment.ChainIdentity), nil))
	require.NoError(t, r.Register(chainDescriptor("second", 200, enrichment.ChainIdentity), nil))
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), r))
	require.NoError(t, s.SyncEnrichmentProviderSettings(t.Context(), []appsettings.EnrichmentProviderSetting{
		{ID: "first", Enabled: false, Priority: 40},
		{ID: "second", Enabled: true, Priority: 30},
	}))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM enrichment_providers WHERE id='first' AND enabled=0 AND priority=40`))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM enrichment_providers WHERE id='second' AND enabled=1 AND priority=30`))
	require.Error(t, s.SyncEnrichmentProviderSettings(t.Context(), []appsettings.EnrichmentProviderSetting{
		{ID: "first", Enabled: true, Priority: 1},
		{ID: "missing", Enabled: true, Priority: 2},
	}))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM enrichment_providers WHERE id='first' AND enabled=0 AND priority=40`))
	require.Error(t, s.SyncEnrichmentProviderSettings(t.Context(), []appsettings.EnrichmentProviderSetting{{ID: "first", Priority: -1}}))
	require.Error(t, s.SyncEnrichmentProviderSettings(t.Context(), []appsettings.EnrichmentProviderSetting{{ID: "first"}, {ID: "first"}}))
}

// TestEnrichmentStartupReplacesOldChoices verifies that the effective configuration wins.
func TestEnrichmentStartupReplacesOldChoices(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	r := enrichment.NewRegistry()
	require.NoError(t, r.Register(chainDescriptor("first", 100, enrichment.ChainIdentity), nil))
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), r))
	require.NoError(t, s.SetEnrichmentProvider(t.Context(), "first", false, 3))
	require.NoError(t, s.ConfigureEnrichmentProvidersWithSettings(t.Context(), r, []appsettings.EnrichmentProviderSetting{{ID: "first", Enabled: true, Priority: 55}}))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM enrichment_providers WHERE id='first' AND enabled=1 AND priority=55`))
}

// TestCommercialEnrichmentStartsDisabled ensures a new commercial source requires opt-in.
func TestCommercialEnrichmentStartsDisabled(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	r := enrichment.NewRegistry()
	d := chainDescriptor("commercial", 300, enrichment.ChainIdentity)
	d.Commercial = true
	require.NoError(t, r.Register(d, nil))
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), r))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM enrichment_providers WHERE id='commercial' AND enabled=0`))
}

// TestEnrichmentSwitchesAffectNextListen verifies that disabled sources neither run nor mark absences.
func TestEnrichmentSwitchesAffectNextListen(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	r := enrichment.NewRegistry()
	calls := map[string]int{}
	for _, id := range []string{"navidrome-subsonic", "musicbrainz", "listenbrainz"} {
		name := id
		d := chainDescriptor(name, 100, enrichment.ChainIdentity, enrichment.ChainMetadata)
		require.NoError(t, r.Register(d, chainProvider{name, func(context.Context, enrichment.Request) enrichment.Result {
			calls[name]++
			return enrichment.Result{Status: enrichment.Absent}
		}}))
	}
	off := []appsettings.EnrichmentProviderSetting{{ID: "navidrome-subsonic", Priority: 100}, {ID: "musicbrainz", Priority: 150}, {ID: "listenbrainz", Priority: 200}}
	require.NoError(t, s.ConfigureEnrichmentProvidersWithSettings(t.Context(), r, off))
	receipt := chainReceipt(t, s, "Disabled source", 1700001800)
	// Existing metadata survives disabling and later re-enabling the sources.
	execSQL(t, s, `INSERT INTO metadata_values(profile_id,recording_id,occurrence_id,event_id,kind,instance,value,source,observed_at)
  SELECT profile_id,recording_id,occurrence_id,event_id,'mbid','fixture','existing','fixture','2026-01-01' FROM ingest_events WHERE receipt_id=?`, receipt)
	before := scalar(t, s, `SELECT count(*) FROM metadata_values`)
	require.Greater(t, before, 0)
	found, err := s.ResolveNextEnrichmentChain(t.Context(), r)
	require.NoError(t, err)
	require.False(t, found)
	require.Empty(t, calls)
	require.Equal(t, before, scalar(t, s, `SELECT count(*) FROM metadata_values`))
	require.Equal(t, 0, scalar(t, s, `SELECT count(*) FROM enrichment_absences`))
	require.Equal(t, 0, scalar(t, s, `SELECT count(*) FROM enrichment_provider_runs WHERE receipt_id=?`, receipt))
	off[0].Enabled = true
	require.NoError(t, s.SyncEnrichmentProviderSettings(t.Context(), off))
	chainReceipt(t, s, "Reenabled source", 1700001900)
	found, err = s.ResolveNextEnrichmentChain(t.Context(), r)
	require.NoError(t, err)
	require.True(t, found)
	require.Greater(t, calls["navidrome-subsonic"], 0)
	require.Zero(t, calls["musicbrainz"])
	require.Zero(t, calls["listenbrainz"])
	for i, id := range []string{"musicbrainz", "listenbrainz"} {
		for j := range off {
			off[j].Enabled = off[j].ID == id
		}
		require.NoError(t, s.SyncEnrichmentProviderSettings(t.Context(), off))
		previous := map[string]int{}
		for _, name := range []string{"navidrome-subsonic", "musicbrainz", "listenbrainz"} {
			previous[name] = calls[name]
		}
		chainReceipt(t, s, "Source "+id, int64(1700002000+i*100))
		found, err = s.ResolveNextEnrichmentChain(t.Context(), r)
		require.NoError(t, err)
		require.True(t, found)
		require.Greater(t, calls[id], previous[id])
		for name, count := range previous {
			if name != id {
				require.Equal(t, count, calls[name])
			}
		}
	}
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM metadata_values WHERE instance='fixture' AND value='existing'`))
}

// TestEnrichmentDisableDuringLookupDoesNotRecordAbsence fences in-flight responses.
func TestEnrichmentDisableDuringLookupDoesNotRecordAbsence(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	r := enrichment.NewRegistry()
	entered, release := make(chan struct{}), make(chan struct{})
	d := chainDescriptor("navidrome-subsonic", 100, enrichment.ChainIdentity)
	require.NoError(t, r.Register(d, chainProvider{"fixture", func(context.Context, enrichment.Request) enrichment.Result {
		close(entered)
		<-release
		return enrichment.Result{Status: enrichment.Absent, DefinitiveAbsent: true, IdentityAbsent: true}
	}}))
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), r))
	chainReceipt(t, s, "Switch during lookup", 1700001950)
	done := make(chan error, 1)
	go func() { _, err := s.ResolveNextEnrichmentChain(context.Background(), r); done <- err }()
	<-entered
	require.NoError(t, s.SyncEnrichmentProviderSettings(t.Context(), []appsettings.EnrichmentProviderSetting{{ID: d.ID, Priority: 100}}))
	close(release)
	require.NoError(t, <-done)
	require.Equal(t, 0, scalar(t, s, `SELECT count(*) FROM enrichment_absences`))
	require.Equal(t, 0, scalar(t, s, `SELECT count(*) FROM identity_absences`))
}

// TestEnrichmentGlobalCoversFutureDescriptors covers new open and commercial sources without a migration.
func TestEnrichmentGlobalCoversFutureDescriptors(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	r := enrichment.NewRegistry()
	for _, id := range []string{"navidrome-subsonic", "musicbrainz", "listenbrainz", "future-open", "future-commercial"} {
		d := chainDescriptor(id, 100, enrichment.ChainIdentity)
		d.Commercial = id == "future-commercial"
		require.NoError(t, r.Register(d, nil))
	}
	// mirror is what the configuration hands over for the three built-in providers, each one
	// switched on at priority 100, under the given global switch and with history off (#158).
	mirror := func(global bool) []appsettings.EnrichmentProviderSetting {
		history := false
		var out []appsettings.EnrichmentProviderSetting
		for _, id := range []string{"navidrome-subsonic", "musicbrainz", "listenbrainz"} {
			out = append(out, appsettings.EnrichmentProviderSetting{ID: id, Enabled: global, Priority: 100, GlobalEnabled: &global, HistoryEnabled: &history})
		}
		return out
	}
	require.NoError(t, s.ConfigureEnrichmentProvidersWithSettings(t.Context(), r, mirror(false)))
	require.Equal(t, 0, scalar(t, s, `SELECT count(*) FROM enrichment_providers WHERE enabled=1`))
	require.NoError(t, s.SyncEnrichmentProviderSettings(t.Context(), mirror(true)))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM enrichment_providers WHERE id='future-open' AND enabled=1`))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM enrichment_providers WHERE id='future-commercial' AND enabled=0`))
	// A future integration can supply its individual choice through the same synchronization contract.
	settings := append(mirror(true), appsettings.EnrichmentProviderSetting{ID: "future-open", Enabled: false, Priority: 20})
	require.NoError(t, s.SyncEnrichmentProviderSettings(t.Context(), settings))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM enrichment_providers WHERE id='future-open' AND enabled=0 AND priority=20`))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM enrichment_providers WHERE id='musicbrainz' AND enabled=1`))
}
