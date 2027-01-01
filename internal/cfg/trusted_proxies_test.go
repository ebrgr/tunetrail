package cfg

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// loadProxies115 resolves the setting as Load does, from a fake environment.
func loadProxies115(env map[string]string) (string, error) {
	reader, err := scanEnvironment(envMap(env))
	if err != nil {
		return "", err
	}
	loaded, err := loadConfig(func(k string) string { v, _ := reader.get(k); return v }, "test")
	if reader.err != nil {
		return "", reader.err
	}
	if err != nil {
		return "", err
	}
	return fmt.Sprint(loaded.trustedProxies), nil
}

// TestTrustedProxies115 covers the accepted forms, the empty default and the file form.
func TestTrustedProxies115(t *testing.T) {
	for value, want := range map[string]string{
		"":                                    "[]",
		" , ":                                 "[]",
		"127.0.0.1":                           "[127.0.0.1/32]",
		"172.18.0.5/16, ::1 ,,2001:db8::/32":  "[172.18.0.0/16 ::1/128 2001:db8::/32]",
		"::ffff:10.0.0.1,::ffff:10.0.0.0/104": "[10.0.0.1/32 10.0.0.0/8]",
	} {
		got, err := loadProxies115(map[string]string{TRUSTED_PROXIES_ENV: value})
		if err != nil || got != want {
			t.Errorf("%q: %s, %v; want %s", value, got, err, want)
		}
	}
	file := filepath.Join(t.TempDir(), "proxies")
	if err := os.WriteFile(file, []byte("10.0.0.1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := loadProxies115(map[string]string{TRUSTED_PROXIES_ENV + "_FILE": file}); err != nil || got != "[10.0.0.1/32]" {
		t.Errorf("file: %s, %v", got, err)
	}
	// The name is new, so the old prefix means nothing.
	if got, err := loadProxies115(map[string]string{"KOITO_TRUSTED_PROXIES": "10.0.0.1"}); err != nil || got != "[]" {
		t.Errorf("old prefix: %s, %v", got, err)
	}
	for _, name := range []string{TRUSTED_PROXIES_ENV, TRUSTED_PROXIES_ENV + "_FILE"} {
		if !slices.Contains(EnvironmentNames(), name) {
			t.Errorf("%s is not cleared by tests", name)
		}
	}
}

// TestTrustedProxiesInvalid115: an unusable list stops the startup and says which item is wrong.
func TestTrustedProxiesInvalid115(t *testing.T) {
	for value, reason := range map[string]string{
		"10.0.0.1,proxy.local": `"proxy.local" is not an IP address`,
		"10.0.0.0/33":          "is not an IP address",
		"10.0.0.1:80":          "is not an IP address",
		"fe80::1%eth0":         "is not an IP address",
		"10.0.0.1 10.0.0.2":    "is not an IP address",
		"0.0.0.0/0":            "includes every address",
		"10.0.0.1/0":           "includes every address",
		"::/0":                 "includes every address",
		"::ffff:0.0.0.0/96":    "includes every address",
	} {
		_, err := loadProxies115(map[string]string{TRUSTED_PROXIES_ENV: value})
		if err == nil || !strings.Contains(err.Error(), reason) || !strings.Contains(err.Error(), TRUSTED_PROXIES_ENV) {
			t.Errorf("%q: %v", value, err)
		}
	}
	if _, err := loadProxies115(map[string]string{TRUSTED_PROXIES_ENV + "_FILE": "/nonexistent/proxies"}); err == nil {
		t.Error("an unreadable file must stop the startup")
	}
}
