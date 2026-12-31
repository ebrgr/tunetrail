package cfg

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ebrgr/tunetrail/internal/settings"
)

const (
	// defaultBaseUrl        = "http://127.0.0.1"
	defaultListenPort     = 4110
	defaultMusicBrainzUrl = "https://musicbrainz.org"
)

const (
	WEB_UI_ENV = "KOITO_WEB_UI"
	// BASE_URL_ENV                  = "KOITO_BASE_URL"
	DATABASE_URL_ENV               = "KOITO_DATABASE_URL"
	SQLITE_ENABLED                 = "KOITO_SQLITE_ENABLED"
	BIND_ADDR_ENV                  = "KOITO_BIND_ADDR"
	LISTEN_PORT_ENV                = "KOITO_LISTEN_PORT"
	ENABLE_STRUCTURED_LOGGING_ENV  = settings.ENABLE_STRUCTURED_LOGGING_ENV
	LOG_LEVEL_ENV                  = settings.LOG_LEVEL_ENV
	SHOW_NEWS_ENV                  = settings.SHOW_NEWS_ENV
	CHECK_UPDATES_ENV              = settings.CHECK_UPDATES_ENV
	MUSICBRAINZ_URL_ENV            = settings.MUSICBRAINZ_URL_ENV
	MUSICBRAINZ_RATE_LIMIT_ENV     = settings.MUSICBRAINZ_RATE_LIMIT_ENV
	CONFIG_DIR_ENV                 = "KOITO_CONFIG_DIR"
	DEFAULT_USERNAME_ENV           = "KOITO_DEFAULT_USERNAME"
	DEFAULT_PASSWORD_ENV           = "KOITO_DEFAULT_PASSWORD" //nolint:gosec // names of environment variables, not their values
	DEFAULT_THEME_ENV              = "KOITO_DEFAULT_THEME"
	DISABLE_DEEZER_ENV             = settings.DISABLE_DEEZER_ENV
	DISABLE_COVER_ART_ARCHIVE_ENV  = settings.DISABLE_COVER_ART_ARCHIVE_ENV
	DISABLE_MUSICBRAINZ_ENV        = settings.DISABLE_MUSICBRAINZ_ENV
	SUBSONIC_URL_ENV               = settings.SUBSONIC_URL_ENV
	SUBSONIC_PARAMS_ENV            = settings.SUBSONIC_PARAMS_ENV
	LASTFM_API_KEY_ENV             = settings.LASTFM_API_KEY_ENV
	SKIP_IMPORT_ENV                = "KOITO_SKIP_IMPORT"
	CORS_ORIGINS_ENV               = "KOITO_CORS_ALLOWED_ORIGINS"
	DISABLE_RATE_LIMIT_ENV         = "KOITO_DISABLE_RATE_LIMIT"
	THROTTLE_IMPORTS_MS            = "KOITO_THROTTLE_IMPORTS_MS"
	IMPORT_BEFORE_UNIX_ENV         = "KOITO_IMPORT_BEFORE_UNIX"
	IMPORT_AFTER_UNIX_ENV          = "KOITO_IMPORT_AFTER_UNIX"
	FETCH_IMAGES_DURING_IMPORT_ENV = "KOITO_FETCH_IMAGES_DURING_IMPORT"
	ARTIST_SEPARATORS_ENV          = "KOITO_ARTIST_SEPARATORS_REGEX"
	FORCE_TZ                       = settings.FORCE_TZ
	BACKFILL_MEDIA_ON_STARTUP_ENV  = "KOITO_BACKFILL_MEDIA_ON_STARTUP"
)

type config struct {
	enrichment              map[string]string
	relayHTTP, relayPrivate bool
	webUI                   string
	bindAddr                string
	listenPort              int
	configDir               string
	// baseUrl              string
	sqliteEnabled          bool
	databaseUrl            string
	musicBrainzUrl         string
	musicBrainzRateLimit   int
	logLevel               int
	structuredLogging      bool
	defaultPw              string
	defaultUsername        string
	defaultTheme           string
	showNews               bool
	checkUpdates           bool
	disableDeezer          bool
	disableCAA             bool
	disableMusicBrainz     bool
	subsonicUrl            string
	subsonicParams         string
	lastfmApiKey           string
	subsonicEnabled        bool
	skipImport             bool
	fetchImageDuringImport bool
	allowedOrigins         []string
	disableRateLimit       bool
	importThrottleMs       int
	userAgent              string
	importBefore           time.Time
	importAfter            time.Time
	artistSeparators       []*regexp.Regexp
	forceTZ                *time.Location
	backfillMedia          bool
	notices                []string
}

var (
	globalConfig    *config
	startupDocument Document
	// startupNotices holds the configuration warnings found by Load: deprecated or
	// removed variables (ISSUE-111) and ignored artist separators (ISSUE-295).
	startupNotices []string
	loadErr        error
	once           sync.Once
	lock           sync.RWMutex
)

// Load initializes configuration once and preserves failures for subsequent calls.
// scanEnvironment resolves every aliased key up front (ISSUE-111), so a conflict
// in a setting that is never read (e.g. the relay token with the relay disabled)
// still stops startup, and deprecation notices cover every variable.
func scanEnvironment(getenv func(string) string) (*envReader, error) {
	reader := &envReader{getenv: getenv}
	for _, key := range aliasedKeys {
		reader.get(key)
	}
	// Removed settings keep only an informational notice: presence is reported
	// without reading the value, so conflicts and unreadable files cannot stop startup.
	reader.notices = append(reader.notices, removedVariableNotices(getenv)...)
	return reader, reader.err
}

func Load(getenv func(string) string, version string) error {
	once.Do(func() {
		reader, err := scanEnvironment(getenv)
		if err != nil {
			loadErr = err
			return
		}
		// Without an explicit *_CONFIG_DIR, choose between /etc/tunetrail and the
		// legacy /etc/koito once, so conf.toml and the database use the same path.
		if dir, _ := reader.get(CONFIG_DIR_ENV); dir == "" {
			dir, notice, err := resolveDefaultConfigDir(DefaultConfigDir, LegacyConfigDir)
			if err != nil {
				loadErr = err
				return
			}
			reader.cache[CONFIG_DIR_ENV] = envValue{value: dir, origin: OriginDefault}
			if notice != "" {
				reader.notices = append(reader.notices, notice)
			}
		}
		document, effective, err := prepareTOML(reader)
		if err != nil {
			loadErr = err
			return
		}
		get := func(key string) string {
			if value, ok := effective[key]; ok {
				return value
			}
			value, _ := reader.get(key)
			return value
		}
		loaded, err := loadConfig(get, version)
		if reader.err != nil {
			loadErr = reader.err
			return
		}
		if err != nil {
			loadErr = err
			return
		}
		// Publish the startup snapshot under the same lock used by getters.
		lock.Lock()
		globalConfig = loaded
		startupDocument = *document
		startupNotices = slices.Concat(reader.notices, loaded.notices)
		lock.Unlock()
	})
	if loadErr != nil {
		return fmt.Errorf("cfg.Load: %w", loadErr)
	}
	return nil
}

// loadConfig loads the configuration from environment variables.
func loadConfig(getenv func(string) string, version string) (*config, error) {
	cfg := new(config)
	cfg.enrichment = make(map[string]string)
	// Enrichment options share the managed configuration precedence.
	for k, def := range managedDefaults {
		if strings.HasPrefix(k, "TUNETRAIL_ENRICHMENT_") {
			v := getenv(k)
			if v == "" {
				v = def
			}
			cfg.enrichment[k] = v
		}
	}
	// Validate the new options even for installations without conf.toml.
	validation := make(map[string]string, len(managedDefaults))
	maps.Copy(validation, managedDefaults)
	maps.Copy(validation, cfg.enrichment)
	if err := validateManaged(validation); err != nil {
		return nil, fmt.Errorf("invalid enrichment configuration: %w", err)
	}
	cfg.webUI = strings.ToLower(getenv(WEB_UI_ENV))
	if cfg.webUI == "" {
		cfg.webUI = "go"
	}
	// Reject stale React configuration rather than silently changing its meaning.
	if cfg.webUI != "go" {
		return nil, fmt.Errorf("%s only supports go; the React interface has been removed", WEB_UI_ENV)
	}

	cfg.sqliteEnabled = strings.ToLower(getenv(SQLITE_ENABLED)) == "true"

	cfg.databaseUrl = getenv(DATABASE_URL_ENV)

	if cfg.databaseUrl != "" {
		return nil, fmt.Errorf(`loadConfig: %s must not be set! If you are still using PostgreSQL on any version v0.1.X, `+
			`you **must** upgrade to v0.2.1 before any future upgrades so that your data can be migrated to SQLite. `+
			`View the release notes for v0.2.1 for more information.`, DATABASE_URL_ENV)
	}

	cfg.bindAddr = getenv(BIND_ADDR_ENV)
	var err error
	cfg.listenPort = parseListenPort(getenv(LISTEN_PORT_ENV))
	cfg.musicBrainzRateLimit, err = strconv.Atoi(getenv(MUSICBRAINZ_RATE_LIMIT_ENV))
	if err != nil {
		cfg.musicBrainzRateLimit = 1
	}
	cfg.musicBrainzUrl = getenv(MUSICBRAINZ_URL_ENV)
	if cfg.musicBrainzUrl == "" {
		cfg.musicBrainzUrl = defaultMusicBrainzUrl
	}

	if cfg.musicBrainzUrl == defaultMusicBrainzUrl && cfg.musicBrainzRateLimit != 1 {
		return nil, fmt.Errorf("loadConfig: invalid configuration: %s cannot be altered when %s is default", MUSICBRAINZ_RATE_LIMIT_ENV, MUSICBRAINZ_URL_ENV)
	}

	beforeutx, _ := strconv.ParseInt(getenv(IMPORT_BEFORE_UNIX_ENV), 10, 64)
	afterutx, _ := strconv.ParseInt(getenv(IMPORT_AFTER_UNIX_ENV), 10, 64)

	if beforeutx > 0 {
		cfg.importBefore = time.Unix(beforeutx, 0)
	}
	if afterutx > 0 {
		cfg.importAfter = time.Unix(afterutx, 0)
	}

	cfg.importThrottleMs, _ = strconv.Atoi(getenv(THROTTLE_IMPORTS_MS))

	cfg.relayHTTP = parseBool(getenv(RelayAllowHTTPKey))
	cfg.relayPrivate = parseBool(getenv(RelayAllowPrivateKey))
	cfg.disableRateLimit = parseBool(getenv(DISABLE_RATE_LIMIT_ENV))

	// Preserve legacy environment parsing: only case-insensitive "true" enables JSON logs.
	cfg.structuredLogging = parseBool(getenv(ENABLE_STRUCTURED_LOGGING_ENV))
	cfg.fetchImageDuringImport = parseBool(getenv(FETCH_IMAGES_DURING_IMPORT_ENV))

	cfg.disableDeezer = parseBool(getenv(DISABLE_DEEZER_ENV))
	cfg.disableCAA = parseBool(getenv(DISABLE_COVER_ART_ARCHIVE_ENV))
	cfg.disableMusicBrainz = parseBool(getenv(DISABLE_MUSICBRAINZ_ENV))
	cfg.subsonicUrl = getenv(SUBSONIC_URL_ENV)
	cfg.subsonicParams = getenv(SUBSONIC_PARAMS_ENV)
	cfg.subsonicEnabled = cfg.subsonicUrl != "" && cfg.subsonicParams != ""
	if cfg.subsonicEnabled && (cfg.subsonicUrl == "" || cfg.subsonicParams == "") {
		return nil, fmt.Errorf("loadConfig: invalid configuration: both %s and %s must be set in order to use subsonic image fetching", SUBSONIC_URL_ENV, SUBSONIC_PARAMS_ENV)
	}
	cfg.lastfmApiKey = getenv(LASTFM_API_KEY_ENV)
	// Keep the master ingestion switch fixed for this process.
	cfg.skipImport = parseBool(getenv(SKIP_IMPORT_ENV))

	// Identify TuneTrail itself to MusicBrainz, Deezer and Last.fm with a project contact URL,
	// never the upstream Koito contact (ISSUE-111). Format: "Name/version ( contact )".
	cfg.userAgent = fmt.Sprintf("TuneTrail/%s ( %s )", version, ProjectURL)

	// The first account matches the first profile address /default (ISSUE-275, ISSUE-269).
	if getenv(DEFAULT_USERNAME_ENV) == "" {
		cfg.defaultUsername = "default"
	} else {
		cfg.defaultUsername = getenv(DEFAULT_USERNAME_ENV)
	}
	if getenv(DEFAULT_PASSWORD_ENV) == "" {
		cfg.defaultPw = "changeme"
	} else {
		cfg.defaultPw = getenv(DEFAULT_PASSWORD_ENV)
	}

	// The startup image and duration backfills stay on unless the operator turns them off (ISSUE-307).
	switch value := getenv(BACKFILL_MEDIA_ON_STARTUP_ENV); strings.ToLower(value) {
	case "", "true":
		cfg.backfillMedia = true
	case "false":
		cfg.backfillMedia = false
	default:
		return nil, fmt.Errorf("%s must be true or false", CurrentName(BACKFILL_MEDIA_ON_STARTUP_ENV))
	}

	cfg.defaultTheme = getenv(DEFAULT_THEME_ENV)
	// Automatic release notes are a startup setting; saving TOML does not hot-reload it.
	showNews := getenv(SHOW_NEWS_ENV)
	if showNews == "" {
		showNews = managedDefaults[SHOW_NEWS_ENV]
	}
	if showNews != "true" && showNews != "false" {
		return nil, fmt.Errorf("%s must be true or false", SHOW_NEWS_ENV)
	}
	cfg.showNews = showNews == "true"
	// The daily question to GitHub about a newer release is also fixed at startup (#141).
	checkUpdates := getenv(CHECK_UPDATES_ENV)
	if checkUpdates == "" {
		checkUpdates = managedDefaults[CHECK_UPDATES_ENV]
	}
	if checkUpdates != "true" && checkUpdates != "false" {
		return nil, fmt.Errorf("%s must be true or false", CHECK_UPDATES_ENV)
	}
	cfg.checkUpdates = checkUpdates == "true"

	cfg.configDir = getenv(CONFIG_DIR_ENV)
	if cfg.configDir == "" {
		cfg.configDir = DefaultConfigDir
	}

	rawCors := getenv(CORS_ORIGINS_ENV)
	cfg.allowedOrigins = strings.Split(rawCors, ",")

	// Bad separator pieces never stop startup; they become startup notices (ISSUE-295).
	cfg.artistSeparators, cfg.notices = parseArtistSeparators(getenv(ARTIST_SEPARATORS_ENV))

	if getenv(FORCE_TZ) != "" {
		cfg.forceTZ, err = time.LoadLocation(getenv(FORCE_TZ))
		if err != nil {
			return nil, fmt.Errorf("forced timezone '%s' is not a valid timezone", getenv(FORCE_TZ))
		}
	}

	switch strings.ToLower(getenv(LOG_LEVEL_ENV)) {
	case "trace":
		// The level below debug adds the SQL of each request (#65).
		cfg.logLevel = -1
	case "debug":
		cfg.logLevel = 0
	case "warn":
		cfg.logLevel = 2
	case "error":
		cfg.logLevel = 3
	case "fatal":
		cfg.logLevel = 4
	default:
		cfg.logLevel = 1
	}
	return cfg, nil
}

func parseBool(s string) bool {
	if strings.ToLower(s) == "true" {
		return true
	} else {
		return false
	}
}

// EnrichmentProviderSetting preserves the registry mirror contract.
type EnrichmentProviderSetting = settings.EnrichmentProviderSetting

// EnrichmentSettings converts validated managed values into the registry mirror.
func EnrichmentSettings(values map[string]string) []EnrichmentProviderSetting {
	if values == nil {
		values = managedDefaults
	}
	global := values["TUNETRAIL_ENRICHMENT_ENABLED"] == "true"
	history := values["TUNETRAIL_ENRICHMENT_HISTORY_ENABLED"] == "true"
	var out []EnrichmentProviderSetting
	for _, p := range []struct{ key, id string }{{"NAVIDROME", "navidrome-subsonic"}, {"MUSICBRAINZ", "musicbrainz"}, {"LISTENBRAINZ", "listenbrainz"}} {
		prefix := "TUNETRAIL_ENRICHMENT_" + p.key
		priority, _ := strconv.Atoi(values[prefix+"_PRIORITY"])
		out = append(out, EnrichmentProviderSetting{ID: p.id, Enabled: global && values[prefix+"_ENABLED"] == "true", Priority: priority, GlobalEnabled: &global, HistoryEnabled: &history})
	}
	return out
}

// StartupManagedSettings returns the effective values loaded at process startup.
func StartupManagedSettings() map[string]string {
	lock.RLock()
	defer lock.RUnlock()
	if globalConfig == nil {
		return nil
	}
	return managedFromConfig(globalConfig)
}

var defaultArtistSeparator = regexp.MustCompile(`\s+·\s+`)

// parseArtistSeparators reads the ";;" separated patterns. Empty pieces, pieces
// that do not compile and pieces matching the empty string (which would split
// names into fragments) are dropped with a notice; if none remain, the default
// applies (ISSUE-295).
func parseArtistSeparators(raw string) ([]*regexp.Regexp, []string) {
	fallback := []*regexp.Regexp{defaultArtistSeparator}
	if raw == "" {
		return fallback, nil
	}
	var separators []*regexp.Regexp
	var notices []string
	ignore := func(format string, args ...any) {
		notices = append(notices, "TUNETRAIL_ARTIST_SEPARATORS_REGEX: "+fmt.Sprintf(format, args...))
	}
	for pattern := range strings.SplitSeq(raw, ";;") {
		if pattern == "" {
			ignore("ignoring an empty pattern")
			continue
		}
		regex, err := regexp.Compile(pattern)
		switch {
		case err != nil:
			ignore("ignoring invalid pattern %q: %v", pattern, err)
		case regex.MatchString(""):
			ignore("ignoring pattern %q because it matches empty text", pattern)
		default:
			separators = append(separators, regex)
		}
	}
	if len(separators) == 0 {
		ignore("no usable pattern, using the default %q", defaultArtistSeparator)
		return fallback, notices
	}
	return separators, notices
}
