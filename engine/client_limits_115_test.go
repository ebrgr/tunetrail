package engine

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/engine/middleware"
	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
)

// app115 serves the production routes behind the client address middleware of the engine.
func app115(t *testing.T, trusted ...netip.Prefix) (*profileTestApp, http.Handler) {
	t.Helper()
	a := newProfileTestApp(t)
	l := zerolog.Nop()
	return a, middleware.ClientAddress(trusted, &l)(a.router)
}

// signIn115 posts to the sign-in route. Without a form token an accepted attempt is refused later, so
// only 429 means that a limit was reached.
func signIn115(h http.Handler, peer, forwarded string) int {
	r := httptest.NewRequest("POST", "http://koito.test/admin/login", strings.NewReader("username=x&password=y"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.RemoteAddr = peer
	if forwarded != "" {
		for _, name := range []string{"X-Forwarded-For", "X-Real-IP", "True-Client-IP"} {
			r.Header.Set(name, forwarded)
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Code
}

// TestSignInForgedHeader115: with or without the setting, a new header value is not a new limit.
func TestSignInForgedHeader115(t *testing.T) {
	for name, trusted := range map[string][]netip.Prefix{"empty setting": nil, "untrusted connection": {netip.MustParsePrefix("10.0.0.1/32")}} {
		t.Run(name, func(t *testing.T) {
			_, h := app115(t, trusted...)
			for i := range 10 {
				require.NotEqual(t, 429, signIn115(h, "198.51.100.1:99", fmt.Sprintf("203.0.113.%d", i)))
			}
			require.Equal(t, 429, signIn115(h, "198.51.100.1:99", "203.0.113.99"))
			require.NotEqual(t, 429, signIn115(h, "198.51.100.2:99", ""), "another address still signs in")
		})
	}
}

// TestSignInBehindProxy115: each client of a trusted proxy has its own limit, for IPv4 and IPv6, and the
// values it writes itself in the header change nothing.
func TestSignInBehindProxy115(t *testing.T) {
	_, h := app115(t, netip.MustParsePrefix("10.0.0.1/32"))
	for _, client := range [][2]string{{"203.0.113.5", "203.0.113.6"}, {"2001:db8:0:1::5", "2001:db8:0:2::5"}} {
		for i := range 10 {
			require.NotEqual(t, 429, signIn115(h, "10.0.0.1:99", fmt.Sprintf("192.0.2.%d, %s", i, client[0])))
		}
		require.Equal(t, 429, signIn115(h, "10.0.0.1:99", "192.0.2.99, "+client[0]))
		require.NotEqual(t, 429, signIn115(h, "10.0.0.1:99", client[1]))
	}
}

// TestStreamLimitsUseClientAddress115: both live stream limits count the address found by the middleware.
func TestStreamLimitsUseClientAddress115(t *testing.T) {
	_, h := app115(t, netip.MustParsePrefix("10.0.0.1/32"))
	for path, budget := range map[string]struct {
		hold    func(int32, string) (<-chan struct{}, func(), bool)
		max     int
		refused string
	}{
		"/default/events":                  {listening.Subscribe, listening.MaxStreamsPerClient, "retry: 60000"},
		displayEvents392 + "?user=default": {listening.SubscribeDevice, listening.MaxDeviceStreamsPerClient, "too many open streams"},
	} {
		// Fill the budget of one IPv6 network; any other address of it must then be refused.
		for range budget.max {
			_, release, ok := budget.hold(1, "2001:db8:0:1::/64")
			require.True(t, ok)
			defer release()
		}
		get := func(peer, forwarded string) string {
			r := httptest.NewRequest("GET", "http://koito.test"+path, nil)
			r.RemoteAddr = peer
			r.Header.Set("X-Forwarded-For", forwarded)
			// An accepted stream ends by itself after this time.
			ctx, cancel := context.WithTimeout(r.Context(), 200*time.Millisecond)
			defer cancel()
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r.WithContext(ctx))
			return w.Body.String()
		}
		require.Contains(t, get("10.0.0.1:99", "2001:db8:0:1::77"), budget.refused, path)
		require.NotContains(t, get("10.0.0.1:99", "2001:db8:0:2::77"), budget.refused, path)
		require.NotContains(t, get("198.51.100.1:99", "2001:db8:0:1::77"), budget.refused, path)
	}
}

// TestEngineIgnoresForwardedHeaders115 checks the wiring of the server started by TestMain, which has no
// trusted proxy: different headers on one connection address share the ListenBrainz budget.
func TestEngineIgnoresForwardedHeaders115(t *testing.T) {
	remaining := func(address string) string {
		r, err := http.NewRequestWithContext(t.Context(), "GET", "http://"+cfg.ListenAddr()+"/apis/listenbrainz/1/validate-token", nil)
		require.NoError(t, err)
		for _, name := range []string{"X-Forwarded-For", "X-Real-IP", "True-Client-IP"} {
			r.Header.Set(name, address)
		}
		response, err := http.DefaultClient.Do(r)
		require.NoError(t, err)
		require.NoError(t, response.Body.Close())
		return response.Header.Get("X-RateLimit-Remaining") + " " + response.Header.Get("X-RateLimit-Reset")
	}
	// With a budget per header, both answers would be the same whenever the window did not change.
	first, second := remaining("203.0.113.5"), remaining("203.0.113.6")
	require.NotEqual(t, first, second)
}
