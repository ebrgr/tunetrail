package engine

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ebrgr/tunetrail/internal/relay"
	"github.com/stretchr/testify/require"
)

// TestProfileRelayAdministration exercises replacement forms, destination policy and upstream failures.
func TestProfileRelayAdministration(t *testing.T) {
	a := newProfileTestApp(t)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		require.Equal(t, "GET", r.Method)
		require.Equal(t, "/1/validate-token", r.URL.Path)
		require.Empty(t, r.URL.RawQuery)
		w.Header().Set("Content-Type", "application/json")
		switch r.Header.Get("Authorization") {
		case "Token external-token":
			fmt.Fprint(w, `{"valid":true,"user_name":"external-user"}`)
		case "Token redirect":
			http.Redirect(w, r, "https://example.invalid/never-forward-token", http.StatusFound)
		case "Token invalid-json":
			fmt.Fprint(w, `not json`)
		default:
			fmt.Fprint(w, `{"valid":false}`)
		}
	}))
	defer server.Close()
	post := func(op, raw, token string) *httptest.ResponseRecorder {
		return relayForm268(t, a, "/account/relay", a.cookie, 1, "default", op, raw, token, nil)
	}
	raw := server.URL + "/1/"
	require.Equal(t, 422, post("test", raw, "external-token").Code)
	require.Equal(t, 303, post("save", raw, "external-token").Code)
	require.Equal(t, 422, post("test", raw, "external-token").Code)
	require.Zero(t, calls.Load())
	host := strings.TrimPrefix(server.URL, "http://")
	require.NoError(t, a.store.SetRelayPermission(t.Context(), 1, relay.Permission{HostPort: host, HTTP: true}))
	require.NoError(t, a.store.SetRelayPermission(t.Context(), 1, relay.Permission{HostPort: host, Private: true, Prefix: netip.MustParsePrefix("127.0.0.1/32")}))
	w := post("test", raw, "external-token")
	require.Equal(t, 200, w.Code, w.Body.String())
	require.EqualValues(t, 1, calls.Load())
	for _, token := range []string{"invalid", "redirect", "invalid-json"} {
		require.Equal(t, 303, post("save", raw, token).Code)
		require.Equal(t, 422, post("test", raw, token).Code)
	}
	for _, bad := range []string{"file:///tmp/test", "https://example.com/1?token=x"} {
		require.Equal(t, 400, post("save", bad, "x").Code)
		require.Equal(t, 400, post("test", bad, "x").Code)
	}
	require.Equal(t, 303, post("remove", "", "").Code)
	page := taskRequest139(a, "GET", "/account/relay", a.cookie, nil, nil)
	require.Contains(t, page.Body.String(), "Not configured")
	require.NotContains(t, page.Body.String(), "external-token")
}
