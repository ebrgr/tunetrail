package adminui

import "github.com/ebrgr/tunetrail/internal/cfg"

// settingsOperations supplies cfg operations to synthetic configuration stores.
type settingsOperations struct{}

// TOMLKey returns the managed configuration location.
func (settingsOperations) TOMLKey(name string) (string, bool) { return cfg.TOMLKey(name) }

// CurrentName returns the current environment alias.
func (settingsOperations) CurrentName(name string) string { return cfg.CurrentName(name) }

// ValidateSubsonicDraft validates a connection draft without publishing it.
func (settingsOperations) ValidateSubsonicDraft(raw, params string) (string, error) {
	return cfg.ValidateSubsonicDraft(raw, params)
}

// EnrichmentSettings converts managed values into registry settings.
func (settingsOperations) EnrichmentSettings(values map[string]string) []cfg.EnrichmentProviderSetting {
	return cfg.EnrichmentSettings(values)
}
