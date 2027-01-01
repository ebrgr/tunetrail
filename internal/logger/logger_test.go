package logger

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"

	"github.com/rs/zerolog"
)

// lines parses every JSON log line written to buf.
func lines(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	scanner := bufio.NewScanner(bytes.NewReader(buf.Bytes()))
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal(line, &m); err != nil {
			t.Fatalf("log line is not JSON: %q: %v", line, err)
		}
		out = append(out, m)
	}
	return out
}

func field(t *testing.T, m map[string]any, key string) string {
	t.Helper()
	v, ok := m[key].(string)
	if !ok || v == "" {
		t.Fatalf("missing or empty %q in line %v", key, m)
	}
	return v
}

// TestCommonFieldsHook proves every line carries type and component, and that
// TypeCtx overrides the level-derived type (ISSUE-112).
func TestCommonFieldsHook(t *testing.T) {
	var buf bytes.Buffer
	l := New(&buf, zerolog.DebugLevel)
	l.Info().Msg("plain")
	l.Error().Msg("boom")
	l.Info().Ctx(TypeCtx("access")).Msg("access line")

	got := lines(t, &buf)
	want := []string{"app", "error", "access"}
	if len(got) != len(want) {
		t.Fatalf("got %d lines, want %d: %v", len(got), len(want), got)
	}
	for i, m := range got {
		if field(t, m, "type") != want[i] {
			t.Errorf("line %d type = %q, want %q", i, m["type"], want[i])
		}
		if field(t, m, "component") != "internal/logger" {
			t.Errorf("line %d component = %q, want internal/logger", i, m["component"])
		}
	}
}

// TestNewRespectsLevel proves the configured minimum level filters lines.
func TestNewRespectsLevel(t *testing.T) {
	var buf bytes.Buffer
	l := New(&buf, zerolog.InfoLevel)
	l.Debug().Msg("hidden")
	l.Info().Msg("shown")

	got := lines(t, &buf)
	if len(got) != 1 || got[0]["message"] != "shown" {
		t.Fatalf("expected only the info line, got %v", got)
	}
}

// freshGlobalLogger makes the next Get build the global logger again, away from the test output.
func freshGlobalLogger(t *testing.T) {
	t.Helper()
	out, err := os.Create(filepath.Join(t.TempDir(), "log"))
	if err != nil {
		t.Fatal(err)
	}
	base, stdout := CurrentLevel().Base, os.Stdout
	os.Stdout, once = out, sync.Once{}
	t.Cleanup(func() {
		os.Stdout, once = stdout, sync.Once{}
		SetBaseLevel(base)
		_ = out.Close()
	})
}

// TestFromContextFallsBackToGlobalLogger proves a context without a logger gets the global logger, at the
// level that was set before its first use. Two levels share one process (#163).
func TestFromContextFallsBackToGlobalLogger(t *testing.T) {
	for _, level := range []zerolog.Level{zerolog.WarnLevel, zerolog.DebugLevel} {
		t.Run(level.String(), func(t *testing.T) {
			freshGlobalLogger(t)
			SetBaseLevel(level)
			global := Get()
			if global.GetLevel() != level {
				t.Fatalf("level = %v, want %v", global.GetLevel(), level)
			}
			if FromContext(context.Background()) != global {
				t.Fatal("FromContext without a logger must return the global logger")
			}
		})
	}
}

// TestGlobalLoggerBeforeConfiguration keeps the info default for messages logged before the configuration,
// and follows the configured level after the engine sets it (#163).
func TestGlobalLoggerBeforeConfiguration(t *testing.T) {
	// The subprocess has the state of a program that never set a level.
	if os.Getenv("TUNETRAIL_TEST_LOGGER_163") == "1" {
		Get().Debug().Msg("early debug")
		Get().Info().Msg("early info")
		SetBaseLevel(zerolog.DebugLevel)
		l := Get()
		*l = l.Level(zerolog.TraceLevel) // As engine.initLogger does.
		l.Trace().Msg("late trace")
		l.Debug().Msg("late debug")
		return
	}
	child := exec.Command(os.Args[0], "-test.run=^TestGlobalLoggerBeforeConfiguration$")
	child.Env = append(os.Environ(), "TUNETRAIL_TEST_LOGGER_163=1")
	out, err := child.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for message, want := range map[string]bool{"early debug": false, "early info": true, "late trace": false, "late debug": true} {
		if bytes.Contains(out, []byte(message)) != want {
			t.Errorf("%q logged = %t, want %t: %s", message, !want, want, out)
		}
	}
}

// TestFromContextReturnsInjectedLogger proves the request-scoped logger wins.
func TestFromContextReturnsInjectedLogger(t *testing.T) {
	var buf bytes.Buffer
	child := New(&buf, zerolog.DebugLevel)
	ctx := NewContext(child)
	if got := FromContext(ctx); got != child {
		t.Fatal("FromContext must return the injected logger")
	}
	FromContext(ctx).Info().Msg("injected")
	if buf.Len() == 0 {
		t.Fatal("injected logger was not used")
	}
}

// TestWithProfileAddsSlug proves the profile slug rides on the logger of the
// returned context without disturbing the original context.
func TestWithProfileAddsSlug(t *testing.T) {
	var buf bytes.Buffer
	l := New(&buf, zerolog.DebugLevel)
	ctx := WithProfile(NewContext(l), "alice")
	FromContext(ctx).Info().Msg("hello")

	got := lines(t, &buf)
	if len(got) != 1 || field(t, got[0], "profile") != "alice" {
		t.Fatalf("expected one line with profile=alice, got %v", got)
	}
}

// TestRedirectStdLogRoutesThroughLogger proves lines written through the
// standard library log (goose migrations, net/http errors) come out of the
// configured logger with the common fields and the origin component: ordinary
// lines at info, net/http server messages at warn, panics at error.
func TestRedirectStdLogRoutesThroughLogger(t *testing.T) {
	var buf bytes.Buffer
	*Get() = Get().Output(&buf)
	RedirectStdLog()
	defer func() {
		log.SetFlags(log.LstdFlags)
		log.SetOutput(os.Stderr)
	}()

	log.Printf("goose OK fixture")
	log.Printf("http: Accept error: accept tcp 127.0.0.1:4110: use of closed network connection")
	log.Printf("http: panic serving fixture")

	got := lines(t, &buf)
	if len(got) != 3 {
		t.Fatalf("expected three lines, got %v", got)
	}
	wantLevels := []string{"info", "warn", "error"}
	wantTypes := []string{"app", "app", "error"}
	for i, m := range got {
		if m["level"] != wantLevels[i] {
			t.Errorf("line %d level = %v, want %s", i, m["level"], wantLevels[i])
		}
		if field(t, m, "type") != wantTypes[i] {
			t.Errorf("line %d type = %v, want %s", i, m["type"], wantTypes[i])
		}
		if field(t, m, "component") != "internal/logger" {
			t.Errorf("line %d component = %v, want internal/logger (the test origin)", i, m["component"])
		}
	}
}

// TestComponentFromExternalFunctions proves third-party function names keep a
// short import path instead of stopping at the domain's dot.
func TestComponentFromExternalFunctions(t *testing.T) {
	for fn, want := range map[string]string{
		"github.com/pressly/goose/v3.(*Migrator).up":         "goose/v3",
		"github.com/pressly/goose/v3.X":                      "goose/v3",
		"net/http.(*Server).logf":                            "net/http",
		"github.com/ebrgr/tunetrail/engine/handlers.Handler": "engine/handlers",
	} {
		if got := componentFrom(fn); got != want {
			t.Errorf("componentFrom(%q) = %q, want %q", fn, got, want)
		}
	}
}
