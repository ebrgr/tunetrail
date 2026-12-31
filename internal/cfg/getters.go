package cfg

import (
	"net"
	"regexp"
	"strconv"
	"time"

	"github.com/ebrgr/tunetrail/internal/settings"
)

// ProjectURL is the public contact sent in the User-Agent to external services.
const ProjectURL = settings.ProjectURL

// DeprecationNotices returns the configuration warnings found at startup:
// deprecated or removed variables and ignored artist separators (ISSUE-295).
// Load runs before the logger exists, so initLogger reports them once.
func DeprecationNotices() []string {
	lock.RLock()
	defer lock.RUnlock()
	return append([]string(nil), startupNotices...)
}

func UserAgent() string {
	lock.RLock()
	defer lock.RUnlock()
	return globalConfig.userAgent
}

func ListenAddr() string {
	lock.RLock()
	defer lock.RUnlock()
	return net.JoinHostPort(unbracketHost(globalConfig.bindAddr), strconv.Itoa(globalConfig.listenPort))
}

// ConfigDir is empty before configuration loads, so optional private-state cleanup is safe in embedded stores.
func ConfigDir() string {
	lock.RLock()
	defer lock.RUnlock()
	if globalConfig == nil {
		return ""
	}
	return globalConfig.configDir
}

func SqliteEnabled() bool {
	lock.RLock()
	defer lock.RUnlock()
	return globalConfig.sqliteEnabled
}

func DatabaseUrl() string {
	lock.RLock()
	defer lock.RUnlock()
	return globalConfig.databaseUrl
}

func MusicBrainzUrl() string {
	lock.RLock()
	defer lock.RUnlock()
	return globalConfig.musicBrainzUrl
}

func MusicBrainzRateLimit() int {
	lock.RLock()
	defer lock.RUnlock()
	return globalConfig.musicBrainzRateLimit
}

func LogLevel() int {
	lock.RLock()
	defer lock.RUnlock()
	if globalConfig == nil {
		// Before Load, the global logger falls back to the documented default.
		return 1 // info
	}
	return globalConfig.logLevel
}

func StructuredLogging() bool {
	lock.RLock()
	defer lock.RUnlock()
	if globalConfig == nil {
		return false
	}
	return globalConfig.structuredLogging
}

func DefaultPassword() string {
	lock.RLock()
	defer lock.RUnlock()
	return globalConfig.defaultPw
}

func DefaultUsername() string {
	lock.RLock()
	defer lock.RUnlock()
	return globalConfig.defaultUsername
}

func DefaultTheme() string {
	lock.RLock()
	defer lock.RUnlock()
	return globalConfig.defaultTheme
}

func DeezerDisabled() bool {
	lock.RLock()
	defer lock.RUnlock()
	return globalConfig.disableDeezer
}

func CoverArtArchiveDisabled() bool {
	lock.RLock()
	defer lock.RUnlock()
	return globalConfig.disableCAA
}

func MusicBrainzDisabled() bool {
	lock.RLock()
	defer lock.RUnlock()
	return globalConfig.disableMusicBrainz
}

func SubsonicEnabled() bool {
	lock.RLock()
	defer lock.RUnlock()
	return globalConfig.subsonicEnabled
}

func SubsonicUrl() string {
	lock.RLock()
	defer lock.RUnlock()
	return globalConfig.subsonicUrl
}

func SubsonicParams() string {
	lock.RLock()
	defer lock.RUnlock()
	return globalConfig.subsonicParams
}

func LastFMApiKey() string {
	lock.RLock()
	defer lock.RUnlock()
	return globalConfig.lastfmApiKey
}

func SkipImport() bool {
	lock.RLock()
	defer lock.RUnlock()
	return globalConfig.skipImport
}

func AllowedOrigins() []string {
	lock.RLock()
	defer lock.RUnlock()
	return globalConfig.allowedOrigins
}

func RateLimitDisabled() bool {
	lock.RLock()
	defer lock.RUnlock()
	return globalConfig.disableRateLimit
}

func ThrottleImportMs() int {
	lock.RLock()
	defer lock.RUnlock()
	return globalConfig.importThrottleMs
}

// returns the before, after times, in that order
func ImportWindow() (time.Time, time.Time) {
	lock.RLock()
	defer lock.RUnlock()
	return globalConfig.importBefore, globalConfig.importAfter
}

func FetchImagesDuringImport() bool {
	lock.RLock()
	defer lock.RUnlock()
	return globalConfig.fetchImageDuringImport
}

func ArtistSeparators() []*regexp.Regexp {
	lock.RLock()
	defer lock.RUnlock()
	return globalConfig.artistSeparators
}

func ForceTZ() *time.Location {
	lock.RLock()
	defer lock.RUnlock()
	return globalConfig.forceTZ
}

func WebUI() string { lock.RLock(); defer lock.RUnlock(); return globalConfig.webUI }

// RelayNetworkPolicy returns both flags from the running configuration snapshot.
func RelayNetworkPolicy() (allowHTTP, allowPrivate bool) {
	lock.RLock()
	defer lock.RUnlock()
	if globalConfig == nil {
		return false, false
	}
	return globalConfig.relayHTTP, globalConfig.relayPrivate
}

// ShowNews returns the startup-only switch; isolated previews keep the enabled default.
func ShowNews() bool {
	lock.RLock()
	defer lock.RUnlock()
	return globalConfig == nil || globalConfig.showNews
}

// CheckUpdates returns the startup-only switch of the update check (#141).
func CheckUpdates() bool {
	lock.RLock()
	defer lock.RUnlock()
	return globalConfig != nil && globalConfig.checkUpdates
}

// BackfillMediaOnStartup reports whether startup looks for missing images and durations (ISSUE-307).
func BackfillMediaOnStartup() bool {
	lock.RLock()
	defer lock.RUnlock()
	return globalConfig.backfillMedia
}
