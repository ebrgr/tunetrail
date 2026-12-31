package settings

import (
	"strings"
	"testing"
)

// TestSubsonicQuery checks the normalization shared by the three Subsonic clients (#97).
func TestSubsonicQuery(t *testing.T) {
	for params, want := range map[string]string{
		"":                             "",
		"u=a&t=b&s=c":                  "u=a&t=b&s=c",
		"?u=a&t=b&s=c":                 "u=a&t=b&s=c",
		"u=a&t=b&s=c&v=1.16.1&c=x&f=y": "u=a&t=b&s=c",
		"?v=1.16.1&apiKey=key":         "apiKey=key",
		"apiKey=k%2Be%26y&&custom=1":   "apiKey=k%2Be%26y&custom=1",
		"u=a&p=b#c":                    "u=a&p=b%23c",
	} {
		if got, err := SubsonicQuery(params); err != nil || got != want {
			t.Errorf("SubsonicQuery(%q) = %q, %v; want %q", params, got, err, want)
		}
	}
	if _, err := SubsonicQuery("apiKey=fictional-secret%zz"); err == nil || strings.Contains(err.Error(), "fictional-secret") {
		t.Fatalf("malformed parameters: %v", err)
	}
}
