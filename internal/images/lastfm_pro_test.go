package images

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/queue"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
)

// TestLastFMProRefusalFallsBack covers the registry against a local server with a trusted test certificate.
func TestLastFMProRefusalFallsBack(t *testing.T) {
	const key = "fictional-lastfm-key"
	var lastFMCalls, deezerCalls atomic.Int32
	id := uuid.New()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/2.0/":
			lastFMCalls.Add(1)
			query := r.URL.Query()
			if query.Get("method") != "album.getInfo" || query.Get("mbid") != id.String() || query.Has("album") {
				t.Error("expected a Last.fm album lookup by MBID")
			}
			w.WriteHeader(http.StatusForbidden)
			// The upstream can echo the entire credential-bearing URL in the error.
			if _, err := fmt.Fprintf(w, `{"error":33,"message":%q}`, r.URL.String()); err != nil {
				t.Error(err)
			}
		case "/search/album":
			deezerCalls.Add(1)
			if _, err := io.WriteString(w, `{"data":[{"title":"Fixture record","artist":{"name":"Fixture artist"},"cover_xl":"https://fixture.invalid/cover"}]}`); err != nil {
				t.Error(err)
			}
		default:
			t.Errorf("unexpected fixture path %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)

	original := http.DefaultTransport
	http.DefaultTransport = server.Client().Transport
	t.Cleanup(func() { http.DefaultTransport = original })

	registry := &Registry{}
	lastfm := NewLastFMClient(key, "fixture")
	lastfm.baseUrl = server.URL + "/2.0/"
	registerLastFM(registry, lastfm)
	registerDeezer(registry, &DeezerClient{url: server.URL, requestQueue: queue.NewRequestQueue(100, 100)})
	t.Cleanup(registry.Shutdown)

	var logs bytes.Buffer
	log := zerolog.New(&logs).Level(zerolog.InfoLevel)
	ctx := logger.NewContext(&log)
	opts := AlbumImageOpts{Artists: []string{"Fixture artist"}, Album: "Fixture record", ReleaseMbzID: &id}
	for range 2 {
		got, err := registry.GetAlbumImage(ctx, opts)
		require.NoError(t, err)
		require.Equal(t, "https://fixture.invalid/cover", got)
	}
	require.EqualValues(t, 1, lastFMCalls.Load())
	require.EqualValues(t, 2, deezerCalls.Load())

	output := logs.String()
	require.Equal(t, 1, strings.Count(output, "\"level\":\"warn\""))
	require.Contains(t, output, "Last.fm Pro")
	require.Contains(t, output, "until the next restart")
	for _, value := range []string{key, "api_key", opts.Artists[0], opts.Album} {
		require.NotContains(t, output, value)
	}
}

// TestLastFMProRefusalStopsQueuedLookups holds the first response until the other searches
// are waiting for their slots in the rate-limited queue.
func TestLastFMProRefusalStopsQueuedLookups(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started, release := make(chan struct{}), make(chan struct{})
		var calls atomic.Int32
		original := http.DefaultTransport
		http.DefaultTransport = recordingTransport(func(r *http.Request) (*http.Response, error) {
			if calls.Add(1) == 1 {
				close(started)
				<-release
			}
			// The API code controls disablement even with an unexpected HTTP status.
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"error":33}`)), Request: r}, nil
		})
		defer func() { http.DefaultTransport = original }()

		client := &LastFMClient{baseUrl: lastFMApiBaseUrl, requestQueue: queue.NewRequestQueue(1, 1)}
		defer client.Shutdown()
		log := zerolog.Nop()
		ctx := logger.NewContext(&log)
		id := uuid.New()

		var lookups sync.WaitGroup
		results := make(chan error, 4)
		search := func() {
			_, err := client.GetArtistImage(ctx, &id, "Fixture artist")
			results <- err
		}
		lookups.Go(search)
		<-started
		for range 3 {
			lookups.Go(search)
		}
		synctest.Wait()
		close(release)
		lookups.Wait()
		close(results)
		for err := range results {
			require.ErrorIs(t, err, errLastFMDisabled)
		}
		require.EqualValues(t, 1, calls.Load())

		other := NewLastFMClient("other-fictional-key", "fixture")
		defer other.Shutdown()
		_, err := other.GetAlbumImage(ctx, nil, "Fixture artist", "Fixture record")
		require.ErrorIs(t, err, errLastFMDisabled)
		require.EqualValues(t, 2, calls.Load(), "a fresh client must send its own request")
	})
}

// TestLastFMRequestsInFlightWarnOnce proves that a slow answer does not hold back the next
// request, and that several refusals arriving together log a single warning.
func TestLastFMRequestsInFlightWarnOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var calls atomic.Int32
		original := http.DefaultTransport
		http.DefaultTransport = recordingTransport(func(r *http.Request) (*http.Response, error) {
			calls.Add(1)
			<-release
			return &http.Response{StatusCode: http.StatusForbidden, Body: io.NopCloser(strings.NewReader(`{"error":33}`)), Request: r}, nil
		})
		defer func() { http.DefaultTransport = original }()

		client := &LastFMClient{baseUrl: lastFMApiBaseUrl, requestQueue: queue.NewRequestQueue(5, 5)}
		defer client.Shutdown()
		var logs bytes.Buffer
		log := zerolog.New(zerolog.SyncWriter(&logs)).Level(zerolog.InfoLevel)
		ctx := logger.NewContext(&log)

		var lookups sync.WaitGroup
		for range 3 {
			lookups.Go(func() {
				_, err := client.GetAlbumImage(ctx, nil, "Fixture artist", "Fixture record")
				if !errors.Is(err, errLastFMDisabled) {
					t.Errorf("unexpected error: %v", err)
				}
			})
		}
		synctest.Wait()
		require.EqualValues(t, 3, calls.Load(), "requests must not wait for each other")
		close(release)
		lookups.Wait()
		require.Equal(t, 1, strings.Count(logs.String(), "Last.fm Pro"))
		require.NotContains(t, logs.String(), `"level":"error"`)
	})
}

// TestLastFMOtherErrorsKeepProviderEnabled verifies name fallback after ordinary upstream failures.
func TestLastFMOtherErrorsKeepProviderEnabled(t *testing.T) {
	for _, failure := range []struct {
		name   string
		status int
		body   string
		logged bool // failures of the service are logged at the default level; API answers are not
	}{
		{"not found", http.StatusOK, `{"error":6}`, false},
		{"invalid key", http.StatusForbidden, `{"error":10}`, false},
		{"rate limited", http.StatusTooManyRequests, `{"error":29}`, false},
		{"server failure", http.StatusServiceUnavailable, "temporary failure", true},
	} {
		t.Run(failure.name, func(t *testing.T) {
			const cover = "https://fixture.invalid/cover"
			id := uuid.New()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				query := r.URL.Query()
				if query.Get("mbid") == id.String() {
					w.WriteHeader(failure.status)
					if _, err := io.WriteString(w, failure.body); err != nil {
						t.Error(err)
					}
					return
				}
				if query.Get("album") != "Fixture record" {
					t.Error("expected fallback by album title")
				}
				if _, err := fmt.Fprintf(w, `{"album":{"image":[{"size":"medium","#text":%q}]}}`, cover); err != nil {
					t.Error(err)
				}
			}))
			defer server.Close()
			client := NewLastFMClient("fictional-key", "fixture")
			client.baseUrl = server.URL
			defer client.Shutdown()

			var logs bytes.Buffer
			log := zerolog.New(&logs).Level(zerolog.InfoLevel)
			got, err := client.GetAlbumImage(logger.NewContext(&log), &id, "Fixture artist", "Fixture record")
			require.NoError(t, err)
			require.Equal(t, cover, got)
			require.Equal(t, failure.logged, strings.Contains(logs.String(), "Last.fm request failed"))
		})
	}
}
