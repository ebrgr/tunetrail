package middleware

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync"
	"testing"

	"github.com/ebrgr/tunetrail/internal/httpx"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
)

func prefixes115(list ...string) []netip.Prefix {
	var out []netip.Prefix
	for _, p := range list {
		out = append(out, netip.MustParsePrefix(p))
	}
	return out
}

// TestClientAddress115 covers which address reaches the limits for each connection and header.
func TestClientAddress115(t *testing.T) {
	proxies := prefixes115("10.0.0.0/8", "192.0.2.10/32", "fd00::/8", "fe80::/10")
	for name, tc := range map[string]struct {
		trusted   []netip.Prefix
		peer      string
		forwarded []string
		want      string // the resolved address; empty when RemoteAddr must stay untouched
	}{
		"no setting ignores the header":       {nil, "10.0.0.1:99", []string{"203.0.113.5"}, ""},
		"untrusted connection":                {proxies, "198.51.100.1:99", []string{"203.0.113.5"}, ""},
		"trusted proxy without the header":    {proxies, "10.0.0.1:99", nil, ""},
		"one proxy":                           {proxies, "10.0.0.1:99", []string{"203.0.113.5"}, "203.0.113.5"},
		"values sent by the client are left":  {proxies, "10.0.0.1:99", []string{"1.1.1.1, 10.9.9.9, 203.0.113.5"}, "203.0.113.5"},
		"several proxies":                     {proxies, "10.0.0.1:99", []string{"1.1.1.1, 203.0.113.5, 192.0.2.10, 10.0.0.2"}, "203.0.113.5"},
		"several header lines":                {proxies, "10.0.0.1:99", []string{"1.1.1.1", "203.0.113.5, 192.0.2.10", "10.0.0.2"}, "203.0.113.5"},
		"empty entries":                       {proxies, "10.0.0.1:99", []string{"203.0.113.5, ,", "", " , 10.0.0.2,"}, "203.0.113.5"},
		"only empty entries":                  {proxies, "10.0.0.1:99", []string{" , "}, ""},
		"malformed entry keeps the proxy":     {proxies, "10.0.0.1:99", []string{"203.0.113.5, unknown"}, ""},
		"malformed entry after another proxy": {proxies, "10.0.0.1:99", []string{"203.0.113.5, <x>, 10.0.0.2"}, "10.0.0.2"},
		"every address trusted":               {proxies, "10.0.0.1:99", []string{"10.0.0.3, 10.0.0.2"}, "10.0.0.3"},
		"IPv4 with port":                      {proxies, "10.0.0.1:99", []string{"203.0.113.5:4711"}, "203.0.113.5"},
		"IPv6":                                {proxies, "10.0.0.1:99", []string{"2001:db8::5"}, "2001:db8::5"},
		"IPv6 in brackets":                    {proxies, "10.0.0.1:99", []string{"[2001:db8::5]"}, "2001:db8::5"},
		"IPv6 with port":                      {proxies, "10.0.0.1:99", []string{"[2001:db8::5]:4711"}, "2001:db8::5"},
		"IPv6 with zone":                      {proxies, "10.0.0.1:99", []string{"203.0.113.5, fd00::2%eth0"}, "203.0.113.5"},
		"mapped hop is the trusted IPv4":      {proxies, "10.0.0.1:99", []string{"203.0.113.5, ::ffff:10.0.0.2"}, "203.0.113.5"},
		"mapped client":                       {proxies, "10.0.0.1:99", []string{"::ffff:203.0.113.5"}, "203.0.113.5"},
		"mapped connection":                   {proxies, "[::ffff:10.0.0.1]:99", []string{"203.0.113.5"}, "203.0.113.5"},
		"zoned connection":                    {proxies, "[fe80::1%eth0]:99", []string{"203.0.113.5"}, "203.0.113.5"},
		"unreadable connection":               {proxies, "@", []string{"203.0.113.5"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/", nil)
			r.RemoteAddr = tc.peer
			r.Header["X-Forwarded-For"] = tc.forwarded
			// These never count, not even from a trusted proxy.
			r.Header.Set("X-Real-IP", "9.9.9.9")
			r.Header.Set("True-Client-IP", "9.9.9.9")
			r.Header.Set("Forwarded", "for=9.9.9.9")
			l := zerolog.Nop()
			ClientAddress(tc.trusted, &l)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				if tc.want == "" {
					require.Equal(t, tc.peer, r.RemoteAddr)
					return
				}
				require.Equal(t, tc.want, httpx.RemoteAddress(r).String())
				require.Equal(t, netip.AddrPortFrom(netip.MustParseAddr(tc.want), 0).String(), r.RemoteAddr)
			})).ServeHTTP(httptest.NewRecorder(), r)
		})
	}
}

// TestForwardedHeaderNotice115 proves that the hint about the setting appears once, and only for a
// connection that can be the person's own proxy.
func TestForwardedHeaderNotice115(t *testing.T) {
	var out bytes.Buffer
	l := zerolog.New(&out)
	h := ClientAddress(prefixes115("10.0.0.1/32"), &l)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	send := func(peer, forwarded string) {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = peer
		if forwarded != "" {
			r.Header.Set("X-Forwarded-For", forwarded)
		}
		h.ServeHTTP(httptest.NewRecorder(), r)
	}
	send("198.51.100.1:99", "203.0.113.5") // from the internet
	send("10.0.0.1:99", "203.0.113.5")     // already trusted
	send("10.0.0.1:99", "unknown")
	send("172.18.0.1:99", "") // nothing was forwarded
	require.Empty(t, out.String())

	var wg sync.WaitGroup
	for i := range 50 {
		wg.Go(func() { send("172.18.0.1:99", fmt.Sprintf("203.0.113.%d", i)) })
	}
	wg.Wait()
	require.Equal(t, 1, bytes.Count(out.Bytes(), []byte("\n")), out.String())
	require.Contains(t, out.String(), "TUNETRAIL_TRUSTED_PROXIES=172.18.0.1")
	require.NotContains(t, out.String(), "203.0.113", "the header is written by others and stays out of the log")
}
