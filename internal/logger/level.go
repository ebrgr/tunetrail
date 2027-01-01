package logger

import (
	"sync"
	"time"

	"github.com/rs/zerolog"
)

// TemporaryDebugDuration is how long the debug level requested from the
// administration lasts before the configured level returns (ISSUE-294).
const TemporaryDebugDuration = 30 * time.Minute

// The effective level is the zerolog global level, which is atomic. The global
// logger stays at the lowest level and is never reassigned while serving, which
// would race with the goroutines that are logging.
var levels = struct {
	sync.Mutex
	base       zerolog.Level
	until      time.Time
	timer      *time.Timer
	generation uint64
	changed    chan struct{}
}{base: zerolog.InfoLevel}

// Level describes the configured level and a temporary override, if any.
type Level struct {
	Base, Current zerolog.Level
	Until         time.Time // zero without an override
}

// SetBaseLevel applies the configured level and cancels any override. Call it before the first Get, so
// that the logger starts at that level, and then lower the logger itself to trace, so that only this
// level filters (#163).
func SetBaseLevel(level zerolog.Level) {
	levels.Lock()
	defer levels.Unlock()
	levels.base = level
	resetLevelLocked()
}

// CurrentLevel reports the level state for the administration page.
func CurrentLevel() Level {
	levels.Lock()
	defer levels.Unlock()
	return Level{Base: levels.base, Current: zerolog.GlobalLevel(), Until: levels.until}
}

// StartTemporaryDebug lowers the effective level to debug for d, replacing any
// running override. actor names who asked, for the audit line.
func StartTemporaryDebug(d time.Duration, actor string) {
	levels.Lock()
	clearOverrideLocked()
	generation := levels.generation
	setLevelLocked(min(levels.base, zerolog.DebugLevel))
	levels.until = time.Now().Add(d)
	levels.timer = time.AfterFunc(d, func() { expireTemporaryLevel(generation) })
	until := levels.until
	levels.Unlock()
	audit().Str("actor", actor).Str("until", until.Format(time.RFC3339)).Msg("Temporary debug log level enabled")
}

// RestoreLevel returns to the configured level on request.
func RestoreLevel(actor string) {
	levels.Lock()
	active := !levels.until.IsZero()
	resetLevelLocked()
	levels.Unlock()
	if active {
		audit().Str("actor", actor).Msg("Configured log level restored")
	}
}

// expireTemporaryLevel ignores timers that a later change already replaced.
func expireTemporaryLevel(generation uint64) {
	levels.Lock()
	if generation != levels.generation {
		levels.Unlock()
		return
	}
	resetLevelLocked()
	levels.Unlock()
	audit().Msg("Temporary debug log level expired; configured level restored")
}

// resetLevelLocked drops the override; the caller holds the lock.
func resetLevelLocked() {
	clearOverrideLocked()
	setLevelLocked(levels.base)
}

// clearOverrideLocked invalidates any expiry callback while holding levels' lock.
func clearOverrideLocked() {
	if levels.timer != nil {
		levels.timer.Stop()
		levels.timer = nil
	}
	levels.generation++
	levels.until = time.Time{}
}

// WatchLevel returns the current level and a channel closed on the next change.
func WatchLevel() (zerolog.Level, <-chan struct{}) {
	levels.Lock()
	defer levels.Unlock()
	if levels.changed == nil {
		levels.changed = make(chan struct{})
	}
	return zerolog.GlobalLevel(), levels.changed
}

// setLevelLocked publishes an effective log level change while holding levels' lock.
func setLevelLocked(level zerolog.Level) {
	if zerolog.GlobalLevel() == level {
		return
	}
	zerolog.SetGlobalLevel(level)
	if levels.changed != nil {
		close(levels.changed)
		levels.changed = nil
	}
}

// audit builds an audit line that no configured level can drop: it has no zerolog
// level, and carries the "info" label so it reads and filters like other lines.
func audit() *zerolog.Event {
	return Get().Log().Ctx(TypeCtx("audit")).Str(zerolog.LevelFieldName, zerolog.InfoLevel.String())
}
