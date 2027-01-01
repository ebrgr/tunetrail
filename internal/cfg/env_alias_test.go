package cfg

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// envMap is a fake environment for the precedence tests (ISSUE-111).
func envMap(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func secretFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestResolveEnvPrecedence covers every row of the table in env_alias.go for a
// plain variable and its _FILE form, in both prefixes.
func TestResolveEnvPrecedence(t *testing.T) {
	key := LOG_LEVEL_ENV
	file := func(v string) string { return secretFile(t, v+"\n") }
	for _, tc := range []struct {
		name       string
		env        map[string]string
		value      string
		source     string
		origin     Origin
		notice     string
		errContain string
	}{
		{"none", nil, "", "", OriginDefault, "", ""},
		{"new only", map[string]string{"TUNETRAIL_LOG_LEVEL": "debug"}, "debug", "TUNETRAIL_LOG_LEVEL", OriginEnvironment, "", ""},
		{"new file only", map[string]string{"TUNETRAIL_LOG_LEVEL_FILE": file("warn")}, "warn", "TUNETRAIL_LOG_LEVEL_FILE", OriginFile, "", ""},
		{"old only", map[string]string{"KOITO_LOG_LEVEL": "debug"}, "debug", "KOITO_LOG_LEVEL", OriginEnvironment, "rename it to TUNETRAIL_LOG_LEVEL", ""},
		{"old file only", map[string]string{"KOITO_LOG_LEVEL_FILE": file("warn")}, "warn", "KOITO_LOG_LEVEL_FILE", OriginFile, "rename it to TUNETRAIL_LOG_LEVEL_FILE", ""},
		{"both equal", map[string]string{"TUNETRAIL_LOG_LEVEL": "info", "KOITO_LOG_LEVEL": "info"}, "info", "TUNETRAIL_LOG_LEVEL", OriginEnvironment, "remove the deprecated KOITO_LOG_LEVEL", ""},
		{"new file equals old", map[string]string{"TUNETRAIL_LOG_LEVEL_FILE": file("info"), "KOITO_LOG_LEVEL": "info"}, "info", "TUNETRAIL_LOG_LEVEL_FILE", OriginFile, "remove the deprecated KOITO_LOG_LEVEL", ""},
		{"both differ", map[string]string{"TUNETRAIL_LOG_LEVEL": "info", "KOITO_LOG_LEVEL": "debug"}, "", "", "", "", "TUNETRAIL_LOG_LEVEL and KOITO_LOG_LEVEL differ"},
		{"file and plain differ", map[string]string{"TUNETRAIL_LOG_LEVEL_FILE": file("warn"), "KOITO_LOG_LEVEL": "debug"}, "", "", "", "", "TUNETRAIL_LOG_LEVEL_FILE and KOITO_LOG_LEVEL differ"},
		{"comparison is exact", map[string]string{"TUNETRAIL_LOG_LEVEL": "INFO", "KOITO_LOG_LEVEL": "info"}, "", "", "", "", "differ"},
		{"empty counts as absent", map[string]string{"TUNETRAIL_LOG_LEVEL": "", "KOITO_LOG_LEVEL": "debug"}, "debug", "KOITO_LOG_LEVEL", OriginEnvironment, "rename", ""},
		{"empty file content is present", map[string]string{"TUNETRAIL_LOG_LEVEL_FILE": file("")}, "", "TUNETRAIL_LOG_LEVEL_FILE", OriginFile, "", ""},
		{"unreadable old file fails closed", map[string]string{"TUNETRAIL_LOG_LEVEL": "info", "KOITO_LOG_LEVEL_FILE": "/nonexistent/secret"}, "", "", "", "", "cannot read KOITO_LOG_LEVEL_FILE"},
		{"unreadable new file", map[string]string{"TUNETRAIL_LOG_LEVEL_FILE": "/nonexistent/secret"}, "", "", "", "", "cannot read TUNETRAIL_LOG_LEVEL_FILE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, notice, err := resolveEnv(envMap(tc.env), key)
			if tc.errContain != "" {
				if err == nil || !strings.Contains(err.Error(), tc.errContain) {
					t.Fatalf("error %v, want %q", err, tc.errContain)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.value != tc.value || got.source != tc.source || got.origin != tc.origin {
				t.Fatalf("got %+v", got)
			}
			if (tc.notice == "") != (notice == "") || !strings.Contains(notice, tc.notice) {
				t.Fatalf("notice %q, want %q", notice, tc.notice)
			}
		})
	}
}

// TestConflictNeverRevealsValues: secrets must not reach stderr through the error.
func TestConflictNeverRevealsValues(t *testing.T) {
	for _, env := range []map[string]string{
		{"TUNETRAIL_DEFAULT_PASSWORD": "new-secret-value", "KOITO_DEFAULT_PASSWORD": "old-secret-value"},
		{"TUNETRAIL_DEFAULT_PASSWORD_FILE": secretFile(t, "new-secret-value"), "KOITO_DEFAULT_PASSWORD": "old-secret-value"},
		{"TUNETRAIL_SUBSONIC_PARAMS": "u=a&p=new-secret-value", "KOITO_SUBSONIC_PARAMS": "u=a&p=old-secret-value"},
	} {
		_, err := scanEnvironment(envMap(env))
		if err == nil {
			t.Fatal("conflict accepted")
		}
		if strings.Contains(err.Error(), "secret-value") {
			t.Fatalf("error reveals a value: %v", err)
		}
	}
}

// TestScanDetectsConflictInUnreadKey: a conflict in a key that configuration loading
// may not read must still stop startup.
func TestScanDetectsConflictInUnreadKey(t *testing.T) {
	_, err := scanEnvironment(envMap(map[string]string{"TUNETRAIL_LASTFM_API_KEY": "a", "KOITO_LASTFM_API_KEY": "b"}))
	if err == nil || !strings.Contains(err.Error(), "LASTFM_API_KEY") {
		t.Fatalf("conflict in an unread key not detected: %v", err)
	}
}

// TestScanCollectsOneNoticePerVariable: notices come from the startup scan only.
func TestScanCollectsOneNoticePerVariable(t *testing.T) {
	reader, err := scanEnvironment(envMap(map[string]string{"KOITO_LOG_LEVEL": "debug", "KOITO_SKIP_IMPORT": "true", "TUNETRAIL_BIND_ADDR": "127.0.0.1"}))
	if err != nil {
		t.Fatal(err)
	}
	// Reading the same keys again (as configuration loading does) adds nothing.
	reader.get(LOG_LEVEL_ENV)
	reader.get(SKIP_IMPORT_ENV)
	if len(reader.notices) != 2 {
		t.Fatalf("notices %q", reader.notices)
	}
}

// TestLegacyOnlyKeysHaveNoAlias: obsolete keys are not given TUNETRAIL_* names.
func TestLegacyOnlyKeysHaveNoAlias(t *testing.T) {
	for _, key := range []string{WEB_UI_ENV, DATABASE_URL_ENV, SQLITE_ENABLED} {
		if CurrentName(key) != key {
			t.Fatalf("%s has an alias", key)
		}
		got, _, _ := resolveEnv(envMap(map[string]string{"TUNETRAIL_" + strings.TrimPrefix(key, "KOITO_"): "x"}), key)
		if got.origin != OriginDefault {
			t.Fatalf("%s accepted the TUNETRAIL_ name", key)
		}
	}
	if len(aliasedKeys) != 24 {
		t.Fatalf("%d aliased keys, want 24", len(aliasedKeys))
	}
}

// TestLoadConfigAcceptsNewNames: configuration loading sees TUNETRAIL_* values.
func TestLoadConfigAcceptsNewNames(t *testing.T) {
	reader, err := scanEnvironment(envMap(map[string]string{"TUNETRAIL_LISTEN_PORT": "4999", "TUNETRAIL_LOG_LEVEL": "warn"}))
	if err != nil {
		t.Fatal(err)
	}
	c, err := loadConfig(func(k string) string { v, _ := reader.get(k); return v }, "test")
	if err != nil {
		t.Fatal(err)
	}
	if c.listenPort != 4999 || c.logLevel != 2 {
		t.Fatalf("port %d level %d", c.listenPort, c.logLevel)
	}
}

// TestRemovedLoginGateNotices covers the ISSUE-197 startup warning for every
// spelling the removed LOGIN_GATE setting accepted: presence produces exactly
// one notice, never an error, and the defined value never appears in it.
func TestRemovedLoginGateNotices(t *testing.T) {
	for _, tc := range []struct {
		name       string
		env        map[string]string
		wantNotice bool
	}{
		{"absent", nil, false},
		{"empty counts as absent", map[string]string{"TUNETRAIL_LOGIN_GATE": ""}, false},
		{"TUNETRAIL spelling", map[string]string{"TUNETRAIL_LOGIN_GATE": "secret-value-a"}, true},
		{"KOITO spelling", map[string]string{"KOITO_LOGIN_GATE": "secret-value-b"}, true},
		{"TUNETRAIL file spelling", map[string]string{"TUNETRAIL_LOGIN_GATE_FILE": secretFile(t, "secret-value-c")}, true},
		{"KOITO file spelling", map[string]string{"KOITO_LOGIN_GATE_FILE": secretFile(t, "secret-value-d")}, true},
		{"conflicting values still notice", map[string]string{"TUNETRAIL_LOGIN_GATE": "secret-value-e", "KOITO_LOGIN_GATE": "secret-value-f"}, true},
		{"unreadable file still notice", map[string]string{"KOITO_LOGIN_GATE_FILE": "/nonexistent/gate-file"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader, err := scanEnvironment(envMap(tc.env))
			if err != nil {
				t.Fatalf("removed variable must not fail startup: %v", err)
			}
			got := strings.Join(reader.notices, "\n")
			if !tc.wantNotice {
				if strings.Contains(got, "LOGIN_GATE") {
					t.Fatalf("unexpected notice %q", got)
				}
				return
			}
			if len(reader.notices) != 1 {
				t.Fatalf("%d notices, want exactly one: %q", len(reader.notices), got)
			}
			if !strings.Contains(got, "is still defined and will be ignored") ||
				!strings.Contains(got, "Require login to view listens") {
				t.Fatalf("notice %q does not explain the removal", got)
			}
			for name, value := range tc.env {
				if value == "" {
					continue
				}
				if strings.Contains(got, value) {
					t.Fatalf("notice %q reveals the value of %s", got, name)
				}
			}
		})
	}
}

// TestRemovedLoginGateLoads: configuration loading ignores a defined removed
// variable and the server configuration keeps its defaults.
func TestRemovedLoginGateLoads(t *testing.T) {
	reader, err := scanEnvironment(envMap(map[string]string{"TUNETRAIL_LOGIN_GATE": "true"}))
	if err != nil {
		t.Fatal(err)
	}
	if len(reader.notices) != 1 {
		t.Fatalf("notices %q, want one removal notice", reader.notices)
	}
	c, err := loadConfig(func(k string) string { v, _ := reader.get(k); return v }, "test")
	if err != nil {
		t.Fatalf("loading with a removed variable failed: %v", err)
	}
	if c == nil {
		t.Fatal("nil config")
	}
}

// TestRemovedRelayVariables: every spelling of the removed environment relay produces one notice that
// names it and never its value, loads without error and is not read as configuration (ISSUE-255).
func TestRemovedRelayVariables(t *testing.T) {
	for _, setting := range []string{"ENABLE_LBZ_RELAY", "LBZ_RELAY_URL", "LBZ_RELAY_TOKEN"} {
		for _, name := range []string{"TUNETRAIL_" + setting, "KOITO_" + setting, "TUNETRAIL_" + setting + "_FILE", "KOITO_" + setting + "_FILE"} {
			reader, err := scanEnvironment(envMap(map[string]string{name: "/nonexistent/secret-value"}))
			if err != nil {
				t.Fatalf("%s must not fail startup: %v", name, err)
			}
			if len(reader.notices) != 1 || !strings.Contains(reader.notices[0], name+" is still defined and will be ignored") ||
				!strings.Contains(reader.notices[0], "profile settings") || strings.Contains(reader.notices[0], "secret-value") {
				t.Fatalf("%s: notices %q", name, reader.notices)
			}
			if _, err := loadConfig(func(k string) string { v, _ := reader.get(k); return v }, "test"); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if !slices.Contains(EnvironmentNames(), name) {
				t.Fatalf("%s is not cleared by tests", name)
			}
		}
	}
	// Different values under both prefixes no longer stop startup.
	reader, err := scanEnvironment(envMap(map[string]string{"TUNETRAIL_LBZ_RELAY_TOKEN": "secret-value-a", "KOITO_LBZ_RELAY_TOKEN": "secret-value-b"}))
	if err != nil || len(reader.notices) != 1 || strings.Contains(reader.notices[0], "secret-value") {
		t.Fatalf("conflict: %v %q", err, reader.notices)
	}
}

// TestRemovedArtistSeparators: the setting that split guests out of a playing-now notice (#152) is
// reported once, without its value, and never stops startup.
func TestRemovedArtistSeparators(t *testing.T) {
	for _, name := range removedArtistSeparatorNames {
		reader, err := scanEnvironment(envMap(map[string]string{name: "/nonexistent/some-value"}))
		if err != nil {
			t.Fatalf("%s must not fail startup: %v", name, err)
		}
		if len(reader.notices) != 1 || !strings.Contains(reader.notices[0], name+" is still defined and will be ignored") ||
			strings.Contains(reader.notices[0], "some-value") {
			t.Fatalf("%s: notices %q", name, reader.notices)
		}
		if !slices.Contains(EnvironmentNames(), name) {
			t.Fatalf("%s is not cleared by tests", name)
		}
	}
}

// TestRemovedImportImages: the setting that had no effect on imports (#155) is reported once, without its
// value, and never stops startup, even with an unreadable file or different values under both prefixes.
func TestRemovedImportImages(t *testing.T) {
	cases := []map[string]string{{
		"TUNETRAIL_FETCH_IMAGES_DURING_IMPORT": "some-value-a", "KOITO_FETCH_IMAGES_DURING_IMPORT": "some-value-b",
	}}
	for _, name := range removedImportImageNames {
		cases = append(cases, map[string]string{name: "/nonexistent/some-value"})
		if !slices.Contains(EnvironmentNames(), name) {
			t.Fatalf("%s is not cleared by tests", name)
		}
	}
	for _, env := range cases {
		reader, err := scanEnvironment(envMap(env))
		if err != nil {
			t.Fatalf("%v must not fail startup: %v", env, err)
		}
		if len(reader.notices) != 1 || !strings.Contains(reader.notices[0], "will be ignored; it had no effect") ||
			strings.Contains(reader.notices[0], "some-value") {
			t.Fatalf("%v: notices %q", env, reader.notices)
		}
		for name := range env {
			if !strings.Contains(reader.notices[0], name) {
				t.Fatalf("%s is not named in %q", name, reader.notices[0])
			}
		}
		if _, err := loadConfig(func(k string) string { v, _ := reader.get(k); return v }, "test"); err != nil {
			t.Fatalf("%v: %v", env, err)
		}
	}
}
