package cfg

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/ebrgr/tunetrail/internal/settings"
)

// Origin preserves the source contract for existing callers.
type Origin = settings.Origin

const (
	OriginDefault     = settings.OriginDefault
	OriginTOML        = settings.OriginTOML
	OriginFile        = settings.OriginFile
	OriginEnvironment = settings.OriginEnvironment
)

// Document retains the original bytes so future editing can preserve comments.
type Document struct {
	Path    string
	Raw     []byte
	Present bool
	Origins map[string]Origin
}

type tomlDocument struct {
	Interface struct {
		ShowNews     *bool `toml:"show_news"`
		CheckUpdates *bool `toml:"check_updates"`
	} `toml:"interface"`
	Version *int `toml:"schema_version"`
	Logging struct {
		Level      *string `toml:"level"`
		Structured *bool   `toml:"structured"`
	} `toml:"logging"`
	MusicBrainz struct {
		URL       *string `toml:"url"`
		RateLimit *int    `toml:"rate_limit"`
		Disabled  *bool   `toml:"disabled"`
	} `toml:"musicbrainz"`
	Images struct {
		DisableDeezer *bool   `toml:"disable_deezer"`
		DisableCAA    *bool   `toml:"disable_cover_art_archive"`
		LastFMKey     *string `toml:"lastfm_api_key"`
	} `toml:"images"`
	Subsonic struct {
		URL    *string `toml:"url"`
		Params *string `toml:"params"`
	} `toml:"subsonic"`
	Relay struct {
		AllowHTTP    *bool `toml:"allow_http"`
		AllowPrivate *bool `toml:"allow_private_network"`
	} `toml:"relay"`
	Enrichment struct {
		ListenbrainzPerMinute *int  `toml:"listenbrainz_per_minute"`
		MusicbrainzPerMinute  *int  `toml:"musicbrainz_per_minute"`
		NavidromePerMinute    *int  `toml:"navidrome_per_minute"`
		Enabled               *bool `toml:"enabled"`
		HistoryEnabled        *bool `toml:"history_enabled"`
		NavidromeEnabled      *bool `toml:"navidrome_enabled"`
		NavidromePriority     *int  `toml:"navidrome_priority"`
		NavidromeRate         *int  `toml:"navidrome_rate"`
		NavidromeTimeout      *int  `toml:"navidrome_timeout"`
		MusicbrainzEnabled    *bool `toml:"musicbrainz_enabled"`
		MusicbrainzPriority   *int  `toml:"musicbrainz_priority"`
		MusicbrainzRate       *int  `toml:"musicbrainz_rate"`
		MusicbrainzTimeout    *int  `toml:"musicbrainz_timeout"`
		ListenbrainzEnabled   *bool `toml:"listenbrainz_enabled"`
		ListenbrainzPriority  *int  `toml:"listenbrainz_priority"`
		ListenbrainzRate      *int  `toml:"listenbrainz_rate"`
		ListenbrainzTimeout   *int  `toml:"listenbrainz_timeout"`
	} `toml:"enrichment"`
	Time struct {
		ForceTZ *string `toml:"force_tz"`
	} `toml:"time"`
}

var managedDefaults = map[string]string{
	SHOW_NEWS_ENV:                                  "true",
	CHECK_UPDATES_ENV:                              "true",
	ENABLE_STRUCTURED_LOGGING_ENV:                  "false",
	"TUNETRAIL_ENRICHMENT_LISTENBRAINZ_PER_MINUTE": "60",
	"TUNETRAIL_ENRICHMENT_MUSICBRAINZ_PER_MINUTE":  "60",
	"TUNETRAIL_ENRICHMENT_NAVIDROME_PER_MINUTE":    "60",
	"TUNETRAIL_ENRICHMENT_ENABLED":                 "true",
	"TUNETRAIL_ENRICHMENT_HISTORY_ENABLED":         "true",
	"TUNETRAIL_ENRICHMENT_NAVIDROME_ENABLED":       "true",
	"TUNETRAIL_ENRICHMENT_NAVIDROME_PRIORITY":      "100",
	"TUNETRAIL_ENRICHMENT_NAVIDROME_RATE":          "1",
	"TUNETRAIL_ENRICHMENT_NAVIDROME_TIMEOUT":       "5",
	"TUNETRAIL_ENRICHMENT_MUSICBRAINZ_ENABLED":     "true",
	"TUNETRAIL_ENRICHMENT_MUSICBRAINZ_PRIORITY":    "150",
	"TUNETRAIL_ENRICHMENT_MUSICBRAINZ_RATE":        "0",
	"TUNETRAIL_ENRICHMENT_MUSICBRAINZ_TIMEOUT":     "20",
	"TUNETRAIL_ENRICHMENT_LISTENBRAINZ_ENABLED":    "true",
	"TUNETRAIL_ENRICHMENT_LISTENBRAINZ_PRIORITY":   "200",
	"TUNETRAIL_ENRICHMENT_LISTENBRAINZ_RATE":       "1",
	"TUNETRAIL_ENRICHMENT_LISTENBRAINZ_TIMEOUT":    "5",

	LOG_LEVEL_ENV: "info", MUSICBRAINZ_URL_ENV: defaultMusicBrainzUrl,
	MUSICBRAINZ_RATE_LIMIT_ENV: "1", DISABLE_MUSICBRAINZ_ENV: "false",
	DISABLE_DEEZER_ENV: "false", DISABLE_COVER_ART_ARCHIVE_ENV: "false",
	LASTFM_API_KEY_ENV: "", SUBSONIC_URL_ENV: "", SUBSONIC_PARAMS_ENV: "", FORCE_TZ: "", RelayAllowHTTPKey: "false", RelayAllowPrivateKey: "false",
}

// envReader keeps empty _FILE content distinct from a missing option.
type envValue struct {
	value  string
	origin Origin
	source string // variable actually used, e.g. TUNETRAIL_LOG_LEVEL or KOITO_X_FILE (ISSUE-111)
}
type envReader struct {
	getenv  func(string) string
	err     error
	cache   map[string]envValue
	notices []string // deprecation notices, reported once by Load
}

// get snapshots each source once to keep discovery and loading consistent.
func (r *envReader) get(key string) (string, Origin) {
	if key == RelayAllowHTTPKey || key == RelayAllowPrivateKey {
		return "", OriginDefault
	}

	if value, ok := r.cache[key]; ok {
		return value.value, value.origin
	}
	if r.cache == nil {
		r.cache = make(map[string]envValue)
	}
	// TUNETRAIL_* and KOITO_* are resolved together (env_alias.go, ISSUE-111).
	result, notice, err := resolveEnv(r.getenv, key)
	if err != nil && r.err == nil {
		r.err = err
	}
	if notice != "" {
		r.notices = append(r.notices, notice)
	}
	// Normalize this legacy environment switch before strict TOML validation and UI snapshots.
	if key == ENABLE_STRUCTURED_LOGGING_ENV && result.origin != OriginDefault {
		result.value = strconv.FormatBool(parseBool(result.value))
	}
	r.cache[key] = result
	return result.value, result.origin
}

// source returns the variable name that supplied key, after get resolved it.
func (r *envReader) source(key string) string {
	return r.cache[key].source
}

func readTOML(path string) (*tomlDocument, []byte, bool, error) {
	// Share bounded regular-file reading with the persistence service.
	raw, present, err := readRawSettings(path)
	if err != nil {
		return nil, nil, false, fmt.Errorf("read conf.toml: %w", err)
	}
	if !present {
		return nil, nil, false, nil
	}
	parsed, err := decodeTOML(raw)
	if err != nil {
		return nil, nil, false, err
	}
	return parsed, raw, true, nil
}

// decodeTOML validates a document without altering its original bytes.
func decodeTOML(raw []byte) (*tomlDocument, error) {
	if len(raw) > 64<<10 {
		return nil, fmt.Errorf("conf.toml exceeds 64 KiB")
	}
	var doc tomlDocument
	md, err := toml.Decode(string(raw), &doc)
	if err != nil {
		return nil, fmt.Errorf("invalid conf.toml: %w", err)
	}
	if doc.Version == nil || *doc.Version != 1 {
		return nil, fmt.Errorf("conf.toml: unsupported or missing schema_version")
	}
	if unknown := md.Undecoded(); len(unknown) != 0 {
		return nil, fmt.Errorf("conf.toml: unknown option %s", unknown[0])
	}
	return &doc, nil
}

// documentValues extracts only explicitly provided TOML fields.
func documentValues(d *tomlDocument) map[string]string {
	out := make(map[string]string)
	putString := func(k string, v *string) {
		if v != nil {
			out[k] = *v
		}
	}
	putBool := func(k string, v *bool) {
		if v != nil {
			out[k] = strconv.FormatBool(*v)
		}
	}
	if d.Enrichment.NavidromePerMinute != nil {
		out["TUNETRAIL_ENRICHMENT_NAVIDROME_PER_MINUTE"] = strconv.Itoa(*d.Enrichment.NavidromePerMinute)
	}
	if d.Enrichment.MusicbrainzPerMinute != nil {
		out["TUNETRAIL_ENRICHMENT_MUSICBRAINZ_PER_MINUTE"] = strconv.Itoa(*d.Enrichment.MusicbrainzPerMinute)
	}
	if d.Enrichment.ListenbrainzPerMinute != nil {
		out["TUNETRAIL_ENRICHMENT_LISTENBRAINZ_PER_MINUTE"] = strconv.Itoa(*d.Enrichment.ListenbrainzPerMinute)
	}
	putBool("TUNETRAIL_ENRICHMENT_ENABLED", d.Enrichment.Enabled)
	putBool("TUNETRAIL_ENRICHMENT_HISTORY_ENABLED", d.Enrichment.HistoryEnabled)
	putBool("TUNETRAIL_ENRICHMENT_NAVIDROME_ENABLED", d.Enrichment.NavidromeEnabled)
	if d.Enrichment.NavidromePriority != nil {
		out["TUNETRAIL_ENRICHMENT_NAVIDROME_PRIORITY"] = strconv.Itoa(*d.Enrichment.NavidromePriority)
	}
	if d.Enrichment.NavidromeRate != nil {
		out["TUNETRAIL_ENRICHMENT_NAVIDROME_RATE"] = strconv.Itoa(*d.Enrichment.NavidromeRate)
	}
	if d.Enrichment.NavidromeTimeout != nil {
		out["TUNETRAIL_ENRICHMENT_NAVIDROME_TIMEOUT"] = strconv.Itoa(*d.Enrichment.NavidromeTimeout)
	}
	putBool("TUNETRAIL_ENRICHMENT_MUSICBRAINZ_ENABLED", d.Enrichment.MusicbrainzEnabled)
	if d.Enrichment.MusicbrainzPriority != nil {
		out["TUNETRAIL_ENRICHMENT_MUSICBRAINZ_PRIORITY"] = strconv.Itoa(*d.Enrichment.MusicbrainzPriority)
	}
	if d.Enrichment.MusicbrainzRate != nil {
		out["TUNETRAIL_ENRICHMENT_MUSICBRAINZ_RATE"] = strconv.Itoa(*d.Enrichment.MusicbrainzRate)
	}
	if d.Enrichment.MusicbrainzTimeout != nil {
		out["TUNETRAIL_ENRICHMENT_MUSICBRAINZ_TIMEOUT"] = strconv.Itoa(*d.Enrichment.MusicbrainzTimeout)
	}
	putBool("TUNETRAIL_ENRICHMENT_LISTENBRAINZ_ENABLED", d.Enrichment.ListenbrainzEnabled)
	if d.Enrichment.ListenbrainzPriority != nil {
		out["TUNETRAIL_ENRICHMENT_LISTENBRAINZ_PRIORITY"] = strconv.Itoa(*d.Enrichment.ListenbrainzPriority)
	}
	if d.Enrichment.ListenbrainzRate != nil {
		out["TUNETRAIL_ENRICHMENT_LISTENBRAINZ_RATE"] = strconv.Itoa(*d.Enrichment.ListenbrainzRate)
	}
	if d.Enrichment.ListenbrainzTimeout != nil {
		out["TUNETRAIL_ENRICHMENT_LISTENBRAINZ_TIMEOUT"] = strconv.Itoa(*d.Enrichment.ListenbrainzTimeout)
	}
	// The optional pointer distinguishes an absent key from an explicit false.
	putBool(SHOW_NEWS_ENV, d.Interface.ShowNews)
	putBool(CHECK_UPDATES_ENV, d.Interface.CheckUpdates)
	putString(LOG_LEVEL_ENV, d.Logging.Level)
	// Structured logging is a startup setting with the same precedence as the log level.
	putBool(ENABLE_STRUCTURED_LOGGING_ENV, d.Logging.Structured)
	putString(MUSICBRAINZ_URL_ENV, d.MusicBrainz.URL)
	if d.MusicBrainz.RateLimit != nil {
		out[MUSICBRAINZ_RATE_LIMIT_ENV] = strconv.Itoa(*d.MusicBrainz.RateLimit)
	}
	putBool(DISABLE_MUSICBRAINZ_ENV, d.MusicBrainz.Disabled)
	putBool(DISABLE_DEEZER_ENV, d.Images.DisableDeezer)
	putBool(DISABLE_COVER_ART_ARCHIVE_ENV, d.Images.DisableCAA)
	putString(LASTFM_API_KEY_ENV, d.Images.LastFMKey)
	putString(SUBSONIC_URL_ENV, d.Subsonic.URL)
	putString(SUBSONIC_PARAMS_ENV, d.Subsonic.Params)
	putString(FORCE_TZ, d.Time.ForceTZ)
	putBool(RelayAllowHTTPKey, d.Relay.AllowHTTP)
	putBool(RelayAllowPrivateKey, d.Relay.AllowPrivate)
	return out
}

func baseURL(value, name string) (string, error) {
	u, err := url.Parse(value)
	if err != nil || u == nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" {
		return "", fmt.Errorf("%s must be an HTTP(S) base URL without userinfo, query or fragment", name)
	}
	return strings.TrimRight(value, "/"), nil
}

// validateEnrichment checks all enrichment scalars, including environment overrides.
func validateEnrichment(v map[string]string) error {
	if n, e := strconv.Atoi(v["TUNETRAIL_ENRICHMENT_LISTENBRAINZ_PER_MINUTE"]); e != nil || n < 1 || n > 6000 {
		return fmt.Errorf("enrichment.listenbrainz_per_minute must be between 1 and 6000")
	}
	if n, e := strconv.Atoi(v["TUNETRAIL_ENRICHMENT_MUSICBRAINZ_PER_MINUTE"]); e != nil || n < 1 || n > 6000 {
		return fmt.Errorf("enrichment.musicbrainz_per_minute must be between 1 and 6000")
	}
	if n, e := strconv.Atoi(v["TUNETRAIL_ENRICHMENT_NAVIDROME_PER_MINUTE"]); e != nil || n < 1 || n > 6000 {
		return fmt.Errorf("enrichment.navidrome_per_minute must be between 1 and 6000")
	}
	if v["TUNETRAIL_ENRICHMENT_HISTORY_ENABLED"] != "true" && v["TUNETRAIL_ENRICHMENT_HISTORY_ENABLED"] != "false" {
		return fmt.Errorf("enrichment.history_enabled must be true or false")
	}
	if v["TUNETRAIL_ENRICHMENT_ENABLED"] != "true" && v["TUNETRAIL_ENRICHMENT_ENABLED"] != "false" {
		return fmt.Errorf("enrichment.enabled must be true or false")
	}
	if v["TUNETRAIL_ENRICHMENT_NAVIDROME_ENABLED"] != "true" && v["TUNETRAIL_ENRICHMENT_NAVIDROME_ENABLED"] != "false" {
		return fmt.Errorf("enrichment.navidrome_enabled must be true or false")
	}
	if n, e := strconv.Atoi(v["TUNETRAIL_ENRICHMENT_NAVIDROME_PRIORITY"]); e != nil || n < 0 || n > 1000000 {
		return fmt.Errorf("invalid enrichment.navidrome_priority")
	}
	if n, e := strconv.Atoi(v["TUNETRAIL_ENRICHMENT_NAVIDROME_RATE"]); e != nil || n < 1 || n > 100 {
		return fmt.Errorf("invalid enrichment.navidrome_rate")
	}
	if n, e := strconv.Atoi(v["TUNETRAIL_ENRICHMENT_NAVIDROME_TIMEOUT"]); e != nil || n < 1 || n > 60 {
		return fmt.Errorf("invalid enrichment.navidrome_timeout")
	}
	if v["TUNETRAIL_ENRICHMENT_MUSICBRAINZ_ENABLED"] != "true" && v["TUNETRAIL_ENRICHMENT_MUSICBRAINZ_ENABLED"] != "false" {
		return fmt.Errorf("enrichment.musicbrainz_enabled must be true or false")
	}
	if n, e := strconv.Atoi(v["TUNETRAIL_ENRICHMENT_MUSICBRAINZ_PRIORITY"]); e != nil || n < 0 || n > 1000000 {
		return fmt.Errorf("invalid enrichment.musicbrainz_priority")
	}
	if n, e := strconv.Atoi(v["TUNETRAIL_ENRICHMENT_MUSICBRAINZ_RATE"]); e != nil || n < 0 || n > 100 {
		return fmt.Errorf("invalid enrichment.musicbrainz_rate")
	}
	if n, e := strconv.Atoi(v["TUNETRAIL_ENRICHMENT_MUSICBRAINZ_TIMEOUT"]); e != nil || n < 1 || n > 60 {
		return fmt.Errorf("invalid enrichment.musicbrainz_timeout")
	}
	if v["TUNETRAIL_ENRICHMENT_LISTENBRAINZ_ENABLED"] != "true" && v["TUNETRAIL_ENRICHMENT_LISTENBRAINZ_ENABLED"] != "false" {
		return fmt.Errorf("enrichment.listenbrainz_enabled must be true or false")
	}
	if n, e := strconv.Atoi(v["TUNETRAIL_ENRICHMENT_LISTENBRAINZ_PRIORITY"]); e != nil || n < 0 || n > 1000000 {
		return fmt.Errorf("invalid enrichment.listenbrainz_priority")
	}
	if n, e := strconv.Atoi(v["TUNETRAIL_ENRICHMENT_LISTENBRAINZ_RATE"]); e != nil || n < 1 || n > 100 {
		return fmt.Errorf("invalid enrichment.listenbrainz_rate")
	}
	if n, e := strconv.Atoi(v["TUNETRAIL_ENRICHMENT_LISTENBRAINZ_TIMEOUT"]); e != nil || n < 1 || n > 60 {
		return fmt.Errorf("invalid enrichment.listenbrainz_timeout")
	}
	return nil
}

// validateManaged validates and normalizes a complete managed configuration.
func validateManaged(v map[string]string) error {
	if err := validateEnrichment(v); err != nil {
		return err
	}
	switch v[LOG_LEVEL_ENV] {
	case "trace", "debug", "info", "warn", "error", "fatal":
	default:
		return fmt.Errorf("invalid logging.level")
	}
	var err error
	v[MUSICBRAINZ_URL_ENV], err = baseURL(v[MUSICBRAINZ_URL_ENV], "musicbrainz.url")
	if err != nil {
		return err
	}
	rate, err := strconv.Atoi(v[MUSICBRAINZ_RATE_LIMIT_ENV])
	if err != nil || rate < 1 {
		return fmt.Errorf("musicbrainz.rate_limit must be a positive integer")
	}
	u, _ := url.Parse(v[MUSICBRAINZ_URL_ENV])
	port := u.Port()
	if strings.EqualFold(u.Hostname(), "musicbrainz.org") && (port == "" || (u.Scheme == "https" && port == "443") || (u.Scheme == "http" && port == "80")) && rate != 1 {
		return fmt.Errorf("official MusicBrainz requires rate_limit 1")
	}
	for _, key := range []string{ENABLE_STRUCTURED_LOGGING_ENV, SHOW_NEWS_ENV, CHECK_UPDATES_ENV, DISABLE_MUSICBRAINZ_ENV, DISABLE_DEEZER_ENV, DISABLE_COVER_ART_ARCHIVE_ENV, RelayAllowHTTPKey, RelayAllowPrivateKey} {
		if v[key] != "true" && v[key] != "false" {
			return fmt.Errorf("%s must be true or false", key)
		}
	}
	// Half of the pair stays as written, so Server configuration can show it; Subsonic is off meanwhile (#154).
	if !incompleteSubsonic(v[SUBSONIC_URL_ENV], v[SUBSONIC_PARAMS_ENV]) {
		v[SUBSONIC_URL_ENV], err = validateSubsonic(v[SUBSONIC_URL_ENV], v[SUBSONIC_PARAMS_ENV])
		if err != nil {
			return err
		}
	}
	if tz := v[FORCE_TZ]; tz != "" {
		if _, err := time.LoadLocation(tz); err != nil {
			return fmt.Errorf("invalid time.force_tz")
		}
	}
	return nil
}

// errSubsonicPair refuses to save half of the Subsonic settings. Startup only warns about it (#154).
var errSubsonicPair = errors.New("subsonic.url and subsonic.params must both be set or empty")

// incompleteSubsonic reports that only one of the two Subsonic settings is present. Subsonic is an
// optional source, so this turns it off instead of stopping the server (#154).
func incompleteSubsonic(rawURL, params string) bool { return (rawURL == "") != (params == "") }

// subsonicNotice names the missing setting for the startup log, without the value of the other one.
// It is empty when the pair is complete or absent (#154).
func subsonicNotice(rawURL, params string) string {
	if !incompleteSubsonic(rawURL, params) {
		return ""
	}
	present, missing := CurrentName(SUBSONIC_URL_ENV)+" (subsonic.url)", CurrentName(SUBSONIC_PARAMS_ENV)+" (subsonic.params)"
	if rawURL == "" {
		present, missing = missing, present
	}
	return fmt.Sprintf("Navidrome/Subsonic is off: %s is set, but %s is missing; set both to use it", present, missing)
}

// validateSubsonicPair refuses settings that can never work and returns the normalized base URL.
// Environment-only installations use it alone: their parameters may carry v, c and f copied from a
// browser request, which the clients replace (#100).
func validateSubsonicPair(rawURL, params string) (string, error) {
	if incompleteSubsonic(rawURL, params) {
		return "", errSubsonicPair
	}
	if rawURL == "" {
		return "", nil
	}
	base, err := baseURL(rawURL, "subsonic.url")
	if err != nil {
		return "", err
	}
	if _, err := url.ParseQuery(params); err != nil {
		return "", fmt.Errorf("invalid subsonic.params")
	}
	return base, nil
}

// validateSubsonic also applies the stricter parameter rules of the managed settings: an API key
// alone, or u with p or t+s (#97).
func validateSubsonic(rawURL, params string) (string, error) {
	base, err := validateSubsonicPair(rawURL, params)
	if err != nil || base == "" {
		return "", err
	}
	// The clients accept a leading "?", so a pasted query string is accepted here too (#97).
	q, err := url.ParseQuery(strings.TrimPrefix(params, "?"))
	if err != nil {
		return "", fmt.Errorf("invalid subsonic.params")
	}
	for k, values := range q {
		// Preserve non-reserved provider extensions while rejecting ambiguous query fields.
		switch strings.ToLower(k) {
		case "f", "v", "c", "query", "id", "artistcount", "songcount", "albumcount":
			return "", fmt.Errorf("invalid subsonic.params")
		}
		if k == "" || len(values) != 1 || values[0] == "" {
			return "", fmt.Errorf("invalid subsonic.params")
		}
	}
	if q.Has("apiKey") {
		// OpenSubsonic servers refuse a key sent together with another authentication (error 43).
		if q.Has("u") || q.Has("p") || q.Has("t") || q.Has("s") {
			return "", fmt.Errorf("subsonic.params must use apiKey alone, without u, p, t or s")
		}
		return base, nil
	}
	if q.Get("u") == "" || !((q.Get("p") != "" && q.Get("t") == "" && q.Get("s") == "") || (q.Get("p") == "" && q.Get("t") != "" && q.Get("s") != "")) {
		return "", fmt.Errorf("subsonic.params requires apiKey, or u and either p or t+s")
	}
	return base, nil
}

// prepareTOML loads both the stored and effective configurations without writing files.
func prepareTOML(r *envReader) (*Document, map[string]string, error) {
	dir, _ := r.get(CONFIG_DIR_ENV)
	if r.err != nil {
		return nil, nil, r.err
	}
	if dir == "" {
		dir = DefaultConfigDir
	}
	path := filepath.Join(dir, "conf.toml")
	parsed, raw, present, err := readTOML(path)
	if err != nil {
		return nil, nil, err
	}
	doc := &Document{Path: path, Raw: raw, Present: present, Origins: make(map[string]Origin)}
	if !present {
		for k := range managedDefaults {
			_, source := r.get(k)
			if r.err != nil {
				return nil, nil, r.err
			}
			doc.Origins[k] = source
		}
		// Validate enrichment overrides even when no TOML exists, including empty _FILE values.
		values := make(map[string]string, len(managedDefaults))
		maps.Copy(values, managedDefaults)
		for k := range values {
			if strings.HasPrefix(k, "TUNETRAIL_ENRICHMENT_") {
				value, origin := r.get(k)
				if origin != OriginDefault {
					values[k] = value
				}
			}
		}
		if err := validateManaged(values); err != nil {
			return nil, nil, fmt.Errorf("effective configuration: %w", err)
		}
		return doc, nil, nil
	}
	stored := make(map[string]string, len(managedDefaults))
	for k, v := range managedDefaults {
		stored[k] = v
		doc.Origins[k] = OriginDefault
	}
	for k, v := range documentValues(parsed) {
		stored[k] = v
		doc.Origins[k] = OriginTOML
	}
	if err := validateManaged(stored); err != nil {
		return nil, nil, fmt.Errorf("conf.toml: %w", err)
	}
	effective := make(map[string]string, len(stored))
	maps.Copy(effective, stored)
	for k := range managedDefaults {
		value, source := r.get(k)
		if r.err != nil {
			return nil, nil, r.err
		}
		if source != OriginDefault {
			effective[k] = value
			doc.Origins[k] = source
		}
	}
	if err := validateManaged(effective); err != nil {
		return nil, nil, fmt.Errorf("effective configuration: %w", err)
	}
	return doc, effective, nil
}

// ConfigurationDocument returns a copy of the startup document and its origins.
func ConfigurationDocument() Document {
	lock.RLock()
	defer lock.RUnlock()
	d := startupDocument
	d.Raw = append([]byte(nil), d.Raw...)
	d.Origins = make(map[string]Origin, len(startupDocument.Origins))
	maps.Copy(d.Origins, startupDocument.Origins)
	return d
}

// ValidateSubsonicDraft validates only the supplied Subsonic fields without saving them.
func ValidateSubsonicDraft(raw, params string) (string, error) {
	if raw == "" || params == "" {
		return "", fmt.Errorf("Subsonic URL and parameters are required")
	}
	values := make(map[string]string, len(managedDefaults))
	maps.Copy(values, managedDefaults)
	values[SUBSONIC_URL_ENV] = raw
	values[SUBSONIC_PARAMS_ENV] = params
	if err := validateManaged(values); err != nil {
		return "", err
	}
	return values[SUBSONIC_URL_ENV], nil
}
