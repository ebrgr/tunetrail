package relay

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestUserAgentsInOneProcess sends each request kind with two identifications in the same process (#163).
func TestUserAgentsInOneProcess(t *testing.T) {
	agents := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		agents <- r.UserAgent()
		_, _ = io.WriteString(w, `{"valid":true,"user_name":"listener"}`)
	}))
	defer server.Close()
	allow := allowFunc(func(_ string, ip netip.Addr) bool { return ip.IsLoopback() })
	first, second := NewDeliverer("agent-first", allow, nil), NewDeliverer("agent-second", allow, nil)
	for range 2 { // Alternate them, so that a shared value would show.
		for want, deliverer := range map[string]*Deliverer{"agent-first": first, "agent-second": second} {
			require.Equal(t, Success, deliverer.Deliver(t.Context(), server.URL+"/submit-listens", fixtureToken, nil).Class)
			require.Equal(t, want, <-agents)
			_, err := deliverer.Test(t.Context(), server.URL, fixtureToken)
			require.NoError(t, err)
			require.Equal(t, want, <-agents)
			_, err = Client{UserAgent: want}.Test(t.Context(), server.URL, fixtureToken)
			require.NoError(t, err)
			require.Equal(t, want, <-agents)
		}
	}
}
