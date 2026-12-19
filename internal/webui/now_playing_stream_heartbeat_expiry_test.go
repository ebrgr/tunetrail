package webui

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/memkv"
	"github.com/stretchr/testify/require"
)

// TestNowPlayingExpiryAndRecheck covers the two changes nothing announces:
// a track reaching its end and an access rule changing without a signal.
func TestNowPlayingExpiryAndRecheck(t *testing.T) {
	s := pageStore(t)
	h, err := NewHandler(s, Options{Heartbeat: 20 * time.Millisecond})
	require.NoError(t, err)
	server := httptest.NewServer(h)
	defer server.Close()
	expires := time.Now().Add(300 * time.Millisecond)
	memkv.Store.Update("now-playing:1", func(any, bool) (any, time.Time) {
		return listening.NowPlayingEntry{TrackID: 1, StartedAt: time.Unix(100, 0)}, expires
	})
	t.Cleanup(func() { memkv.Store.Delete("now-playing:1") })
	client := &http.Client{Timeout: 5 * time.Second}
	response, err := client.Get(server.URL + "/alpha/events")
	require.NoError(t, err)
	defer response.Body.Close()
	var received strings.Builder
	buffer := make([]byte, 512)
	read := func(want string) {
		t.Helper()
		for !strings.Contains(received.String(), want) {
			n, err := response.Body.Read(buffer)
			received.Write(buffer[:n])
			require.NoError(t, err, received.String())
		}
	}
	token, _ := listening.State(1)
	read("data: " + token + "\n")
	read("data: none\n")
	require.NoError(t, s.Exec(`UPDATE listening_profiles SET require_login=1 WHERE id=1`))
	_, err = io.ReadAll(response.Body)
	require.NoError(t, err, "the heartbeat check must close the stream")
}
