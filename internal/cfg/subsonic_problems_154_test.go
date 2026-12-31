package cfg

import (
	"context"
	"errors"
	"strings"
	"testing"
)

const (
	address154 = "http://localhost:4533"
	params154  = "u=secret-user&t=secret-token&s=secret-salt"
)

// TestSubsonicProblemsTOML154 loads a conf.toml whose Subsonic settings cannot work, or work with help from the
// environment. The server starts either way, says what is wrong without any value, and Server configuration
// opens with the settings as written.
func TestSubsonicProblemsTOML154(t *testing.T) {
	for name, tc := range map[string]struct {
		url, params, envKey, envValue string
		reason                        string // Empty when Subsonic works.
	}{
		"address only":            {url: address154, reason: "TUNETRAIL_SUBSONIC_PARAMS (subsonic.params) is missing"},
		"parameters only":         {params: params154, reason: "TUNETRAIL_SUBSONIC_URL (subsonic.url) is missing"},
		"address, env parameters": {url: address154, envKey: SUBSONIC_PARAMS_ENV, envValue: params154},
		"parameters, env address": {params: params154, envKey: SUBSONIC_URL_ENV, envValue: address154},
		"browser parameters":      {url: address154, envKey: SUBSONIC_PARAMS_ENV, envValue: params154 + "&v=1&c=web&f=json"},
		"trailing slash":          {url: address154 + "/", params: params154},
		"trailing slash alone":    {url: address154 + "/", reason: "is missing"},
		"no scheme":               {url: "secret-host", params: params154, reason: "subsonic.url must be an HTTP(S) base URL"},
		"credentials in address":  {url: "http://secret-user:secret-password@localhost", params: params154, reason: "without userinfo"},
		"unreadable":              {url: address154, params: "u=secret-user%zz", reason: "not a readable query string"},
		"mixed authentication":    {url: address154, params: "u=secret-user&p=secret&t=c&s=d", reason: "requires apiKey, or u"},
		"no secret":               {url: address154, params: "u=secret-user", reason: "requires apiKey, or u"},
		"reserved":                {url: address154, params: "u=secret-user&p=secret&query=x", reason: "remove query"},
		"key with user":           {url: address154, params: "apiKey=secret&u=secret-user", reason: "apiKey alone"},
		"empty key":               {url: address154, params: "apiKey=", reason: "empty or repeated"},
		"repeated key":            {url: address154, params: "apiKey=secret&apiKey=secret2", reason: "empty or repeated"},
	} {
		t.Run(name, func(t *testing.T) {
			env := map[string]string{}
			if tc.envKey != "" {
				env[tc.envKey] = tc.envValue
			}
			s, path := testSettingsStore(t, "schema_version=1\n[subsonic]\nurl=\""+tc.url+"\"\nparams=\""+tc.params+"\"\n", env)
			env[CONFIG_DIR_ENV] = strings.TrimSuffix(path, "/conf.toml")
			document, effective, err := prepareTOML(&envReader{getenv: func(k string) string { return env[k] }})
			if err != nil {
				t.Fatal(err)
			}
			c, err := loadConfig(func(k string) string { return effective[k] }, "test")
			if err != nil {
				t.Fatal(err)
			}
			notice := c.checkSubsonic(document)
			if c.subsonicEnabled != (tc.reason == "") || (notice == "") != (tc.reason == "") || !strings.Contains(notice, tc.reason) {
				t.Fatalf("enabled = %v, notice = %q", c.subsonicEnabled, notice)
			}
			if strings.Contains(notice, "secret") || strings.Contains(notice, "localhost") {
				t.Fatalf("notice shows a value: %q", notice)
			}
			s.active = managedFromConfig(c)
			state, err := s.Read(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if state.RestartRequired || state.Saved[SUBSONIC_URL_ENV] != strings.TrimRight(tc.url, "/") || state.Saved[SUBSONIC_PARAMS_ENV] != tc.params {
				t.Fatalf("restart = %v, saved = %q %q", state.RestartRequired, state.Saved[SUBSONIC_URL_ENV], state.Saved[SUBSONIC_PARAMS_ENV])
			}
		})
	}
}

// TestSubsonicProblemSave154 refuses an edit that leaves unusable settings, while a problem already stored
// does not block another setting and can be corrected or removed.
func TestSubsonicProblemSave154(t *testing.T) {
	ctx := context.Background()
	for name, updates := range map[string]map[string]string{
		"address only":    {SUBSONIC_URL_ENV: address154},
		"parameters only": {SUBSONIC_PARAMS_ENV: params154},
		"no scheme":       {SUBSONIC_URL_ENV: "localhost", SUBSONIC_PARAMS_ENV: params154},
		"unreadable":      {SUBSONIC_URL_ENV: address154, SUBSONIC_PARAMS_ENV: "u=%zz"},
		"no secret":       {SUBSONIC_URL_ENV: address154, SUBSONIC_PARAMS_ENV: "u=a"},
	} {
		s, _ := testSettingsStore(t, "schema_version=1\n", nil)
		before, err := s.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Save(ctx, before.Revision, updates); !errors.Is(err, ErrInvalidSettings) {
			t.Fatalf("%s: %v", name, err)
		}
		if after, err := s.Read(ctx); err != nil || after.Revision != before.Revision {
			t.Fatalf("%s: the refused edit changed the file: %v", name, err)
		}
	}
	for _, stored := range []string{`url="` + address154 + `"`, `url="localhost"`} {
		for name, updates := range map[string]map[string]string{
			"another setting": {LOG_LEVEL_ENV: "debug"},
			"correct":         {SUBSONIC_URL_ENV: address154, SUBSONIC_PARAMS_ENV: params154},
			"remove":          {SUBSONIC_URL_ENV: ""},
		} {
			s, _ := testSettingsStore(t, "schema_version=1\n[subsonic]\n"+stored+"\n", nil)
			before, err := s.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.Save(ctx, before.Revision, updates); err != nil {
				t.Fatalf("%s, %s: %v", stored, name, err)
			}
		}
	}
}
