package cfg

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// TestIncompleteSubsonicTOML154 loads a conf.toml with half of the Subsonic pair, alone or completed by the
// environment. The setting is kept as written.
func TestIncompleteSubsonicTOML154(t *testing.T) {
	const address, params = "http://localhost:4533", "u=a&t=b&s=c"
	for name, tc := range map[string]struct {
		toml, envKey, envValue string
		enabled                bool
	}{
		"address only":            {toml: `url="` + address + `"`},
		"parameters only":         {toml: `params="` + params + `"`},
		"address, env parameters": {`url="` + address + `"`, SUBSONIC_PARAMS_ENV, params, true},
		"parameters, env address": {`params="` + params + `"`, SUBSONIC_URL_ENV, address, true},
	} {
		t.Run(name, func(t *testing.T) {
			env := map[string]string{tc.envKey: tc.envValue}
			s, path := testSettingsStore(t, "schema_version=1\n[subsonic]\n"+tc.toml+"\n", env)
			env[CONFIG_DIR_ENV] = strings.TrimSuffix(path, "/conf.toml")
			_, effective, err := prepareTOML(&envReader{getenv: func(k string) string { return env[k] }})
			if err != nil {
				t.Fatal(err)
			}
			c, err := loadConfig(func(k string) string { return effective[k] }, "test")
			if err != nil {
				t.Fatal(err)
			}
			notice := subsonicNotice(c.subsonicUrl, c.subsonicParams)
			if c.subsonicEnabled != tc.enabled || (notice == "") != tc.enabled {
				t.Fatalf("enabled = %v, notice = %q", c.subsonicEnabled, notice)
			}
			if strings.Contains(notice, address) || strings.Contains(notice, params) {
				t.Fatalf("notice shows a value: %q", notice)
			}
			// Server configuration opens with the stored half, and the running server asks for no restart.
			s.active = managedFromConfig(c)
			state, err := s.Read(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if state.RestartRequired || state.Saved[SUBSONIC_URL_ENV]+state.Saved[SUBSONIC_PARAMS_ENV] == "" {
				t.Fatalf("restart = %v, saved = %v", state.RestartRequired, state.Saved)
			}
		})
	}
}

// TestIncompleteSubsonicSave154 refuses an edit that leaves half of the pair, while a half already stored
// does not block another setting and can be completed or removed.
func TestIncompleteSubsonicSave154(t *testing.T) {
	const address, params = "http://localhost:4533", "u=a&t=b&s=c"
	ctx := context.Background()
	for _, updates := range []map[string]string{{SUBSONIC_URL_ENV: address}, {SUBSONIC_PARAMS_ENV: params}} {
		s, _ := testSettingsStore(t, "schema_version=1\n", nil)
		before, err := s.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Save(ctx, before.Revision, updates); !errors.Is(err, ErrInvalidSettings) || !errors.Is(err, errSubsonicPair) {
			t.Fatalf("half of the pair: %v", err)
		}
		if after, err := s.Read(ctx); err != nil || after.Revision != before.Revision {
			t.Fatalf("the refused edit changed the file: %v", err)
		}
	}
	for name, updates := range map[string]map[string]string{
		"another setting": {LOG_LEVEL_ENV: "debug"}, "complete": {SUBSONIC_PARAMS_ENV: params}, "remove": {SUBSONIC_URL_ENV: ""},
	} {
		s, _ := testSettingsStore(t, "schema_version=1\n[subsonic]\nurl=\""+address+"\"\n", nil)
		before, err := s.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Save(ctx, before.Revision, updates); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
}
