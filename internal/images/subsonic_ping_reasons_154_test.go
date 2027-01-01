package images

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestSubsonicProbeReasons154 words each failure for the startup log. Neither the address, the credentials nor
// the text sent by the server appears in it.
func TestSubsonicProbeReasons154(t *testing.T) {
	const params = "u=secret-user&p=secret-password"
	for code, want := range map[int]string{
		10: "parameter is missing", 40: "wrong username or password", 41: "method is not supported", 43: "more than one",
		44: "invalid API key", 50: "not authorized", 0: "unexpected error",
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, `{"subsonic-response":{"status":"failed","error":{"code":%d,"message":"secret-user is wrong"}}}`, code)
		}))
		err := TestSubsonic(t.Context(), srv.URL, params, "fixture-client")
		srv.Close()
		require.ErrorContains(t, err, want)
		require.NotContains(t, err.Error(), "secret")
	}
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	err := TestSubsonic(t.Context(), closed.URL, params, "fixture-client")
	require.ErrorContains(t, err, "refused the connection")
	require.NotContains(t, err.Error(), "127.0.0.1")
	// A resolver without a server fails the real name lookup inside this computer (#159).
	system := net.DefaultResolver
	t.Cleanup(func() { net.DefaultResolver = system })
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("no name server in tests")
	}}
	err = TestSubsonic(t.Context(), "http://secret-host.invalid", params, "fixture-client")
	require.ErrorContains(t, err, "Subsonic connection unavailable: the server name was not found")
	require.NotContains(t, err.Error(), "secret")
	expired, cancel := context.WithTimeout(t.Context(), 0)
	defer cancel()
	require.ErrorContains(t, TestSubsonic(expired, closed.URL, params, "fixture-client"), "did not answer in time")
}
