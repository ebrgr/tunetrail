package engine

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/stretchr/testify/require"
)

const deletePlaying394 = "/apis/listenbrainz/1/playing-now/delete"

// play394 submits a playing_now notification, naming its client only when one is given.
func play394(t *testing.T, a *profileTestApp, key, track, client string) {
	t.Helper()
	body := playingBody189(track, 0, 180)
	if client != "" {
		body = strings.Replace(body, `"additional_info":{`, fmt.Sprintf(`"additional_info":{"submission_client":%q,`, client), 1)
	}
	w := a.request("POST", "/apis/listenbrainz/1/submit-listens", body, key, false)
	require.Equal(t, 200, w.Code, w.Body.String())
	a.settlePlayback(t)
}

// TestPlayingNowDeleteClient394 covers which client values clear or keep the entry.
func TestPlayingNowDeleteClient394(t *testing.T) {
	for _, tc := range []struct {
		name, stored, body string
		code               int
	}{
		{"no body", "Player A", "", 200},
		{"empty object", "Player A", `{}`, 200},
		{"null client", "Player A", `{"client":null}`, 200},
		{"empty client", "Player A", `{"client":""}`, 200},
		{"same client", "Player A", `{"client":"Player A"}`, 200},
		{"other client", "Player A", `{"client":"Player B"}`, 404},
		{"case differs", "Player A", `{"client":"player a"}`, 404},
		// listenbrainz-server clears an entry that does not name its client.
		{"entry without client", "", `{"client":"Player B"}`, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newProfileTestApp(t)
			play394(t, a, "first-key", "Song 394", tc.stored)
			w := a.request("POST", deletePlaying394, tc.body, "first-key", false)
			require.Equal(t, tc.code, w.Code, w.Body.String())
			if tc.code == 200 {
				require.JSONEq(t, `{"status":"ok"}`, w.Body.String())
			} else {
				require.JSONEq(t, `{"code":404,"error":"No playing now listen found for the specified client."}`, w.Body.String())
			}
			require.Equal(t, tc.code == 404, state389(t, a, "user=default", "")["playing"])
		})
	}
}

// TestPlayingNowDeleteIdleAndInvalid394 covers idle profiles, bad bodies and bad keys.
func TestPlayingNowDeleteIdleAndInvalid394(t *testing.T) {
	a := newProfileTestApp(t)
	for _, body := range []string{"", `{"client":"Player A"}`} {
		w := a.request("POST", deletePlaying394, body, "first-key", false)
		require.Equal(t, 200, w.Code, w.Body.String())
		require.JSONEq(t, `{"status":"ok"}`, w.Body.String())
	}

	invalid := []string{`null`, `[]`, `"Player A"`, `7`, `{`, ` `, `{} {}`, `{"client":7}`, `{"client":false}`, `{"client":["Player A"]}`, `{"client":{}}`,
		`{"client":"` + strings.Repeat("a", 4096) + `"}`}
	check := func() {
		t.Helper()
		for _, body := range invalid {
			w := a.request("POST", deletePlaying394, body, "first-key", false)
			require.Equal(t, 400, w.Code, "%.40s", body)
			require.Contains(t, w.Body.String(), `"code":400`)
		}
		for _, key := range []string{"", "invalid"} {
			w := a.request("POST", deletePlaying394, "", key, false)
			require.Equal(t, 401, w.Code, key)
			require.Contains(t, w.Body.String(), `"code":401`)
		}
	}
	// An invalid request is reported when idle and never clears a live track.
	check()
	play394(t, a, "first-key", "Song 394", "Player A")
	check()
	require.Equal(t, "Song 394", state389(t, a, "user=default", "")["trackName"])
}

// TestPlayingNowDeleteStreamsAndIsolation394 checks every reader and the other profile.
func TestPlayingNowDeleteStreamsAndIsolation394(t *testing.T) {
	a, server, _ := server392(t)
	idle := map[string]any{"token": "none", "playing": false}
	play394(t, a, "first-key", "First 394", "Player A")
	play394(t, a, "second-key", "Second 394", "Player A")

	// The accepted display stream follows the state of the first profile.
	display, _, _ := open392(t, server.URL+displayEvents392+"?user=default", "")
	require.Equal(t, "First 394", next392(t, display)["trackName"])
	browser := openStream084(t, server.URL+"/default/events")
	require.NotEqual(t, "none", browser.token(t))
	signal, release, ok := listening.Subscribe(2, "192.0.2.1")
	require.True(t, ok)
	defer release()

	// A refused deletion leaves the state, and so the token, unchanged.
	before := state389(t, a, "user=default", "")
	require.Equal(t, 404, a.request("POST", deletePlaying394, `{"client":"Player B"}`, "first-key", false).Code)
	require.Equal(t, before, state389(t, a, "user=default", ""))

	// Another key of the same profile may clear it.
	w := a.request("POST", deletePlaying394, `{"client":"Player A"}`, "phone-key", false)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Equal(t, idle, next392(t, display))
	require.Equal(t, "none", browser.token(t))
	require.Equal(t, idle, state389(t, a, "user=default", ""))
	require.Contains(t, a.request("GET", "/default", "", "", false).Body.String(), `data-now-playing="none" aria-label="Now Playing" hidden`)
	read := a.request("GET", "/apis/listenbrainz/1/user/default/playing-now", "", "first-key", false)
	require.JSONEq(t, `{"payload":{"count":0,"user_id":"default","playing_now":true,"listens":[]}}`, read.Body.String())

	// The other profile keeps its track and its streams were not woken.
	require.Equal(t, "Second 394", state389(t, a, "user=second", "second-key")["trackName"])
	select {
	case <-signal:
		t.Fatal("another profile's stream was notified")
	default:
	}

	// Resuming the same track shows it again.
	play394(t, a, "first-key", "First 394", "Player A")
	require.Equal(t, "First 394", next392(t, display)["trackName"])
}

// TestPlayingNowDeleteProtocol394 checks preflight, method and the shared request budget.
func TestPlayingNowDeleteProtocol394(t *testing.T) {
	a := newProfileTestApp(t)
	w := a.request("OPTIONS", deletePlaying394, "", "", false)
	require.Equal(t, 200, w.Code)
	require.Equal(t, "*", w.Header().Get("Access-Control-Allow-Origin"))
	require.Equal(t, "POST, OPTIONS", w.Header().Get("Access-Control-Allow-Methods"))
	require.Equal(t, 405, a.request("GET", deletePlaying394, "", "first-key", false).Code)

	call := func(method, path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, nil)
		r.Header.Set("Authorization", "Token first-key")
		w := httptest.NewRecorder()
		a.router.ServeHTTP(w, r)
		return w
	}
	for range 30 {
		w = call("POST", deletePlaying394)
		require.Equal(t, 200, w.Code, w.Body.String())
		require.Equal(t, "30", w.Header().Get("X-RateLimit-Limit"))
	}
	// Reads from the same address already share the exhausted budget, and vice versa.
	require.Equal(t, 429, call("GET", "/apis/listenbrainz/1/user/default/listen-count").Code)
	w = call("POST", deletePlaying394)
	require.Equal(t, 429, w.Code)
	require.Contains(t, w.Body.String(), `"code":429`)
}
