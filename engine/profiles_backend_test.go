package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/importer"
	"github.com/ebrgr/tunetrail/internal/memkv"
	"github.com/ebrgr/tunetrail/internal/testfixtures"

	"github.com/ebrgr/tunetrail/internal/catalog"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"
)

// Each contract request represents an independent client unless the test explicitly fixes its address.
var profileRequestSequence atomic.Uint64

type profileTestApp struct {
	store  *sqlite.Sqlite
	router http.Handler
	cookie string
	// playback resolves playing-now tracks in the background, as in production (#102).
	playback *catalog.PlaybackResolver
	// musicbrainz answers both playing now and the history, as one server would (#152).
	musicbrainz mbz.MusicBrainzCaller
}

// newProfileTestApp wires the same runtime operations as the production engine.
func newProfileTestApp(t *testing.T) *profileTestApp {
	return newProfileTestAppWith(t, &mbz.MbzErrorCaller{})
}

// newProfileTestAppWith lets a test choose what MusicBrainz answers (#152).
func newProfileTestAppWith(t *testing.T, caller mbz.MusicBrainzCaller) *profileTestApp {
	t.Helper()
	return newProfileTestAppOver(t, caller, TestImageCache(), TestImports(), nil)
}

// newProfileTestAppOver wires an installation over its own image cache and import settings, so
// that one process can hold two installations with different folders (#158)
// or different forced time zones (#162).
func newProfileTestAppOver(t *testing.T, caller mbz.MusicBrainzCaller, cache *imagecache.Cache, imports *importer.Importer, forced *time.Location) *profileTestApp {
	t.Helper()
	for _, id := range []int{1, 2, 3} {
		memkv.Store.Delete(fmt.Sprintf("now-playing:%d", id))
	}
	t.Cleanup(func() {
		for _, id := range []int{1, 2, 3} {
			memkv.Store.Delete(fmt.Sprintf("now-playing:%d", id))
		}
	})
	s, err := sqlite.NewInMemory()
	require.NoError(t, err)
	require.NoError(t, s.ConfigureRelayRuntime(relayRuntime()))
	t.Cleanup(func() { s.Close(context.Background()) })
	admin, err := s.SaveUser(context.Background(), db.SaveUserOpts{Username: "administrator", Password: "test-password", Role: models.UserRoleAdmin})
	require.NoError(t, err)
	testfixtures.Profile(t, s, 2, "second", "Second", 123)
	testfixtures.Profile(t, s, 3, "empty", "Empty", 123)
	for _, k := range []struct {
		key string
		id  int32
	}{{"first-key", 1}, {"phone-key", 1}, {"second-key", 2}} {
		_, err := s.SaveApiKey(context.Background(), db.SaveApiKeyOpts{Key: k.key, ProfileID: k.id})
		require.NoError(t, err)
	}
	session, err := s.SaveSession(context.Background(), admin.ID, time.Now().Add(time.Hour), false)
	require.NoError(t, err)
	playback := catalog.NewPlaybackResolver(s, caller, nil, cache)
	playback.Start(context.Background())
	t.Cleanup(func() { <-playback.Shutdown() })
	router := chi.NewRouter()
	var ready atomic.Bool
	ready.Store(true)
	bindRoutes(router, &ready, s, caller, nil, playback, nil, cache, imports, nil, forced)
	return &profileTestApp{s, router, session.ID.String(), playback, caller}
}

// settlePlayback waits until the background linked, or gave up on, every submitted playback (#102).
func (a *profileTestApp) settlePlayback(t *testing.T) {
	t.Helper()
	require.Eventually(t, a.playback.Idle, 5*time.Second, time.Millisecond)
}

func (a *profileTestApp) request(method, url, body, key string, admin bool) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://koito.test"+url, strings.NewReader(body))
	r.RemoteAddr = fmt.Sprintf("[2001:db8:0:%x::1]:1234", profileRequestSequence.Add(1))
	r.Header.Set("Content-Type", "application/json")
	if key != "" {
		r.Header.Set("Authorization", "Token "+key)
	}
	if admin {
		r.AddCookie(&http.Cookie{Name: "tunetrail_session", Value: a.cookie})
	}
	w := httptest.NewRecorder()
	a.router.ServeHTTP(w, r)
	return w
}

// resolveFixtureHistory drains the test worker before checking persisted history.
func resolveFixtureHistory(t *testing.T, a *profileTestApp) {
	t.Helper()
	for {
		found, err := a.store.ResolveNextIngest(t.Context(), a.musicbrainz)
		require.NoError(t, err)
		if !found {
			return
		}
	}
}

func listenBody(kind, track string, ts int64) string {
	return fmt.Sprintf(`{"listen_type":%q,"payload":[{"listened_at":%d,"track_metadata":{"artist_name":"Shared Artist","release_name":"Shared Album","track_name":%q,"additional_info":{"duration":180}}}]}`, kind, ts, track)
}
func getJSON(t *testing.T, a *profileTestApp, path string) map[string]any {
	t.Helper()
	w := a.request("GET", path, "", "", false)
	require.Equal(t, 200, w.Code, w.Body.String())
	var result map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
	return result
}

// TestProfileBackendIsolationAndIngestion checks scoped TuneTrail reads after ingestion.
func TestProfileBackendIsolationAndIngestion(t *testing.T) {
	a := newProfileTestApp(t)
	ts := time.Now().Add(-time.Hour).Unix()
	// Simultaneous identical music is two distinct scrobbles, not a coalesced request.
	var wg sync.WaitGroup
	codes := make(chan int, 2)
	for _, key := range []string{"first-key", "second-key"} {
		wg.Add(1)
		go func(key string) {
			defer wg.Done()
			w := a.request("POST", "/apis/listenbrainz/1/submit-listens", listenBody("single", "Shared Track", ts), key, false)
			codes <- w.Code
		}(key)
	}
	wg.Wait()
	close(codes)
	for code := range codes {
		require.Equal(t, 200, code)
	}
	w := a.request("POST", "/apis/listenbrainz/1/submit-listens", listenBody("single", "Shared Track", ts+10), "phone-key", false)
	require.Equal(t, 200, w.Code, w.Body.String())
	w = a.request("POST", "/apis/listenbrainz/1/submit-listens", listenBody("single", "Other Track", ts+2), "second-key", false)
	require.Equal(t, 200, w.Code, w.Body.String())
	resolveFixtureHistory(t, a)
	require.Equal(t, float64(2), getJSON(t, a, "/apis/tunetrail/v1/profiles/default/stats")["listen_count"])
	require.Equal(t, float64(2), getJSON(t, a, "/apis/tunetrail/v1/profiles/second/stats")["listen_count"])
	require.Equal(t, float64(1), getJSON(t, a, "/apis/tunetrail/v1/profiles/default/stats")["track_count"])
	require.Equal(t, float64(2), getJSON(t, a, "/apis/tunetrail/v1/profiles/second/stats")["track_count"])
	empty := getJSON(t, a, "/apis/tunetrail/v1/profiles/empty/stats")
	require.Equal(t, float64(0), empty["listen_count"])
	require.Equal(t, float64(0), empty["avg_daily_plays"])
	require.Equal(t, 409, a.request("GET", "/apis/tunetrail/v1/stats", "", "", false).Code)
	require.Equal(t, 404, a.request("GET", "/apis/tunetrail/v1/profiles/missing/stats", "", "", false).Code)
	var sharedID, otherID int32
	require.NoError(t, a.store.QueryRow(`SELECT track_id FROM track_aliases WHERE alias='Shared Track' AND is_primary=1`).Scan(&sharedID))
	require.NoError(t, a.store.QueryRow(`SELECT track_id FROM track_aliases WHERE alias='Other Track' AND is_primary=1`).Scan(&otherID))
	ctx := db.WithProfile(t.Context(), 1)
	shared, err := a.store.GetTrack(ctx, db.GetTrackOpts{ID: sharedID})
	require.NoError(t, err)
	require.EqualValues(t, 2, shared.ListenCount)
	require.EqualValues(t, 360, shared.TimeListened)
	second, err := a.store.GetTrack(db.WithProfile(t.Context(), 2), db.GetTrackOpts{ID: sharedID})
	require.NoError(t, err)
	require.EqualValues(t, 1, second.ListenCount)
	require.Equal(t, 404, a.request("GET", fmt.Sprintf("/default/track/%d", otherID), "", "", false).Code)
	// A new playing-now track has no recorded listen yet, but must be visible only here.
	w = a.request("POST", "/apis/listenbrainz/1/submit-listens", listenBody("playing_now", "Unplayed Track", 0), "second-key", false)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.EqualValues(t, 1, getJSON(t, a, "/apis/listenbrainz/1/user/second/playing-now")["payload"].(map[string]any)["count"])
	require.EqualValues(t, 0, getJSON(t, a, "/apis/listenbrainz/1/user/default/playing-now")["payload"].(map[string]any)["count"])
	search := a.request("GET", "/default/search?q=Other", "", "", false)
	require.Equal(t, 200, search.Code)
	require.NotContains(t, search.Body.String(), "Other Track")
	search = a.request("GET", "/second/search?q=Other", "", "", false)
	require.Equal(t, 200, search.Code)
	require.Contains(t, search.Body.String(), "Other Track")
	// Public JSON contains metadata only, never ingest credentials.
	w = a.request("GET", "/apis/tunetrail/v1/profiles", "", "", false)
	require.Equal(t, 200, w.Code)
	require.NotContains(t, w.Body.String(), "first-key")
	// Deleting a single profile's shared listen cannot erase the other's.
	w = removeListen332(t, a, a.cookie, "default", int(sharedID), ts, "")
	require.Equal(t, 303, w.Code)
	require.Equal(t, float64(1), getJSON(t, a, "/apis/tunetrail/v1/profiles/default/stats")["listen_count"])
	require.Equal(t, float64(2), getJSON(t, a, "/apis/tunetrail/v1/profiles/second/stats")["listen_count"])
}

// TestProfileImportAndRelay checks import statistics and relay isolation at TuneTrail URLs.
func TestProfileImportAndRelay(t *testing.T) {
	a := newProfileTestApp(t)

	body := fmt.Sprintf(`{"scrobbles":[{"time":%d,"track":{"artists":["Imported Artist"],"title":"Imported Track","album":{"albumtitle":"Imported Album"}}}]}`, time.Now().Add(-time.Hour).Unix())
	w := a.adminUpload(t, "POST", "/admin/profile/2/import", map[string]string{"format": "maloja"}, "file", "history.json", []byte(body), true)
	require.Equal(t, 303, w.Code, w.Body.String())
	resolveFixtureHistory(t, a)
	require.Equal(t, float64(0), getJSON(t, a, "/apis/tunetrail/v1/profiles/default/stats")["listen_count"])
	require.Equal(t, float64(1), getJSON(t, a, "/apis/tunetrail/v1/profiles/second/stats")["listen_count"])
	received := make(chan string, 4)
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received <- r.Header.Get("Authorization")
		w.WriteHeader(200)
	}))
	defer relay.Close()
	startFixtureRelay(t, a, 1, relay.URL)
	require.Equal(t, 401, taskRequest139(a, "POST", "/admin/profile/1/relay/save", "", nil, map[string]string{"Authorization": "Token first-key"}).Code)
	require.Equal(t, 303, relayForm268(t, a, "/account/relay", a.cookie, 1, "default", "save", relay.URL, "external-token", nil).Code)
	ts := time.Now().Add(-time.Hour).Unix()
	require.Equal(t, 200, a.request("POST", "/apis/listenbrainz/1/submit-listens", listenBody("single", "Relay Track", ts), "first-key", false).Code)
	resolveFixtureHistory(t, a)
	select {
	case token := <-received:
		require.Equal(t, "Token external-token", token)
	case <-time.After(2 * time.Second):
		t.Fatal("profile relay not called")
	}
	require.Equal(t, 200, a.request("POST", "/apis/listenbrainz/1/submit-listens", listenBody("single", "Relay Track", ts), "second-key", false).Code)
	resolveFixtureHistory(t, a)
	select {
	case <-received:
		t.Fatal("another profile was forwarded to the relay")
	case <-time.After(100 * time.Millisecond):
	}
	require.Equal(t, 303, relayForm268(t, a, "/account/relay", a.cookie, 1, "default", "remove", "", "", nil).Code)
}
