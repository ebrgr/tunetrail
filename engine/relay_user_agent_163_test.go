package engine_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/relay"
	"github.com/ebrgr/tunetrail/internal/testfixtures"
	"github.com/stretchr/testify/require"
)

// TestRunningServerIdentifiesEveryRelayRequest drives the server that engine.Run started, so it covers
// the real wiring of the four relay senders: a missing identification raises no error (#163).
func TestRunningServerIdentifiesEveryRelayRequest(t *testing.T) {
	// Run alone in a new process: other tests open and close a second store over the folder of the running
	// server, and that close can silence the wakes of its delivery workers for up to a minute.
	if os.Getenv("TUNETRAIL_TEST_RELAY_AGENT_163") != "1" {
		child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestRunningServerIdentifiesEveryRelayRequest$", "-test.v")
		child.Env = append(os.Environ(), "TUNETRAIL_TEST_RELAY_AGENT_163=1")
		out, err := child.CombinedOutput()
		require.NoError(t, err, "%s", out)
		require.Contains(t, string(out), "--- PASS: TestRunningServerIdentifiesEveryRelayRequest")
		return
	}
	login(t)
	type call struct{ path, agent string }
	calls := make(chan call, 8)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls <- call{r.URL.Path, r.UserAgent()}
		_, _ = io.WriteString(w, `{"valid":true,"user_name":"listener"}`)
	}))
	defer target.Close()
	identified := func(sender, path string) {
		t.Helper()
		select {
		case got := <-calls:
			// TestMain loads the configuration with the version "test", which differs from version.Current.
			require.Equal(t, call{path, "TuneTrail/test ( https://github.com/ebrgr/tunetrail )"}, got, sender)
		case <-time.After(10 * time.Second):
			t.Fatalf("%s sent no request", sender)
		}
	}

	ctx := t.Context()
	testfixtures.Profile(t, store, 163, "relay-agent", "Relay agent", 123)
	t.Cleanup(func() { require.NoError(t, store.Exec("DELETE FROM listening_profiles WHERE id=163")) })
	_, err := store.SaveApiKey(ctx, db.SaveApiKeyOpts{Key: "relay-agent-key", ProfileID: 163})
	require.NoError(t, err)
	address := strings.TrimPrefix(target.URL, "http://")
	require.NoError(t, store.SetProfileRelay(ctx, 163, target.URL, "fixture-relay"))
	require.NoError(t, store.SetRelayPermission(ctx, 163, relay.Permission{HostPort: address, HTTP: true}))
	require.NoError(t, store.SetRelayPermission(ctx, 163, relay.Permission{HostPort: address, Private: true, Prefix: netip.MustParsePrefix("127.0.0.1/32")}))

	// The test button of the administration pages.
	response, err := makeAuthRequest(t, session, http.MethodGet, "/admin?section=relay&profile=163", nil)
	require.NoError(t, err)
	page, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	form := url.Values{"profile_slug": {"relay-agent"}, "url": {target.URL}, "token": {"fixture-relay"}}
	for _, name := range []string{"csrf_token", "submission_token"} {
		if match := regexp.MustCompile(`name="` + name + `" value="([^"]+)"`).FindSubmatch(page); match != nil {
			form.Set(name, string(match[1]))
		}
	}
	post := func(path, contentType, authorization, body string) {
		t.Helper()
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, host()+path, strings.NewReader(body))
		require.NoError(t, err)
		request.Header.Set("Content-Type", contentType)
		request.Header.Set("Origin", host())
		if authorization != "" {
			request.Header.Set("Authorization", "Token "+authorization)
		} else {
			request.AddCookie(&http.Cookie{Name: "tunetrail_session", Value: session})
		}
		response, err := http.DefaultClient.Do(request)
		require.NoError(t, err)
		defer response.Body.Close()
		answer, err := io.ReadAll(response.Body)
		require.NoError(t, err)
		require.Less(t, response.StatusCode, 300, "%s: %s", path, answer)
	}
	post("/admin/profile/163/relay/test", "application/x-www-form-urlencoded", "", form.Encode())
	identified("test button", "/validate-token")

	// The check of a saved destination before its deliveries resume.
	post("/apis/tunetrail/v1/profiles/relay-agent/relay/resume", "application/json", "", "")
	identified("resume", "/validate-token")

	// The notice of what is playing now, and then the durable delivery of a listen.
	post("/apis/listenbrainz/1/submit-listens", "application/json", "relay-agent-key",
		`{"listen_type":"playing_now","payload":[{"track_metadata":{"artist_name":"Agent Artist","track_name":"Agent Track"}}]}`)
	identified("playing now", "/submit-listens")
	post("/apis/listenbrainz/1/submit-listens", "application/json", "relay-agent-key",
		`{"listen_type":"single","payload":[{"listened_at":1700000000,"track_metadata":{"artist_name":"Agent Artist","track_name":"Agent Track"}}]}`)
	identified("durable delivery", "/submit-listens")
}
