package engine

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"
)

// stream084 reads one live stream line by line, so tests never block forever.
type stream084 struct {
	lines  chan string
	cancel context.CancelFunc
}

func openStream084(t *testing.T, url string) *stream084 {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	request, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	require.NoError(t, err)
	response, err := http.DefaultClient.Do(request) //nolint:bodyclose // the reader goroutine of readStream084 closes it
	require.NoError(t, err)
	require.Equal(t, 200, response.StatusCode)
	require.Equal(t, "text/event-stream", response.Header.Get("Content-Type"))
	return readStream084(response, cancel)
}

// readStream084 consumes an already accepted event stream (shared with ISSUE-392).
func readStream084(response *http.Response, cancel context.CancelFunc) *stream084 {
	s := &stream084{make(chan string, 64), cancel}
	go func() {
		defer close(s.lines)
		defer response.Body.Close()
		scanner := bufio.NewScanner(response.Body)
		for scanner.Scan() {
			s.lines <- scanner.Text()
		}
	}()
	return s
}

// token returns the next state announced by the stream.
func (s *stream084) token(t *testing.T) string {
	t.Helper()
	for {
		select {
		case line, ok := <-s.lines:
			require.True(t, ok, "stream closed")
			if token, found := strings.CutPrefix(line, "data: "); found {
				return token
			}
		case <-time.After(3 * time.Second):
			t.Fatal("no event")
		}
	}
}

// drain returns everything sent until the server closes the stream.
func (s *stream084) drain(t *testing.T) string {
	t.Helper()
	var all strings.Builder
	for {
		select {
		case line, ok := <-s.lines:
			if !ok {
				return all.String()
			}
			all.WriteString(line + "\n")
		case <-time.After(3 * time.Second):
			t.Fatal("stream did not close")
		}
	}
}

// TestNowPlayingStreamsEnforceScopeLimitsAndShutdown drives the production router over a real server.
func TestNowPlayingStreamsEnforceScopeLimitsAndShutdown(t *testing.T) {
	a := newProfileTestApp(t)
	streams, stop := context.WithCancel(context.Background())
	defer stop()
	router := chi.NewRouter()
	var ready atomic.Bool
	bindRoutes(router, &ready, a.store, &mbz.MbzErrorCaller{}, nil, a.playback, nil, TestImageCache(), TestImports(), nil, nil, streams)
	server := httptest.NewServer(router)
	defer func() { stop(); server.Close() }()
	server.Config.RegisterOnShutdown(stop)
	const submit = "/apis/listenbrainz/1/submit-listens"
	play := func(track, key string) {
		t.Helper()
		r := a.request("POST", submit, playingBody189(track, 0, 180), key, false)
		require.Equal(t, 200, r.Code, r.Body.String())
		a.settlePlayback(t)
	}
	fragment := func(path string) (int, string) {
		t.Helper()
		r := taskRequest139(a, "GET", path, "", nil, map[string]string{"X-TuneTrail-Partial": "1"})
		return r.Code, r.Body.String()
	}

	idle := a.request("GET", "/default", "", "", false).Body.String()
	require.Contains(t, idle, `data-now-playing="none" aria-label="Now Playing" hidden`)

	first := openStream084(t, server.URL+"/default/events")
	second := openStream084(t, server.URL+"/second/events")
	require.Equal(t, "none", first.token(t))
	require.Equal(t, "none", second.token(t))
	play("Live 084", "first-key")
	token := first.token(t)
	require.NotEqual(t, "none", token)
	// The submitted labels come first and the linked track follows (#102); a quick link sends one event.
	if current, _ := listening.State(1); token != current {
		token = first.token(t)
		require.Equal(t, current, token)
	}
	// The other profile's next event is its own playback, never the first one.
	play("Other 084", "second-key")
	require.NotEqual(t, token, second.token(t))

	code, body := fragment("/default?partial=playing")
	require.Equal(t, 200, code)
	require.Contains(t, body, "Live 084")
	require.Contains(t, body, `data-now-playing="`+token+`"`)
	require.NotContains(t, body, "Other 084")
	require.NotContains(t, body, "<html")
	// Without JavaScript the same state is already part of the document.
	require.Contains(t, a.request("GET", "/default", "", "", false).Body.String(), "Live 084")
	// The SSE token is opaque; media identity comes from the playback snapshot.
	playing, err := listening.ReadNowPlaying(db.WithProfile(t.Context(), 1), a.store)
	require.NoError(t, err)
	trackID := strconv.FormatInt(int64(playing.Track.ID), 10)
	code, body = fragment("/default/track/" + trackID + "?partial=playing")
	require.Equal(t, 200, code)
	require.Contains(t, body, "<tbody")
	require.Contains(t, body, "Live 084")

	// HEAD must answer instead of entering the stream loop.
	client := &http.Client{Timeout: 3 * time.Second}
	head, err := client.Head(server.URL + "/default/events")
	require.NoError(t, err)
	require.NoError(t, head.Body.Close())
	require.Equal(t, 200, head.StatusCode)

	// Over the per-client ceiling the browser is told to wait; a disconnect frees a slot.
	held := []*stream084{first, second}
	for len(held) < listening.MaxStreamsPerClient {
		s := openStream084(t, server.URL+"/default/events")
		s.token(t)
		held = append(held, s)
	}
	require.Contains(t, openStream084(t, server.URL+"/default/events").drain(t), "retry: 60000")
	held[len(held)-1].cancel()
	require.Eventually(t, func() bool {
		_, release, ok := listening.Subscribe(1, "127.0.0.1")
		if ok {
			release()
		}
		return ok
	}, 3*time.Second, 10*time.Millisecond)

	// Making the profile private closes its anonymous streams at once.
	require.NoError(t, a.store.Exec(`UPDATE listening_profiles SET require_login=1 WHERE id=2`))
	listening.Notify(2)
	second.drain(t)
	code, _ = fragment("/second?partial=playing")
	require.Equal(t, 404, code)
	refused, err := client.Get(server.URL + "/second/events")
	require.NoError(t, err)
	require.NoError(t, refused.Body.Close())
	require.Equal(t, 404, refused.StatusCode)

	// Shutdown does not wait for the open streams to reach their lifetime.
	deadline, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	require.NoError(t, server.Config.Shutdown(deadline))
	first.drain(t)
}
