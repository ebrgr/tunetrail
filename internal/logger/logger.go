package logger

import (
	"context"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/rs/zerolog"
)

var once sync.Once
var logger zerolog.Logger

// Define a key type to avoid context key collisions
type contextKey string

const loggerKey contextKey = "logger"

// logTypeKey marks an event context whose log type overrides the level-derived
// default (app, or error for error levels). It is read by commonFieldsHook.
type logTypeKey struct{}

// componentKey marks an event context whose component overrides the one
// derived from the call stack. The standard-log writer sets it, because the
// hook would otherwise attribute those lines to this package.
type componentKey struct{}

// modulePrefix is the import path of this module; it delimits package paths
// when deriving the component of a log line from the call stack.
const modulePrefix = "github.com/ebrgr/tunetrail/"

// moduleRoot is the module directory on disk, derived from this file
// (<root>/internal/logger/logger.go), so components survive inlining and any
// checkout directory name.
var moduleRoot = func() string {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return ""
	}
	// This file is <root>/internal/logger/logger.go: three levels below the root.
	return filepath.Dir(filepath.Dir(filepath.Dir(file)))
}()

// New builds a logger writing to w with the given minimum level and the
// common-fields hook, so every line carries type and component. The global
// logger is created with it and children inherit both the fields and the hook.
func New(w io.Writer, level zerolog.Level) *zerolog.Logger {
	l := zerolog.New(w).
		Level(level).
		With().
		Timestamp().
		Logger().
		Hook(commonFieldsHook)
	return &l
}

// commonFieldsHook guarantees the minimum structured fields on every line:
// type (access, app, error, audit) and component (the emitting package).
// Call sites need not set them; access and audit lines opt in through TypeCtx,
// and the standard-log writer opts in through componentCtx.
var commonFieldsHook = zerolog.HookFunc(func(e *zerolog.Event, level zerolog.Level, msg string) {
	e.Str("type", typeFor(e, level))
	component := ""
	if ctx := e.GetCtx(); ctx != nil {
		component, _ = ctx.Value(componentKey{}).(string)
	}
	if component == "" {
		component = componentFor()
	}
	e.Str("component", component)
})

// typeFor resolves the log type: an explicit override carried in the event
// context (access, audit), otherwise error for error levels and app otherwise.
func typeFor(e *zerolog.Event, level zerolog.Level) string {
	if ctx := e.GetCtx(); ctx != nil {
		if typ, ok := ctx.Value(logTypeKey{}).(string); ok && typ != "" {
			return typ
		}
	}
	if level >= zerolog.ErrorLevel {
		return "error"
	}
	return "app"
}

// TypeCtx returns a context that marks events logged with it as the given log
// type, overriding the level-derived default. Use it for access and audit lines.
func TypeCtx(logType string) context.Context {
	return context.WithValue(context.Background(), logTypeKey{}, logType)
}

// componentCtx returns a context that marks an event's component, overriding
// the one derived from the call stack. Only the standard-log writer uses it.
func componentCtx(component string) context.Context {
	return context.WithValue(context.Background(), componentKey{}, component)
}

// stdLogWriter routes lines written through the standard library log package
// into the configured logger, so they keep level, format and common fields.
// goose migrations and net/http server errors reach the logs this way.
type stdLogWriter struct{}

func (stdLogWriter) Write(p []byte) (int, error) {
	line := strings.TrimSpace(string(p))
	if line == "" {
		return len(p), nil
	}
	l := Get()
	// The component names the origin (goose, net/http, ...), derived here from
	// the stack, because the hook cannot see past this writer.
	ctx := componentCtx(stdLogOrigin())
	switch {
	case strings.Contains(line, "panic"):
		l.Error().Ctx(ctx).Msg(line)
	case strings.HasPrefix(line, "http:"):
		// net/http server messages (accept errors, TLS handshakes) are warnings.
		l.Warn().Ctx(ctx).Msg(line)
	default:
		l.Info().Ctx(ctx).Msg(line)
	}
	return len(p), nil
}

// stdLogOrigin derives the package that wrote the standard-log line: the
// first frame after this writer and the log package machinery.
func stdLogOrigin() string {
	pcs := make([]uintptr, 24)
	n := runtime.Callers(2, pcs)
	frames := runtime.CallersFrames(pcs[:n])
	first := true
	for {
		frame, more := frames.Next()
		fn := frame.Function
		if first {
			// This writer itself.
			first = false
			continue
		}
		if fn == "" || strings.HasPrefix(fn, "log.") {
			if !more {
				break
			}
			continue
		}
		return componentFromFile(frame.File, fn)
	}
	return "unknown"
}

// RedirectStdLog makes the standard library log write through the configured
// logger. Call it once, after the logger is configured (engine.initLogger).
func RedirectStdLog() {
	log.SetFlags(0)
	log.SetOutput(stdLogWriter{})
}

// componentFor derives the emitting package from the call stack: it skips the
// hook frame itself, the standard library log frames and the zerolog machinery,
// and takes the next frame, which is the code that sent the line.
func componentFor() string {
	pcs := make([]uintptr, 24)
	n := runtime.Callers(2, pcs)
	frames := runtime.CallersFrames(pcs[:n])
	first := true
	for {
		frame, more := frames.Next()
		fn := frame.Function
		if first && (strings.HasPrefix(fn, modulePrefix+"internal/logger.") ||
			strings.HasPrefix(frame.File, filepath.Join(moduleRoot, "internal", "logger"))) {
			// The hook itself (a closure in this package); skip it only.
			first = false
			continue
		}
		first = false
		if fn == "" || strings.HasPrefix(fn, "github.com/rs/zerolog.") ||
			strings.HasPrefix(fn, "log.") {
			// Standard log frames sit between the redirected writer and the origin.
			if !more {
				break
			}
			continue
		}
		return componentFromFile(frame.File, fn)
	}
	return "unknown"
}

// componentFromFile keeps the directory of the frame's file relative to the
// module root (e.g. engine/handlers, internal/catalog), falling back to
// parsing the function name when the file lies outside the module.
func componentFromFile(file, fn string) string {
	if moduleRoot != "" && strings.HasPrefix(file, moduleRoot+string(filepath.Separator)) {
		rel := filepath.Dir(strings.TrimPrefix(file, moduleRoot+string(filepath.Separator)))
		if rel != "." && rel != "" {
			return filepath.ToSlash(rel)
		}
	}
	return componentFrom(fn)
}

// componentFrom trims the module prefix and the function part, keeping only
// the package path (e.g. engine/handlers, internal/catalog). External code
// keeps a short import path (net/http, goose/v3).
func componentFrom(fn string) string {
	rest := fn
	if after, ok := strings.CutPrefix(fn, modulePrefix); ok {
		rest = after
		if i := strings.Index(rest, "."); i >= 0 {
			rest = rest[:i]
		}
		if rest == "" {
			return "unknown"
		}
		return rest
	}
	// Outside the module: drop the domain first (the dot in github.com must not
	// end the package path), then cut the function part at the first dot, and
	// keep the last two path segments for third-party modules (goose/v3) and
	// the full stdlib path (net/http) otherwise.
	segments := strings.Split(rest, "/")
	if len(segments) > 0 && strings.Contains(segments[0], ".") {
		segments = segments[1:]
	}
	rest = strings.Join(segments, "/")
	if i := strings.Index(rest, "."); i >= 0 {
		rest = rest[:i]
	}
	segments = strings.Split(rest, "/")
	if len(segments) > 2 {
		segments = segments[len(segments)-2:]
	}
	rest = strings.Join(segments, "/")
	if rest == "" {
		return "unknown"
	}
	return rest
}

// Get returns the global logger. Its first use builds it at the level of SetBaseLevel, which is info
// until the engine has loaded the configuration and sets another one (#163).
func Get() *zerolog.Logger {
	once.Do(func() {
		zerolog.TimeFieldFormat = zerolog.TimeFormatUnixMs

		logger = *New(os.Stdout, CurrentLevel().Base)
	})
	return &logger
}

// injects the logger into context
func Inject(r *http.Request, l *zerolog.Logger) *http.Request {
	ctx := context.WithValue(r.Context(), loggerKey, l)
	r = r.WithContext(ctx)
	return r
}

func NewContext(l *zerolog.Logger) context.Context {
	ctx := context.WithValue(context.Background(), loggerKey, l)
	return ctx
}

// WithProfile returns a copy of ctx whose logger also records the profile slug
// on every line. It preserves a request-scoped logger when one is present, so
// background work started from the request keeps request_id and profile.
func WithProfile(ctx context.Context, slug string) context.Context {
	if slug == "" {
		return ctx
	}
	child := FromContext(ctx).With().Str("profile", slug).Logger()
	return context.WithValue(ctx, loggerKey, &child)
}

// FromContext returns the logger stored in ctx, falling back to the configured
// global logger so level and format are never bypassed.
func FromContext(ctx context.Context) *zerolog.Logger {
	if l, ok := ctx.Value(loggerKey).(*zerolog.Logger); ok && l != nil {
		return l
	}
	return Get()
}
