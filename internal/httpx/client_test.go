package httpx

import (
	"net/http"
	"testing"
)

// TestClientKey115: one client has one key, whatever the form in which its address arrives.
func TestClientKey115(t *testing.T) {
	for address, want := range map[string]string{
		"203.0.113.5:99":            "203.0.113.5",
		"203.0.113.5":               "203.0.113.5",
		"[::ffff:203.0.113.5]:99":   "203.0.113.5",
		"[2001:db8:0:1::5]:99":      "2001:db8:0:1::/64",
		"2001:db8:0:1:ffff::9":      "2001:db8:0:1::/64",
		"[2001:db8:0:2::5]:99":      "2001:db8:0:2::/64",
		"[fe80::1%eth0]:99":         "fe80::/64",
		"not an address":            "not an address",
		"":                          "",
		"[::1]:99":                  "::/64",
		"[::ffff:203.0.113.5%x]:99": "203.0.113.5",
	} {
		if got := ClientKey(&http.Request{RemoteAddr: address}); got != want {
			t.Errorf("%q: key %q, want %q", address, got, want)
		}
	}
}
