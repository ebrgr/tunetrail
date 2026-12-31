package main

import (
	"database/sql"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/stretchr/testify/require"
)

// TestSubsonicStartup runs the real command against loopback fixtures on disposable data.
func TestSubsonicStartup(t *testing.T) {
	const child = "TUNETRAIL_TEST_100_SERVER"
	if os.Getenv(child) == "1" {
		main()
		return
	}

	const params = "u=fixture-navidrome-user&p=fixture-navidrome-password"
	const warning = "Engine: Subsonic connection check failed; TuneTrail continues serving"
	const recording = "e10c78f5-5ad3-4ba2-bd43-f4ac12c62f59"

	newCommand := func(t *testing.T, port, subsonicURL, auth string) (*exec.Cmd, string) {
		t.Helper()
		// Use only fixture configuration, including when make exports a local .env.
		dir := t.TempDir()
		webDir, err := filepath.Abs("../../assets")
		require.NoError(t, err)
		langsDir, err := filepath.Abs("../../langs")
		require.NoError(t, err)
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestSubsonicStartup$")
		cmd.Env = []string{
			child + "=1",
			"TUNETRAIL_WEB_DIR=" + webDir,
			"TUNETRAIL_LANGS_DIR=" + langsDir,
			"TUNETRAIL_CONFIG_DIR=" + dir,
			"TUNETRAIL_BIND_ADDR=127.0.0.1",
			"TUNETRAIL_LISTEN_PORT=" + port,
			"TUNETRAIL_DEFAULT_PASSWORD=fixture-only",
			"TUNETRAIL_ENABLE_STRUCTURED_LOGGING=true",
			"TUNETRAIL_LOG_LEVEL=debug",
			"TUNETRAIL_CHECK_UPDATES=false",
			"TUNETRAIL_DISABLE_MUSICBRAINZ=true",
			"TUNETRAIL_DISABLE_DEEZER=true",
			"TUNETRAIL_DISABLE_COVER_ART_ARCHIVE=true",
			"TUNETRAIL_SKIP_IMPORT=true",
			"TUNETRAIL_ENRICHMENT_LISTENBRAINZ_ENABLED=false",
			cfg.CurrentName(cfg.SUBSONIC_URL_ENV) + "=" + subsonicURL,
			cfg.CurrentName(cfg.SUBSONIC_PARAMS_ENV) + "=" + auth,
		}
		return cmd, dir
	}
	assertCredentialsRedacted := func(t *testing.T, logs string) {
		t.Helper()
		require.NotContains(t, logs, "fixture-navidrome-user")
		require.NotContains(t, logs, "fixture-navidrome-password")
		require.NotContains(t, logs, "fixture-navidrome-key")
	}

	for _, tc := range []struct {
		name, url, auth, message string
	}{
		{"malformed address", "http://fixture-navidrome-user:fixture-navidrome-password@127.0.0.1:1", params, "subsonic.url must be an HTTP(S) base URL"},
		{"malformed parameters", "http://127.0.0.1:1", params + "%zz", "invalid subsonic.params"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd, dir := newCommand(t, "1", tc.url, tc.auth)
			output, err := cmd.CombinedOutput()
			require.Error(t, err)
			assertCredentialsRedacted(t, string(output))
			require.Contains(t, string(output), tc.message)
			require.NoFileExists(t, filepath.Join(dir, "tunetrail.db"))
		})
	}

	for _, mode := range []string{"unreachable", "address only", "parameters only", "slow then failing and recovered", "recovered with an API key"} {
		t.Run(mode, func(t *testing.T) {
			auth, wantAuth := params, params
			if mode == "recovered with an API key" {
				// A pasted query string: the three clients must send the key and one v, c and f (#97).
				auth, wantAuth = "?v=1.16.1&c=web&f=xml&apiKey=fixture-navidrome-key", "apiKey=fixture-navidrome-key"
			}
			want, err := url.ParseQuery(wantAuth)
			require.NoError(t, err)
			subsonicURL := "http://" + unusedSubsonicTestAddress(t)
			warning, reason := warning, "Subsonic connection unavailable"
			switch mode { // Half of the pair turns Subsonic off, with one warning that names the other half (#154).
			case "address only":
				auth, warning, reason = "", "Navidrome/Subsonic is off", "TUNETRAIL_SUBSONIC_PARAMS (subsonic.params) is missing"
			case "parameters only":
				subsonicURL, warning, reason = "", "Navidrome/Subsonic is off", "TUNETRAIL_SUBSONIC_URL (subsonic.url) is missing"
			}
			offline := mode == "unreachable" || auth == "" || subsonicURL == ""
			address := subsonicURL
			releasePing := make(chan struct{})
			var pingCalls atomic.Int32
			if !offline {
				fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if err := r.ParseForm(); err != nil {
						t.Error(err)
					}
					for _, key := range []string{"apiKey", "u", "p"} {
						if !slices.Equal(r.Form[key], want[key]) {
							t.Errorf("%s sent %d values of %s", r.URL.Path, len(r.Form[key]), key)
						}
					}
					for _, key := range []string{"v", "c", "f"} {
						if len(r.Form[key]) != 1 && (key != "f" || r.URL.Path != "/rest/getCoverArt") {
							t.Errorf("%s sent %d values of %s", r.URL.Path, len(r.Form[key]), key)
						}
					}
					switch {
					case r.URL.Path == "/rest/ping.view":
						pingCalls.Add(1)
						select {
						case <-releasePing:
							http.Error(w, r.URL.RawQuery, http.StatusServiceUnavailable)
						case <-r.Context().Done():
						}
					case r.URL.Path == "/rest/search3":
						select {
						case <-releasePing:
							_, err := io.WriteString(w, `{"subsonic-response":{"status":"ok","searchResult3":{"album":[{"name":"Fixture album","artist":"Fixture artist","coverArt":"cover"}],"song":[{"title":"Recovered track","artist":"Fixture artist","album":"Fixture album","mediaType":"song","musicBrainzId":"`+recording+`"}]}}}`)
							if err != nil && r.Context().Err() == nil {
								t.Error(err)
							}
						default:
							w.WriteHeader(http.StatusServiceUnavailable)
						}
					default:
						w.WriteHeader(http.StatusNotFound)
					}
				}))
				defer fixture.Close()
				subsonicURL = fixture.URL
			}

			addr := unusedSubsonicTestAddress(t)
			_, port, err := net.SplitHostPort(addr)
			require.NoError(t, err)
			cmd, dir := newCommand(t, port, subsonicURL, auth)
			base := "http://" + addr
			logfile, err := os.CreateTemp(dir, "startup-*.log")
			require.NoError(t, err)
			defer func() { require.NoError(t, logfile.Close()) }()
			cmd.Stdout, cmd.Stderr = logfile, logfile
			require.NoError(t, cmd.Start())
			defer func() {
				_ = cmd.Process.Kill() // The disposable process may already have exited.
				_ = cmd.Wait()         // A killed process exits with an error.
			}()
			client := &http.Client{Timeout: time.Second}
			status := func(path string) int {
				resp, err := client.Get(base + path)
				if err != nil {
					return 0
				}
				require.NoError(t, resp.Body.Close())
				return resp.StatusCode
			}
			logs := func() string {
				content, err := os.ReadFile(logfile.Name())
				require.NoError(t, err)
				return string(content)
			}
			if !offline {
				require.Eventually(t, func() bool { return pingCalls.Load() > 0 }, 8*time.Second, 20*time.Millisecond)
			}
			require.Eventually(t, func() bool {
				return status("/apis/tunetrail/v1/health") == http.StatusOK
			}, 8*time.Second, 20*time.Millisecond)
			db, err := sql.Open("sqlite", filepath.Join(dir, "tunetrail.db")+"?_pragma=busy_timeout(5000)")
			require.NoError(t, err)
			defer func() { require.NoError(t, db.Close()) }()
			_, err = db.ExecContext(t.Context(), `INSERT INTO api_keys(key,profile_id,created_at,label)
				SELECT 'fixture-listen-key',id,123,'fixture' FROM listening_profiles WHERE slug='default'`)
			require.NoError(t, err)

			submit := func(title string) {
				t.Helper()
				body := fmt.Sprintf(`{"listen_type":"single","payload":[{"listened_at":%d,"track_metadata":{"artist_name":"Fixture artist","track_name":%q,"release_name":"Fixture album"}}]}`,
					time.Now().Unix()-60, title)
				req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, base+"/apis/listenbrainz/1/submit-listens", strings.NewReader(body))
				require.NoError(t, err)
				req.Header.Set("Authorization", "Token fixture-listen-key")
				req.Header.Set("Content-Type", "application/json")
				resp, err := client.Do(req)
				require.NoError(t, err)
				require.NoError(t, resp.Body.Close())
				require.Equal(t, http.StatusOK, resp.StatusCode)
			}
			submit("Outage track")
			if !offline {
				close(releasePing)
			}
			require.Eventually(t, func() bool {
				var count int
				return db.QueryRowContext(t.Context(), "SELECT count(*) FROM listens").Scan(&count) == nil && count == 1
			}, 5*time.Second, 20*time.Millisecond)

			require.Eventually(t, func() bool {
				return strings.Contains(logs(), warning)
			}, 5*time.Second, 20*time.Millisecond)
			startupLogs := logs()
			require.Equal(t, 1, strings.Count(startupLogs, warning))
			for line := range strings.SplitSeq(startupLogs, "\n") {
				if strings.Contains(line, warning) {
					require.Contains(t, line, `"level":"warn"`)
				}
			}
			assertCredentialsRedacted(t, startupLogs)
			if offline {
				require.Contains(t, startupLogs, reason)
				if address != "" {
					require.NotContains(t, startupLogs, address)
				}
				return
			}

			require.Contains(t, startupLogs, "Subsonic returned HTTP 503")
			submit("Recovered track")
			require.Eventually(t, func() bool {
				var count int
				return db.QueryRowContext(t.Context(), `SELECT count(*) FROM metadata_values
					WHERE source='navidrome-subsonic' AND value=?`, recording).Scan(&count) == nil && count > 0
			}, 15*time.Second, 50*time.Millisecond)

			var albumID int
			require.NoError(t, db.QueryRowContext(t.Context(), "SELECT id FROM releases").Scan(&albumID))
			require.Equal(t, http.StatusOK, status(fmt.Sprintf("/default/album/%d", albumID)))
			require.Eventually(t, func() bool {
				var source string
				return db.QueryRowContext(t.Context(), "SELECT image_source FROM releases WHERE id=?", albumID).Scan(&source) == nil &&
					strings.HasPrefix(source, subsonicURL+"/rest/getCoverArt?"+wantAuth+"&id=")
			}, 10*time.Second, 50*time.Millisecond)
			require.EqualValues(t, 1, pingCalls.Load())
			assertCredentialsRedacted(t, logs())
		})
	}
}

// unusedSubsonicTestAddress finds a free loopback port for the server or a refused connection.
func unusedSubsonicTestAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	address := listener.Addr().String()
	require.NoError(t, listener.Close())
	return address
}
