package mbz

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestClientsKeepTheirOwnSettings uses two sets of settings in one process (#112): each client asks
// its own server, with its own User-Agent and at its own rate.
func TestClientsKeepTheirOwnSettings(t *testing.T) {
	open := func(agent string, rate int) (*MusicBrainzClient, chan string) {
		agents := make(chan string, 10)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			agents <- r.Header.Get("User-Agent")
			_, _ = w.Write([]byte(`{"title":"Song"}`))
		}))
		t.Cleanup(server.Close)
		client := NewMusicBrainzClient(ClientOpts{URL: server.URL, UserAgent: agent, RateLimit: rate})
		t.Cleanup(client.Shutdown)
		return client, agents
	}
	// Both exist before the first request, so a shared value would show up in one of them.
	slow, slowAgents := open("agent-slow", 2)
	fast, fastAgents := open("agent-fast", 1000)
	ask := func(client *MusicBrainzClient) time.Duration {
		start := time.Now()
		for range 4 {
			_, err := client.GetTrack(t.Context(), uuid.New())
			require.NoError(t, err)
		}
		return time.Since(start)
	}

	// Two requests start at once and the other two wait half a second each.
	slowTime := ask(slow)
	require.GreaterOrEqual(t, slowTime, 900*time.Millisecond)
	require.Less(t, ask(fast), slowTime)
	for agents, want := range map[chan string]string{slowAgents: "agent-slow", fastAgents: "agent-fast"} {
		require.Len(t, agents, 4)
		for range 4 {
			require.Equal(t, want, <-agents)
		}
	}
}
