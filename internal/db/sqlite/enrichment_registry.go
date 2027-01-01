package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"slices"

	enrichtypes "github.com/ebrgr/tunetrail/internal/enrichment/types"
	appsettings "github.com/ebrgr/tunetrail/internal/settings"
)

// EnrichmentProvider is one stored registry row: effective choices (Enabled, Priority) next to
// what the running process reports (Available) and what the code declares (chains, eligibility).
type EnrichmentProvider struct {
	ID          string
	Enabled     bool
	Available   bool
	Priority    int
	Identity    bool
	Metadata    bool
	Eligibility enrichtypes.Eligibility
}

// SyncEnrichmentProviderSettings atomically applies a complete set of provider choices.
// A missing provider or invalid priority rolls back every change in the batch.
func (s *Sqlite) SyncEnrichmentProviderSettings(ctx context.Context, settings []appsettings.EnrichmentProviderSetting) error {
	// Include descriptors without explicit settings so the global switch covers future sources.
	s.enrichmentMu.RLock()
	defaults := make(map[string]appsettings.EnrichmentProviderSetting, len(s.enrichmentDefaults))
	maps.Copy(defaults, s.enrichmentDefaults)
	s.enrichmentMu.RUnlock()
	if len(settings) > 0 && settings[0].GlobalEnabled != nil {
		known := make(map[string]bool, len(settings))
		for _, setting := range settings {
			known[setting.ID] = true
		}
		for id, setting := range defaults {
			if !known[id] {
				setting.Enabled = setting.Enabled && *settings[0].GlobalEnabled
				settings = append(settings, setting)
			}
		}
	}
	err := s.withIngestWriter(ctx, func(tx *sql.Conn) error {
		seen := make(map[string]bool, len(settings))
		for _, setting := range settings {
			if setting.ID == "" || setting.Priority < 0 || seen[setting.ID] {
				return fmt.Errorf("invalid enrichment provider setting")
			}
			seen[setting.ID] = true
			result, err := tx.ExecContext(ctx, `UPDATE enrichment_providers SET enabled=?,priority=? WHERE id=?`, setting.Enabled, setting.Priority, setting.ID)
			if err != nil {
				return err
			}
			count, err := result.RowsAffected()
			if err != nil {
				return err
			}
			if count != 1 {
				return fmt.Errorf("unknown enrichment provider %q", setting.ID)
			}
		}
		return nil
	})
	if err == nil && len(settings) > 0 && settings[0].HistoryEnabled != nil && settings[0].GlobalEnabled != nil {
		s.enrichmentHistory.Store(*settings[0].HistoryEnabled && *settings[0].GlobalEnabled)
		// The commit above woke the history worker before this switch was visible to it (ISSUE-400).
		if s.changes != nil {
			s.changes.enrichment.raise()
			s.changes.history.publish(historyWrites{rescan: true})
		}
	}
	return err
}

// enrichmentProviderState pairs a descriptor with the process's availability for it and, when the
// provider exists, the instance its answers are scoped to. The instance feeds the health-center
// "sem dado" computation, because a mark only covers the instance that answered.
type enrichmentProviderState struct {
	descriptor enrichtypes.Descriptor
	available  bool
	instance   string
}

// ConfigureEnrichment keeps the ISSUE-174 call: whether a Subsonic server is configured. The
// ListenBrainz provider is always attached, and each receipt still needs an approved relay.
func (s *Sqlite) ConfigureEnrichment(ctx context.Context, subsonicConfigured bool) error {
	return s.configureEnrichment(ctx, nil, []enrichmentProviderState{
		{enrichtypes.SubsonicDescriptor, subsonicConfigured, ""},
		{enrichtypes.ListenBrainzDescriptor, true, enrichtypes.ListenBrainzBase},
	})
}

// ConfigureEnrichmentProviders reconciles the stored registry with the providers of this process.
// Missing rows are inserted with the default order; existing choices are preserved by this legacy
// entry point. The engine uses ConfigureEnrichmentProvidersWithSettings to apply configuration.
func (s *Sqlite) ConfigureEnrichmentProviders(ctx context.Context, registry *enrichtypes.Registry) error {
	var states []enrichmentProviderState
	for _, descriptor := range registry.Descriptors() {
		instance := ""
		if provider, ok := registry.Provider(descriptor.ID); ok {
			instance = provider.Instance()
		}
		states = append(states, enrichmentProviderState{descriptor, registry.Available(descriptor.ID), instance})
	}
	if err := s.configureEnrichment(ctx, nil, states); err != nil {
		return err
	}
	s.enrichmentMu.Lock()
	s.metadataSearchRegistry = registry
	s.enrichmentMu.Unlock()
	return nil
}

// ConfigureEnrichmentProvidersWithSettings reconciles startup availability and effective choices atomically.
func (s *Sqlite) ConfigureEnrichmentProvidersWithSettings(ctx context.Context, registry *enrichtypes.Registry, settings []appsettings.EnrichmentProviderSetting) error {
	choices := make(map[string]appsettings.EnrichmentProviderSetting, len(settings))
	for _, choice := range settings {
		if choice.Priority < 0 || choice.ID == "" {
			return fmt.Errorf("invalid enrichment provider setting")
		}
		if _, ok := choices[choice.ID]; ok {
			return fmt.Errorf("duplicate enrichment provider")
		}
		choices[choice.ID] = choice
	}
	var states []enrichmentProviderState
	for _, descriptor := range registry.Descriptors() {
		instance := ""
		if provider, ok := registry.Provider(descriptor.ID); ok {
			instance = provider.Instance()
		}
		states = append(states, enrichmentProviderState{descriptor, registry.Available(descriptor.ID), instance})
	}
	if err := s.configureEnrichment(ctx, choices, states); err != nil {
		return err
	}
	s.enrichmentMu.Lock()
	s.metadataSearchRegistry = registry
	s.enrichmentMu.Unlock()
	return nil
}

// configureEnrichment reconciles the registry and closes work with no available source.
func (s *Sqlite) configureEnrichment(ctx context.Context, choices map[string]appsettings.EnrichmentProviderSetting, states []enrichmentProviderState) error {
	repaired := false
	err := s.withIngestWriter(ctx, func(tx *sql.Conn) error {
		// Replace legacy raw MusicBrainz instances with the credential-free key before this pass
		// reads or writes the enrichment tables; idempotent and independent of the current
		// configuration, so an invalid or different endpoint never blocks it (ISSUE-226).
		var err error
		repaired, err = repairLegacyMusicBrainzInstances(ctx, tx)
		if err != nil {
			return err
		}
		// Availability is a statement about this process, so it starts from none on every start.
		if _, err := tx.ExecContext(ctx, `UPDATE enrichment_providers SET available=0`); err != nil {
			return err
		}
		for _, state := range states {
			d := state.descriptor
			choice, configured := choices[d.ID]
			enabled, priority := !d.Commercial, d.Priority
			if configured {
				enabled, priority = choice.Enabled, choice.Priority
			} else if len(choices) > 0 {
				// New sources inherit their declared default under the global switch.
				for _, value := range choices {
					if value.GlobalEnabled != nil {
						enabled = enabled && *value.GlobalEnabled
						configured = true
					}
					break
				}
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO enrichment_providers(id,enabled,available,priority,identity,metadata,eligibility)
    VALUES(?,?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET available=excluded.available,
    identity=excluded.identity,metadata=excluded.metadata,eligibility=excluded.eligibility,
    enabled=CASE WHEN ? THEN excluded.enabled ELSE enrichment_providers.enabled END,
    priority=CASE WHEN ? THEN excluded.priority ELSE enrichment_providers.priority END`,
				d.ID, enabled, state.available, priority, d.In(enrichtypes.ChainIdentity), d.In(enrichtypes.ChainMetadata), string(d.Eligibility), configured, configured); err != nil {
				return err
			}
		}
		// Queued work with no source left to ask is closed instead of waiting forever. A receipt
		// whose profile has an approved relay still has the profile-relay source.
		rows, err := tx.QueryContext(ctx, `UPDATE enrichment_jobs SET state='disabled',lease=NULL,lease_until=NULL
			WHERE state IN ('pending','working')
			AND NOT EXISTS (SELECT 1 FROM enrichment_providers WHERE enabled=1 AND available=1 AND eligibility='configured')
			AND NOT EXISTS (SELECT 1 FROM enrichment_providers WHERE enabled=1 AND available=1 AND eligibility='profile-relay'
				AND EXISTS (SELECT 1 `+listenBrainzRelay+` AND e.receipt_id=enrichment_jobs.receipt_id)) RETURNING receipt_id`, enrichtypes.ListenBrainzBase)
		if err != nil {
			return err
		}
		var closed []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			closed = append(closed, id)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for _, id := range closed {
			if err := deleteSuccessfulRuns(ctx, tx, id); err != nil {
				return err
			}
		}
		return nil
	})
	// Admission only uses the enrichment tables after engine startup has configured them.
	if err == nil {
		if repaired {
			// Fold the WAL into the database file so the credential text is not retained in it.
			_, _ = s.db.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)")
		}
		s.enrichmentReady.Store(true)
		history := true
		for _, choice := range choices {
			if choice.HistoryEnabled != nil {
				history = *choice.HistoryEnabled
				if choice.GlobalEnabled != nil {
					history = history && *choice.GlobalEnabled
				}
			}
			break
		}
		s.enrichmentHistory.Store(history)
		// Publish the in-memory switch even if the worker already saw the SQL commit.
		if s.changes != nil {
			s.changes.history.publish(historyWrites{rescan: true})
		}
		// Keep the source labels and instances of this process for the health-center "sem dado"
		// computation. Availability can change at runtime through SetEnrichmentProvider, so the
		// enabled and available flags stay in the registry rows and are read at query time.
		labels := make(map[string]string, len(states))
		instances := make(map[string]string, len(states))
		defaults := make(map[string]appsettings.EnrichmentProviderSetting, len(states))
		for _, state := range states {
			defaults[state.descriptor.ID] = appsettings.EnrichmentProviderSetting{ID: state.descriptor.ID, Enabled: !state.descriptor.Commercial, Priority: state.descriptor.Priority}
			labels[state.descriptor.ID] = state.descriptor.Source
			instances[state.descriptor.Source] = state.instance
		}
		s.enrichmentMu.Lock()
		s.enrichmentDefaults = defaults
		s.enrichmentSourceLabels = labels
		s.enrichmentInstances = instances
		s.enrichmentMu.Unlock()
	}
	return err
}

// EnrichmentProviders lists the registry in execution order.
func (s *Sqlite) EnrichmentProviders(ctx context.Context) ([]EnrichmentProvider, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,enabled,available,priority,identity,metadata,eligibility
		FROM enrichment_providers ORDER BY priority,id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []EnrichmentProvider
	for rows.Next() {
		var p EnrichmentProvider
		var eligibility string
		if err := rows.Scan(&p.ID, &p.Enabled, &p.Available, &p.Priority, &p.Identity, &p.Metadata, &eligibility); err != nil {
			return nil, err
		}
		p.Eligibility = enrichtypes.Eligibility(eligibility)
		out = append(out, p)
	}
	return out, rows.Err()
}

// SetEnrichmentProvider turns a registered source on or off and moves it in the order. Lower
// priorities run first. Work already queued follows the new choice at its next step.
func (s *Sqlite) SetEnrichmentProvider(ctx context.Context, id string, enabled bool, priority int) error {
	if priority < 0 {
		return fmt.Errorf("enrichment priority must not be negative")
	}
	return s.withIngestWriter(ctx, func(tx *sql.Conn) error {
		res, err := tx.ExecContext(ctx, `UPDATE enrichment_providers SET enabled=?,priority=? WHERE id=?`, enabled, priority, id)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return fmt.Errorf("unknown enrichment provider %q", id)
		}
		return nil
	})
}

// enrichmentOrder lists the descriptors of one chain that are enabled, available in this process
// and present in the registry, in the stored order. Reading it per receipt lets a change of order
// or of the enabled flag apply without a restart.
func (s *Sqlite) enrichmentOrder(ctx context.Context, registry *enrichtypes.Registry, chain enrichtypes.Chain) ([]enrichtypes.Descriptor, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM enrichment_providers WHERE enabled=1 AND available=1
		AND ((?1='identity' AND identity=1) OR (?1='metadata' AND metadata=1)) ORDER BY priority,id`, string(chain))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var order []enrichtypes.Descriptor
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if _, ok := registry.Provider(id); !ok {
			continue
		}
		if d, ok := registry.Descriptor(id); ok && d.In(chain) {
			order = append(order, d)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return slices.Clip(order), nil
}
