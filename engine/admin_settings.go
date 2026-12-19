package engine

import (
	"github.com/ebrgr/tunetrail/internal/adminui"
	"github.com/ebrgr/tunetrail/internal/cfg"
)

// adminSettings binds the UI configuration operations to the process configuration.
type adminSettings struct{ *cfg.SettingsStore }

var _ adminui.Settings = adminSettings{}

// TOMLKey returns the managed configuration location.
func (adminSettings) TOMLKey(name string) (string, bool) { return cfg.TOMLKey(name) }

// CurrentName returns the current environment alias.
func (adminSettings) CurrentName(name string) string { return cfg.CurrentName(name) }

// ValidateSubsonicDraft validates a connection draft without publishing it.
func (adminSettings) ValidateSubsonicDraft(raw, params string) (string, error) {
	return cfg.ValidateSubsonicDraft(raw, params)
}

// EnrichmentSettings converts managed values into registry settings.
func (adminSettings) EnrichmentSettings(values map[string]string) []cfg.EnrichmentProviderSetting {
	return cfg.EnrichmentSettings(values)
}
