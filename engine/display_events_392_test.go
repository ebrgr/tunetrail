package engine

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

const displayEvents392 = "/apis/tunetrail/v1/display/events"

// server392 serves the production router, without rate limits, over a real connection.
func server392(t *testing.T) (*profileTestApp, *httptest.Server, context.CancelFunc) {
	t.Helper()
	a := newProfileTestApp(t)
	streams, stop := context.WithCancel(context.Background())
	router := chi.NewRouter()
	var ready atomic.Bool
	bindRoutes(router, &ready, a.store, &mbz.MbzErrorCaller{}, nil, a.playback, nil, TestImageCache(), TestImports(), nil, nil, streams)
	server := httptest.NewServer(router)
	server.Config.RegisterOnShutdown(stop)
	t.Cleanup(func() { stop(); server.Close() })
	return a, server, stop
}

// open392 opens a display stream with an optional API key. It returns the status and headers instead
// of the response, whose body belongs to the stream reader (or is closed here when refused).
func open392(t *testing.T, url, key string) (*stream084, int, http.Header) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	request, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	require.NoError(t, err)
	if key != "" {
		request.Header.Set("Authorization", "Token "+key)
	}
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	if response.StatusCode != http.StatusOK {
		require.NoError(t, response.Body.Close())
		return nil, response.StatusCode, response.Header
	}
	require.Equal(t, "text/event-stream", response.Header.Get("Content-Type"))
	require.Equal(t, "private, no-store", response.Header.Get("Cache-Control"))
	require.Equal(t, "no", response.Header.Get("X-Accel-Buffering"))
	return readStream084(response, cancel), response.StatusCode, response.Header
}

// next392 decodes the next track event.
func next392(t *testing.T, s *stream084) map[string]any {
	t.Helper()
	var state map[string]any
	require.NoError(t, json.Unmarshal([]byte(s.token(t)), &state))
	return state
}

// TestDisplayEventsStateAndExpiry392 covers the first event, a pushed track and its end.
func TestDisplayEventsStateAndExpiry392(t *testing.T) {
	a, server, _ := server392(t)
	// An accepted stream needs neither the status nor the headers.
	stream, _, _ := open392(t, server.URL+displayEvents392+"?user=default", "")
	require.Equal(t, map[string]any{"token": "none", "playing": false}, next392(t, stream))

	w := a.request("POST", "/apis/listenbrainz/1/submit-listens", playingBody189("Song 392", 0, 2), "first-key", false)
	require.Equal(t, 200, w.Code, w.Body.String())
	pushed := next392(t, stream)
	require.Equal(t, "Song 392", pushed["trackName"])
	// The submitted labels come first and the linked track follows (#102); a quick link sends one event.
	a.settlePlayback(t)
	if token, _ := listening.State(1); pushed["token"] != token {
		pushed = next392(t, stream)
		require.Equal(t, "Song 392", pushed["trackName"])
	}
	// The event carries exactly what the poll answers.
	require.Equal(t, state389(t, a, "user=default", ""), pushed)
	// Nothing announces the end of a track; the stream reports it by itself.
	require.Equal(t, map[string]any{"token": "none", "playing": false}, next392(t, stream))
}

// TestDisplayEventsAccess392 applies the /display rule on connect and while open.
func TestDisplayEventsAccess392(t *testing.T) {
	a, server, _ := server392(t)
	url := server.URL + displayEvents392 + "?user=default"
	// Accepted streams are read; refused ones only have a status.
	anonymous, _, _ := open392(t, url, "")
	next392(t, anonymous)

	// Turning the profile private closes its keyless stream.
	private := true
	owner, err := a.store.GetListeningProfileByID(t.Context(), 1)
	require.NoError(t, err)
	actor := &models.User{ID: owner.UserID, SessionID: uuid.MustParse(a.cookie)}
	_, err = admin.UpdateProfile(t.Context(), a.store, actor, 1, owner.Slug, owner.DisplayName, nil, &private)
	require.NoError(t, err)
	anonymous.drain(t)

	for _, path := range []string{url, server.URL + displayEvents392 + "?user=missing"} {
		for _, key := range []string{"", "second-key", "invalid"} {
			_, status, _ := open392(t, path, key)
			require.Equal(t, 404, status, "%s %q", path, key)
		}
	}

	revoked, _, _ := open392(t, url, "phone-key")
	kept, _, _ := open392(t, url, "first-key")
	next392(t, revoked)
	next392(t, kept)
	key, err := a.store.GetProfileByAPIKey(t.Context(), "phone-key")
	require.NoError(t, err)
	require.NoError(t, admin.RevokeKey(t.Context(), a.store, actor, 1, owner.Slug, int32(key.IngestionKeyID)))
	require.NotContains(t, revoked.drain(t), "data:")
	play389(t, a, "Private 392")
	require.Equal(t, "Private 392", next392(t, kept)["trackName"])
}

// TestDisplayEventsLimitsAndShutdown392 keeps device and browser budgets apart.
func TestDisplayEventsLimitsAndShutdown392(t *testing.T) {
	_, server, _ := server392(t)
	url := server.URL + displayEvents392 + "?user=default"
	held := make([]*stream084, listening.MaxDeviceStreamsPerClient)
	for i := range held {
		held[i], _, _ = open392(t, url, "")
		next392(t, held[i])
	}
	// One stream over the limit is refused with a retry delay.
	_, status, header := open392(t, url, "")
	require.Equal(t, 503, status)
	require.Equal(t, "60", header.Get("Retry-After"))

	// The same address still has its whole browser budget.
	browser := openStream084(t, server.URL+"/default/events")
	require.Equal(t, "none", browser.token(t))

	// A disconnect frees the slot.
	held[0].cancel()
	require.Eventually(t, func() bool {
		_, release, ok := listening.SubscribeDevice(1, "127.0.0.1")
		if ok {
			release()
		}
		return ok
	}, 3*time.Second, 10*time.Millisecond)

	// HEAD answers instead of entering the stream loop.
	client := &http.Client{Timeout: 3 * time.Second}
	head, err := client.Head(url)
	require.NoError(t, err)
	require.NoError(t, head.Body.Close())
	require.Equal(t, 200, head.StatusCode)

	deadline, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	require.NoError(t, server.Config.Shutdown(deadline))
	held[1].drain(t)
}
