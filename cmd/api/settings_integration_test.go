package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/cfg"
	xhtml "golang.org/x/net/html"
)

// TestSettingsHTTPJourney verifies the settings journey independently of presentation indentation.
func TestSettingsHTTPJourney(t *testing.T) {
	if os.Getenv("TUNETRAIL_TEST_041_SERVER") == "1" {
		os.Args = []string{"tunetrail"}
		main()
		return
	}
	dir := t.TempDir()
	config := `schema_version=1
# preserved by the settings form
[logging]
level='info' # keep original quotes
[musicbrainz]
disabled=true
[images]
disable_deezer=true
disable_cover_art_archive=true
`
	conf := filepath.Join(dir, "conf.toml")
	if err := os.WriteFile(conf, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	envFile := filepath.Join(dir, "deezer-override")
	if err := os.WriteFile(envFile, []byte("true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	env := []string{}
	// Drop every configuration variable in both prefixes (ISSUE-111): a developer's
	// .env exported by the Makefile must never reach the fixture server.
	configNames := map[string]bool{}
	for _, name := range cfg.EnvironmentNames() {
		configNames[name] = true
	}
	for _, v := range os.Environ() {
		name, _, _ := strings.Cut(v, "=")
		if !configNames[name] && !strings.HasPrefix(v, "TUNETRAIL_TEST_041_SERVER=") {
			env = append(env, v)
		}
	}
	// The started server must not ask GitHub for a newer release (#159).
	env = append(env, "TUNETRAIL_TEST_041_SERVER=1", "KOITO_CONFIG_DIR="+dir, "KOITO_BIND_ADDR=127.0.0.1", fmt.Sprintf("KOITO_LISTEN_PORT=%d", port), "KOITO_DEFAULT_PASSWORD=fixture-only", "KOITO_SKIP_IMPORT=true", "TUNETRAIL_LOG_LEVEL=error", "KOITO_DISABLE_DEEZER_FILE="+envFile, "TUNETRAIL_CHECK_UPDATES=false")
	cmd := exec.Command(os.Args[0], "-test.run=^TestSettingsHTTPJourney$")
	cmd.Env = env
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	var login string
	for until := time.Now().Add(15 * time.Second); time.Now().Before(until); time.Sleep(100 * time.Millisecond) {
		resp, e := client.Get(base + "/admin/settings")
		if e == nil {
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode == 200 {
				login = string(b)
				break
			}
		}
	}
	if !strings.Contains(login, `name="next" value="/admin/settings"`) {
		t.Fatal("login did not preserve settings return")
	}
	extract := func(body, name string) string {
		t.Helper()
		m := regexp.MustCompile(`name="` + regexp.QuoteMeta(name) + `" value="([^"]*)"`).FindStringSubmatch(body)
		if len(m) != 2 {
			t.Fatalf("missing %s", name)
		}
		return m[1]
	}
	call := func(method, path string, values url.Values, origin string) (int, string, http.Header) {
		t.Helper()
		var body io.Reader
		if values != nil {
			body = strings.NewReader(values.Encode())
		}
		req, e := http.NewRequest(method, base+path, body)
		if e != nil {
			t.Fatal(e)
		}
		if values != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		resp, e := client.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		b, e := io.ReadAll(resp.Body)
		resp.Body.Close()
		if e != nil {
			t.Fatal(e)
		}
		return resp.StatusCode, string(b), resp.Header
	}
	// Seed a real profile key in the disposable database, and prove it works for ingestion auth.
	fixtureDB, err := sql.Open("sqlite", filepath.Join(dir, "tunetrail.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer fixtureDB.Close()
	if _, err = fixtureDB.Exec(`INSERT INTO users(username,password,status) VALUES('fixture',X'','pending'); INSERT INTO listening_profiles(user_id,slug,display_name,created_at) SELECT id,'fixture','Fixture',123 FROM users WHERE username='fixture'`); err != nil {
		t.Fatal(err)
	}
	if _, err = fixtureDB.Exec(`INSERT INTO api_keys(key,profile_id,created_at,label) SELECT 'fixture-profile-key',id,123,'fixture' FROM listening_profiles WHERE slug='fixture'`); err != nil {
		t.Fatal(err)
	}
	anonymous := &http.Client{Timeout: 3 * time.Second}
	validReq, _ := http.NewRequest("GET", base+"/apis/listenbrainz/1/validate-token", nil)
	validReq.Header.Set("Authorization", "Token fixture-profile-key")
	validResp, err := anonymous.Do(validReq)
	if err != nil {
		t.Fatal(err)
	}
	validBody, _ := io.ReadAll(validResp.Body)
	validResp.Body.Close()
	if validResp.StatusCode != http.StatusOK || !strings.Contains(string(validBody), `"valid":true`) {
		t.Fatal("fixture profile key was not valid")
	}
	req, _ := http.NewRequest("GET", base+"/admin/settings", nil)
	req.Header.Set("Authorization", "Token fixture-profile-key")
	response, err := anonymous.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("API key accessed settings: %d", response.StatusCode)
	}
	for _, endpoint := range []string{"/admin/settings/save", "/admin/settings/subsonic/test", "/admin/settings/enrichment/test/navidrome", "/admin/settings/enrichment/test/musicbrainz", "/admin/settings/enrichment/test/listenbrainz"} {
		deniedReq, _ := http.NewRequest("POST", base+endpoint, strings.NewReader(""))
		deniedReq.Header.Set("Authorization", "Token fixture-profile-key")
		deniedReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		denied, e := anonymous.Do(deniedReq)
		if e != nil {
			t.Fatal(e)
		}
		denied.Body.Close()
		if denied.StatusCode != http.StatusUnauthorized {
			t.Fatalf("API key POST was accepted: %s %d", endpoint, denied.StatusCode)
		}
	}
	// ISSUE-275: a fresh installation signs in as "default".
	code, _, headers := call("POST", "/admin/login", url.Values{"csrf_token": {extract(login, "csrf_token")}, "username": {"default"}, "password": {"fixture-only"}, "next": {"/admin/settings"}}, "")
	if code != http.StatusSeeOther || headers.Get("Location") != "/admin/settings" {
		t.Fatalf("login status %d", code)
	}
	// Parse the browser-submittable controls of the active section, including selected options.
	getPage := func(tab string) string {
		t.Helper()
		code, body, headers := call("GET", "/admin/settings/"+tab, nil, "")
		if code != 200 || !strings.Contains(headers.Get("Cache-Control"), "no-store") {
			t.Fatalf("%s GET: %d", tab, code)
		}
		return body
	}
	values := func(page string) url.Values {
		t.Helper()
		root, err := xhtml.Parse(strings.NewReader(page))
		if err != nil {
			t.Fatal(err)
		}
		v := url.Values{}
		inside := false
		var walk func(*xhtml.Node)
		walk = func(n *xhtml.Node) {
			attrs := map[string]string{}
			for _, a := range n.Attr {
				attrs[a.Key] = a.Val
			}
			if n.Type == xhtml.ElementNode && n.Data == "form" && strings.Contains(attrs["class"], "server-settings-form") {
				inside = true
				defer func() { inside = false }()
			}
			if inside && n.Type == xhtml.ElementNode && (n.Data == "input" || n.Data == "select") {
				_, disabled := attrs["disabled"]
				name := attrs["name"]
				if name != "" && !disabled {
					value := attrs["value"]
					if n.Data == "select" {
						for c := n.FirstChild; c != nil; c = c.NextSibling {
							if c.Type == xhtml.ElementNode && c.Data == "option" {
								selected := false
								option := ""
								for _, a := range c.Attr {
									if a.Key == "selected" {
										selected = true
									}
									if a.Key == "value" {
										option = a.Val
									}
								}
								if selected {
									value = option
									break
								}
							}
						}
					}
					v.Set(name, value)
				}
			}
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				walk(c)
			}
		}
		walk(root)
		return v
	}
	// The old time document redirects without losing its supported context.
	code, _, redirected := call("GET", "/admin/settings/time?profile=1", nil, "")
	if code != 303 || redirected.Get("Location") != "/admin/settings/general?profile=1#settings-time" {
		t.Fatalf("legacy time redirect: %d %s", code, redirected.Get("Location"))
	}
	// The base route and each section are authorized and expose only their own controls.
	code, basePage, _ := call("GET", "/admin/settings", nil, "")
	if code != 200 || !strings.Contains(basePage, `name="tab" value="general"`) {
		t.Fatal("base route must open the first section")
	}
	groups := map[string]string{"enrichment": "TUNETRAIL_ENRICHMENT_ENABLED", "general": cfg.LOG_LEVEL_ENV, "musicbrainz": cfg.MUSICBRAINZ_URL_ENV, "images": cfg.LASTFM_API_KEY_ENV, "subsonic": cfg.SUBSONIC_URL_ENV, "network": cfg.RelayAllowHTTPKey}
	for tab, name := range groups {
		page := getPage(tab)
		if !strings.Contains(page, `name="`+name+`"`) || !strings.Contains(page, `name="tab" value="`+tab+`"`) {
			t.Fatalf("%s field missing", tab)
		}
		for other, field := range groups {
			if other != tab && strings.Contains(page, `name="`+field+`"`) {
				t.Fatalf("%s contains %s", tab, other)
			}
		}
	}
	images1, images2 := getPage("images"), getPage("images")
	general := getPage("general")
	if !regexp.MustCompile(`(?s)<select[^>]*name="` + regexp.QuoteMeta(cfg.LOG_LEVEL_ENV) + `"[^>]* disabled`).MatchString(general) {
		t.Fatal("override not disabled")
	}
	forged := values(general)
	forged.Set(cfg.LOG_LEVEL_ENV, "debug")
	code, _, _ = call("POST", "/admin/settings/save", forged, "")
	if code != 400 {
		t.Fatalf("forged override: %d", code)
	}
	// Empty or unknown sections cannot submit a valid update.
	for _, invalidTab := range []string{"", "save", "unknown"} {
		invalid := values(getPage("images"))
		invalid.Set("tab", invalidTab)
		status, _, _ := call("POST", "/admin/settings/save", invalid, "")
		if status != http.StatusBadRequest {
			t.Fatalf("invalid tab %q: %d", invalidTab, status)
		}
	}
	// Reject cross-section fields even if they name a valid managed setting.
	forged = values(getPage("images"))
	forged.Set(cfg.FORCE_TZ, "UTC")
	code, _, _ = call("POST", "/admin/settings/save", forged, "")
	if code != 400 {
		t.Fatalf("cross-section input: %d", code)
	}
	original, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	bad := values(images1)
	bad.Del("csrf_token")
	code, _, _ = call("POST", "/admin/settings/save", bad, "")
	if code != 403 {
		t.Fatalf("CSRF: %d", code)
	}
	bad = values(images1)
	code, _, _ = call("POST", "/admin/settings/save", bad, "http://attacker.invalid")
	if code != 403 {
		t.Fatalf("origin: %d", code)
	}
	first := values(images1)
	first.Set(cfg.LASTFM_API_KEY_ENV, "draft-key-one")
	code, _, headers = call("POST", "/admin/settings/save", first, "")
	if code != 303 || headers.Get("Location") != "/admin/settings/images" {
		t.Fatalf("save: %d %s", code, headers.Get("Location"))
	}
	saved, err := os.ReadFile(conf)
	if err != nil || !strings.Contains(string(saved), "draft-key-one") || !strings.Contains(string(saved), "# preserved by the settings form") || !strings.Contains(string(saved), "level='info' # keep original quotes") {
		t.Fatal("save lost value or comments")
	}
	if string(original) == string(saved) {
		t.Fatal("save had no effect")
	}
	stale := values(images2)
	stale.Set(cfg.LASTFM_API_KEY_ENV, "draft-key-two")
	code, body, _ := call("POST", "/admin/settings/save", stale, "")
	if code != 409 || !strings.Contains(body, `value="draft-key-two"`) || extract(body, "revision") != extract(images2, "revision") {
		t.Fatalf("stale draft: %d", code)
	}
	// A revision obtained on another tab conflicts with the same global revision.
	staleTime := values(getPage("general"))
	imageFresh := values(getPage("images"))
	imageFresh.Set(cfg.LASTFM_API_KEY_ENV, "newer-key")
	code, _, _ = call("POST", "/admin/settings/save", imageFresh, "")
	if code != 303 {
		t.Fatalf("second image save: %d", code)
	}
	staleTime.Set(cfg.FORCE_TZ, "UTC")
	code, body, _ = call("POST", "/admin/settings/save", staleTime, "")
	if code != 409 || !strings.Contains(body, `value="UTC"`) {
		t.Fatalf("cross-tab conflict: %d", code)
	}
	invalid := values(getPage("general"))
	invalid.Set(cfg.FORCE_TZ, "Not/A_Timezone")
	code, body, _ = call("POST", "/admin/settings/save", invalid, "")
	if code != 400 || !strings.Contains(body, "valid IANA") || !strings.Contains(body, `value="Not/A_Timezone"`) {
		t.Fatalf("invalid draft: %d", code)
	}
	// Every enrichment test responds in its own tab without saving or accepting foreign fields.
	for _, source := range []string{"navidrome", "musicbrainz", "listenbrainz"} {
		v := values(getPage("enrichment"))
		v.Set("TUNETRAIL_ENRICHMENT_NAVIDROME_PRIORITY", "321")
		v.Del("csrf_token")
		status, _, _ := call("POST", "/admin/settings/enrichment/test/"+source, v, "")
		if status != 403 {
			t.Fatalf("%s CSRF: %d", source, status)
		}
	}
	// Saving a fresh time form keeps the image setting saved by the other tab.
	freshTime := values(getPage("general"))
	freshTime.Set(cfg.FORCE_TZ, "UTC")
	code, _, _ = call("POST", "/admin/settings/save", freshTime, "")
	if code != 303 || !strings.Contains(getPage("images"), `value="newer-key"`) {
		t.Fatal("saving time changed images")
	}
	// The settings route must identify TuneTrail when probing the unsaved draft.
	wantAgent := "TuneTrail/" + Version + " ( https://github.com/ebrgr/tunetrail )"
	var hits atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.UserAgent() != wantAgent {
			http.Error(w, "identify your client", http.StatusForbidden)
			return
		}
		io.WriteString(w, `{"subsonic-response":{"status":"ok"}}`)
	}))
	defer mock.Close()
	sub := values(getPage("subsonic"))
	sub.Set(cfg.SUBSONIC_URL_ENV, mock.URL)
	sub.Set(cfg.SUBSONIC_PARAMS_ENV, "u=demo&p=demo")
	code, body, _ = call("POST", "/admin/settings/subsonic/test", sub, "")
	if code != 200 || hits.Load() != 1 || !strings.Contains(body, `value="u=demo&amp;p=demo"`) {
		t.Fatalf("Subsonic test: %d hits=%d", code, hits.Load())
	}
	// #97: a key is tested the same way, and mixed with a username it is explained without a request.
	sub = values(getPage("subsonic"))
	sub.Set(cfg.SUBSONIC_URL_ENV, mock.URL)
	sub.Set(cfg.SUBSONIC_PARAMS_ENV, "apiKey=demo-key")
	code, _, _ = call("POST", "/admin/settings/subsonic/test", sub, "")
	if code != 200 || hits.Load() != 2 {
		t.Fatalf("Subsonic key test: %d hits=%d", code, hits.Load())
	}
	sub = values(getPage("subsonic"))
	sub.Set(cfg.SUBSONIC_URL_ENV, mock.URL)
	sub.Set(cfg.SUBSONIC_PARAMS_ENV, "apiKey=demo-key&u=demo")
	code, body, _ = call("POST", "/admin/settings/subsonic/test", sub, "")
	if code != 400 || hits.Load() != 2 || !strings.Contains(body, "Use the Subsonic API key alone") {
		t.Fatalf("mixed Subsonic authentication: %d hits=%d", code, hits.Load())
	}
	after, err := os.ReadFile(conf)
	if err != nil || strings.Contains(string(after), "demo-key") || strings.Contains(string(after), "u=demo") || !strings.Contains(string(after), "newer-key") {
		t.Fatal("test changed configuration")
	}
	// Restart the disposable server and verify both sections persisted independently.
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	cmd = exec.Command(os.Args[0], "-test.run=^TestSettingsHTTPJourney$")
	cmd.Env, cmd.Stdout, cmd.Stderr = env, io.Discard, io.Discard
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var restarted string
	for until := time.Now().Add(15 * time.Second); time.Now().Before(until); time.Sleep(100 * time.Millisecond) {
		resp, e := client.Get(base + "/admin/settings")
		if e != nil {
			continue
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode == 200 {
			restarted = string(b)
			break
		}
	}
	if strings.Contains(restarted, `name="username"`) {
		code, _, _ = call("POST", "/admin/login", url.Values{"csrf_token": {extract(restarted, "csrf_token")}, "username": {"admin"}, "password": {"fixture-only"}, "next": {"/admin/settings"}}, "")
		if code != 303 {
			t.Fatalf("restart login: %d", code)
		}
	}
	if !strings.Contains(getPage("images"), `value="newer-key"`) || !strings.Contains(getPage("general"), `value="UTC"`) || !strings.Contains(getPage("general"), "TUNETRAIL_LOG_LEVEL") {
		t.Fatal("saved values or override lost after restart")
	}
	public, err := client.Get(base + "/apis/tunetrail/v1/config")
	if err != nil {
		t.Fatal(err)
	}
	publicBody, _ := io.ReadAll(public.Body)
	public.Body.Close()
	var publicFields map[string]json.RawMessage
	if json.Unmarshal(publicBody, &publicFields) != nil || len(publicFields) != 2 || strings.Contains(string(publicBody), "newer-key") {
		t.Fatal("administrative data exposed publicly")
	}
}
