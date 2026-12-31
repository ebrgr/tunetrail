package cfg

import "testing"

// TestSubsonicEnvironment keeps working environment-only settings, and turns Subsonic off without an error for
// unusable ones (#100, #154).
func TestSubsonicEnvironment(t *testing.T) {
	const address = "http://navidrome.example/base/"
	for _, tc := range []struct {
		name, url, params string
		enabled, off      bool
	}{
		{"unset", "", "", false, false},
		{"token", address, "u=a&t=b&s=c", true, false},
		{"copied from a browser request", address, "u=a&t=b&s=c&v=1.16.1&c=web&f=json", true, false},
		{"other authentication", address, "apiKey=x", true, false},
		{"key copied from a browser request", address, "?apiKey=x&v=1.16.1&c=web&f=json", true, false},
		{"key with a username", address, "apiKey=x&u=a", true, false},
		{"address only", address, "", false, true},
		{"parameters only", "", "u=a&t=b&s=c", false, true},
		{"address without scheme", "navidrome.example", "u=a&t=b&s=c", false, true},
		{"malformed parameters", address, "u=%zz", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{CONFIG_DIR_ENV: t.TempDir(), SUBSONIC_URL_ENV: tc.url, SUBSONIC_PARAMS_ENV: tc.params}
			c, err := loadConfig(func(k string) string { return env[k] }, "test")
			if err != nil {
				t.Fatal(err)
			}
			if notice := c.checkSubsonic(&Document{}); (notice != "") != tc.off {
				t.Fatalf("notice = %q", notice)
			}
			if c.subsonicEnabled != tc.enabled || c.subsonicParams != tc.params {
				t.Fatalf("enabled = %v, params = %q", c.subsonicEnabled, c.subsonicParams)
			}
		})
	}
}
