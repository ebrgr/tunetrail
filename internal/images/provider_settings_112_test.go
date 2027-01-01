package images

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

type recordingTransport func(*http.Request) (*http.Response, error)

func (f recordingTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestRegistriesKeepTheirOwnSettings uses two sets of settings in one process (#112): each provider
// must send the address, credentials and User-Agent of its own registry.
func TestRegistriesKeepTheirOwnSettings(t *testing.T) {
	var mu sync.Mutex
	requests := map[string]*http.Request{}
	original := http.DefaultTransport
	// No request leaves the process. The empty answers make the search try every provider.
	http.DefaultTransport = recordingTransport(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		defer mu.Unlock()
		requests[r.URL.Host] = r
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("{}")), Request: r}, nil
	})
	t.Cleanup(func() { http.DefaultTransport = original })

	open := func(name string) *Registry {
		r := NewConfiguredRegistry(ImageSourceOpts{
			EnableSubsonic: true, EnableLastFM: true, EnableDeezer: true,
			UserAgent: "agent-" + name, LastFMApiKey: "key-" + name,
			SubsonicURL: "http://" + name + ".invalid", SubsonicParams: "u=" + name + "&p=fictional&v=9",
		})
		t.Cleanup(r.Shutdown)
		return r
	}
	// Both exist before the first search, so a shared value would show up in one of them.
	registries := map[string]*Registry{"one": open("one"), "two": open("two")}
	for _, name := range []string{"one", "two", "one"} {
		clear(requests)
		_, _ = registries[name].GetAlbumImage(t.Context(), AlbumImageOpts{Artists: []string{"Artist"}, Album: "Album"})

		require.Len(t, requests, 3)
		for host, r := range requests {
			require.Equal(t, "agent-"+name, r.Header.Get("User-Agent"), host)
		}
		subsonic := requests[name+".invalid"]
		require.NotNil(t, subsonic)
		require.Equal(t, name, subsonic.URL.Query().Get("u"))
		require.Equal(t, []string{"1.13.0"}, subsonic.URL.Query()["v"], "the parameters are still normalized")
		lastfm := requests["ws.audioscrobbler.com"]
		require.NotNil(t, lastfm)
		require.Equal(t, "https", lastfm.URL.Scheme)
		require.Equal(t, "key-"+name, lastfm.URL.Query().Get("api_key"))
		require.NotNil(t, requests["api.deezer.com"])
	}
}
