// Package settings defines the configuration contracts shared by adapters and the UI.
package settings

import "errors"

// Origin describes the source of an effective configuration value.
type Origin string

const (
	OriginDefault     Origin = "default"
	OriginTOML        Origin = "toml"
	OriginFile        Origin = "file"
	OriginEnvironment Origin = "environment"
)

var (
	ErrSettingsConflict          = errors.New("configuration revision conflict")
	ErrSettingsOverridden        = errors.New("configuration field controlled by environment")
	ErrInvalidSettings           = errors.New("invalid configuration")
	ErrUnsupportedSettingsFormat = errors.New("configuration format cannot be edited without losing text")
	ErrSettingsReadOnly          = errors.New("configuration file is read-only")
	ErrSettingsPath              = errors.New("configuration path is not a regular file")
	ErrSettingsDurability        = errors.New("configuration published but durability is uncertain")
)

// SettingsSnapshot describes persisted, currently effective and startup values.
type SettingsSnapshot struct {
	Revision     string
	Exists       bool
	Saved        map[string]string
	Effective    map[string]string
	Active       map[string]string
	Origins      map[string]Origin
	SavedOrigins map[string]Origin
	Overridden   []string
	// Sources names the environment variable that overrides each key, e.g.
	// TUNETRAIL_LOG_LEVEL or KOITO_DISABLE_DEEZER_FILE (ISSUE-111).
	Sources         map[string]string
	RestartRequired bool
}

// EnrichmentProviderSetting is the effective switch and order mirrored into the registry.
type EnrichmentProviderSetting struct {
	ID       string
	Enabled  bool
	Priority int
	// HistoryEnabled and GlobalEnabled are optional only for legacy configuration callers.
	HistoryEnabled *bool
	GlobalEnabled  *bool
}

// Configuration keys retain their canonical identifiers.
const (
	RelayAllowHTTPKey             = "RELAY_ALLOW_HTTP"
	RelayAllowPrivateKey          = "RELAY_ALLOW_PRIVATE_NETWORK"
	LOG_LEVEL_ENV                 = "KOITO_LOG_LEVEL"
	SHOW_NEWS_ENV                 = "TUNETRAIL_SHOW_NEWS"
	CHECK_UPDATES_ENV             = "TUNETRAIL_CHECK_UPDATES"
	ENABLE_STRUCTURED_LOGGING_ENV = "KOITO_ENABLE_STRUCTURED_LOGGING"
	MUSICBRAINZ_URL_ENV           = "KOITO_MUSICBRAINZ_URL"
	MUSICBRAINZ_RATE_LIMIT_ENV    = "KOITO_MUSICBRAINZ_RATE_LIMIT"
	DISABLE_MUSICBRAINZ_ENV       = "KOITO_DISABLE_MUSICBRAINZ"
	DISABLE_DEEZER_ENV            = "KOITO_DISABLE_DEEZER"
	DISABLE_COVER_ART_ARCHIVE_ENV = "KOITO_DISABLE_COVER_ART_ARCHIVE"
	LASTFM_API_KEY_ENV            = "KOITO_LASTFM_API_KEY"
	SUBSONIC_URL_ENV              = "KOITO_SUBSONIC_URL"
	SUBSONIC_PARAMS_ENV           = "KOITO_SUBSONIC_PARAMS"
	FORCE_TZ                      = "KOITO_FORCE_TZ"
	ProjectURL                    = "https://github.com/ebrgr/tunetrail"
)
