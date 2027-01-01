package cfg

// Environment variable names: TUNETRAIL_* with KOITO_* as a deprecated fallback
// (ISSUE-111, phase B1). The constants in cfg.go keep their KOITO_* values as
// internal canonical keys, so upstream merges touching cfg.go stay simple; the
// external TUNETRAIL_* name is derived by replacing the prefix.
//
// Precedence for a key K, for each prefix P in {TUNETRAIL, KOITO}: P_K when not
// empty, otherwise P_K_FILE (trimmed) when its name is set. Then:
//
//	TUNETRAIL only          -> TUNETRAIL value
//	KOITO only              -> KOITO value + deprecation notice (rename)
//	both, same value        -> TUNETRAIL value + deprecation notice (remove old)
//	both, different values  -> startup error naming both variables, never values
//	unreadable _FILE        -> startup error, even if the other prefix resolves

import (
	"fmt"
	"os"
	"sort"
	"strings"
)

const (
	legacyPrefix  = "KOITO_"
	currentPrefix = "TUNETRAIL_"
)

// aliasedKeys are the active settings that also accept the TUNETRAIL_* name.
// WEB_UI_ENV and DATABASE_URL_ENV only reject obsolete values and SQLITE_ENABLED
// only warns: they keep the KOITO_* name.
var aliasedKeys = []string{
	BIND_ADDR_ENV, LISTEN_PORT_ENV, ENABLE_STRUCTURED_LOGGING_ENV, LOG_LEVEL_ENV,
	MUSICBRAINZ_URL_ENV, MUSICBRAINZ_RATE_LIMIT_ENV, CONFIG_DIR_ENV, DEFAULT_USERNAME_ENV,
	DEFAULT_PASSWORD_ENV, DEFAULT_THEME_ENV, DISABLE_DEEZER_ENV,
	DISABLE_COVER_ART_ARCHIVE_ENV, DISABLE_MUSICBRAINZ_ENV, SUBSONIC_URL_ENV,
	SUBSONIC_PARAMS_ENV, LASTFM_API_KEY_ENV, SKIP_IMPORT_ENV,
	CORS_ORIGINS_ENV, DISABLE_RATE_LIMIT_ENV, THROTTLE_IMPORTS_MS,
	IMPORT_BEFORE_UNIX_ENV, IMPORT_AFTER_UNIX_ENV,
	FORCE_TZ, BACKFILL_MEDIA_ON_STARTUP_ENV,
}

// removedLoginGateNames are the names the removed LOGIN_GATE setting accepted
// (ISSUE-197): both prefixes and their _FILE forms. They are not aliased keys
// anymore, so defining one can never fail startup; see removedVariableNotices.
var removedLoginGateNames = []string{
	"TUNETRAIL_LOGIN_GATE", "KOITO_LOGIN_GATE",
	"TUNETRAIL_LOGIN_GATE_FILE", "KOITO_LOGIN_GATE_FILE",
}

// removedRelayNames are the names the removed environment relay accepted (ISSUE-255): both prefixes
// and their _FILE forms. Relay destinations are configured per profile in the administration.
var removedRelayNames = func() []string {
	var names []string
	for _, setting := range []string{"ENABLE_LBZ_RELAY", "LBZ_RELAY_URL", "LBZ_RELAY_TOKEN"} {
		for _, prefix := range []string{currentPrefix, legacyPrefix} {
			names = append(names, prefix+setting, prefix+setting+"_FILE")
		}
	}
	return names
}()

// removedArtistSeparatorNames are the names of the setting that split guests out of the artist name of a
// playing-now notice (#152). Notices follow the rules of listens, which keep the text whole.
var removedArtistSeparatorNames = []string{
	"TUNETRAIL_ARTIST_SEPARATORS_REGEX", "KOITO_ARTIST_SEPARATORS_REGEX",
	"TUNETRAIL_ARTIST_SEPARATORS_REGEX_FILE", "KOITO_ARTIST_SEPARATORS_REGEX_FILE",
}

// removedImportImageNames are the names of the setting that promised to download images during imports
// (#155). Nothing ever read its value to decide whether to look for an image.
var removedImportImageNames = []string{
	"TUNETRAIL_FETCH_IMAGES_DURING_IMPORT", "KOITO_FETCH_IMAGES_DURING_IMPORT",
	"TUNETRAIL_FETCH_IMAGES_DURING_IMPORT_FILE", "KOITO_FETCH_IMAGES_DURING_IMPORT_FILE",
}

// removedVariableNotices reports removed variables that are still defined, so
// operators see why the setting no longer applies. It checks presence only and
// never reads the value: conflicting prefixes and unreadable _FILE paths must
// not stop startup for a setting that is already gone (ISSUE-197, ISSUE-255).
func removedVariableNotices(getenv func(string) string) []string {
	var notices []string
	for _, removed := range []struct {
		names  []string
		advice string
	}{
		{removedLoginGateNames, "use the profile's \"Require login to view listens\" option instead"},
		{removedRelayNames, "configure the relay in the profile settings and allow the destination there"},
		{removedArtistSeparatorNames, "artist names are no longer split; let the player send a list of artists instead"},
		{removedImportImageNames, "it had no effect and can be deleted"},
	} {
		var set []string
		for _, name := range removed.names {
			if getenv(name) != "" {
				set = append(set, name)
			}
		}
		if len(set) > 0 {
			notices = append(notices, fmt.Sprintf("The removed setting %s is still defined and will be ignored; %s", strings.Join(set, ", "), removed.advice))
		}
	}
	return notices
}

var aliased = func() map[string]bool {
	m := make(map[string]bool, len(aliasedKeys))
	for _, k := range aliasedKeys {
		m[k] = true
	}
	return m
}()

// CurrentName returns the TUNETRAIL_* name of a canonical KOITO_* key, or the key
// itself when it has no alias.
func CurrentName(key string) string {
	if !aliased[key] {
		return key
	}
	return currentPrefix + strings.TrimPrefix(key, legacyPrefix)
}

// EnvironmentNames lists every variable name the configuration reads, in both
// prefixes and with _FILE variants, so tests can clear them from the environment.
// Removed settings stay listed for the same reason: their presence is still
// checked for the startup notice, under their literal names (ISSUE-197).
func EnvironmentNames() []string {
	keys := append([]string{WEB_UI_ENV, DATABASE_URL_ENV, SQLITE_ENABLED, TRUSTED_PROXIES_ENV}, aliasedKeys...)
	for k := range managedDefaults {
		if strings.HasPrefix(k, "TUNETRAIL_ENRICHMENT_") {
			keys = append(keys, k)
		}
	}
	var names []string
	for _, k := range keys {
		for _, name := range []string{k, CurrentName(k)} {
			names = append(names, name, name+"_FILE")
		}
	}
	names = append(names, removedLoginGateNames...)
	names = append(names, removedRelayNames...)
	names = append(names, removedArtistSeparatorNames...)
	names = append(names, removedImportImageNames...)
	sort.Strings(names)
	out := names[:0]
	for i, n := range names {
		if i == 0 || n != names[i-1] {
			out = append(out, n)
		}
	}
	return out
}

// prefixedValue is one prefix's view of a key.
type prefixedValue struct {
	value, source string
	origin        Origin
	present       bool
}

// readPrefixed reads NAME, then NAME_FILE, keeping empty file content distinct
// from a missing variable. Errors name the variable, never its content.
func readPrefixed(getenv func(string) string, name string) (prefixedValue, error) {
	if value := getenv(name); value != "" {
		return prefixedValue{value: value, source: name, origin: OriginEnvironment, present: true}, nil
	}
	filename := getenv(name + "_FILE")
	if filename == "" {
		return prefixedValue{origin: OriginDefault}, nil
	}
	data, err := os.ReadFile(filename) //nolint:gosec // the operator names this file in the environment
	if err != nil {
		return prefixedValue{source: name + "_FILE", origin: OriginFile, present: true}, fmt.Errorf("cannot read %s_FILE: %w", name, err)
	}
	return prefixedValue{value: strings.TrimSpace(string(data)), source: name + "_FILE", origin: OriginFile, present: true}, nil
}

// resolveEnv applies the precedence table above to one canonical key and
// returns the effective value, the variable name that supplied it and an
// optional deprecation notice.
func resolveEnv(getenv func(string) string, key string) (envValue, string, error) {
	if !aliased[key] {
		v, err := readPrefixed(getenv, key)
		return envValue{value: v.value, origin: v.origin, source: v.source}, "", err
	}
	current, errCurrent := readPrefixed(getenv, CurrentName(key))
	legacy, errLegacy := readPrefixed(getenv, key)
	// Fail closed: an unreadable file is an error even if the other prefix resolves.
	if errCurrent != nil {
		return envValue{origin: current.origin, source: current.source}, "", errCurrent
	}
	if errLegacy != nil {
		return envValue{origin: legacy.origin, source: legacy.source}, "", errLegacy
	}
	switch {
	case current.present && legacy.present && current.value != legacy.value:
		return envValue{}, "", fmt.Errorf("conflicting configuration: %s and %s differ; remove %s", current.source, legacy.source, legacy.source)
	case current.present && legacy.present:
		return envValue{value: current.value, origin: current.origin, source: current.source},
			fmt.Sprintf("%s duplicates %s; remove the deprecated %s", legacy.source, current.source, legacy.source), nil
	case current.present:
		return envValue{value: current.value, origin: current.origin, source: current.source}, "", nil
	case legacy.present:
		return envValue{value: legacy.value, origin: legacy.origin, source: legacy.source},
			fmt.Sprintf("%s is deprecated; rename it to %s", legacy.source, strings.Replace(legacy.source, legacyPrefix, currentPrefix, 1)), nil
	}
	return envValue{origin: OriginDefault}, "", nil
}
