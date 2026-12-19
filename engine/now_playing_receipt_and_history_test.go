package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/ebrgr/tunetrail/internal/memkv"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// playingBody189 emits a timestamp only when the client actually supplied one.
func playingBody189(track string, at int64, duration int) string {
	timestamp := ""
	if at != 0 {
		timestamp = fmt.Sprintf(`"listened_at":%d,`, at)
	}
	return fmt.Sprintf(`{"listen_type":"playing_now","payload":[{%s"track_metadata":{"artist_name":"Artist 189","track_name":%q,"release_name":"Album 189","additional_info":{"duration":%d}}}]}`, timestamp, track, duration)
}

// TestNowPlayingUsesReceiptTimeWithoutAdmittingHistory checks shared playback state, resolved repeats, receipt timestamps and history admission.
// The upstream HTTP shape omits started_at; TestListenBrainz337Contract covers its wire projection.
func TestNowPlayingUsesReceiptTimeWithoutAdmittingHistory(t *testing.T) {
	a := newProfileTestApp(t)
	const submit = "/apis/listenbrainz/1/submit-listens"
	const api int32 = 1
	empty := playingState333(t, a, api)
	require.Equal(t, false, empty["currently_playing"])
	require.NotContains(t, empty, "started_at")
	before := time.Now().Unix()
	r := a.request("POST", submit, playingBody189("First 189", 0, 180), "first-key", false)
	require.Equal(t, 200, r.Code, r.Body.String())
	first := playingState333(t, a, api)
	require.Equal(t, true, first["currently_playing"])
	require.GreaterOrEqual(t, int64(first["started_at"].(float64)), before)
	require.LessOrEqual(t, int64(first["started_at"].(float64)), time.Now().Unix())
	require.Equal(t, "First 189", first["track"].(map[string]interface{})["title"])
	// A live repeat of the same resolved track is ignored (ISSUE-393).
	explicit := time.Now().Unix() - 30
	for _, at := range []int64{explicit, 0} {
		r = a.request("POST", submit, playingBody189("First 189", at, 180), "phone-key", false)
		require.Equal(t, 200, r.Code, r.Body.String())
		require.Equal(t, first["started_at"], playingState333(t, a, api)["started_at"])
	}
	// The same shared track starts independently in a different profile.
	r = a.request("POST", submit, playingBody189("First 189", explicit-10, 180), "second-key", false)
	require.Equal(t, 200, r.Code, r.Body.String())
	require.Equal(t, float64(explicit-10), playingState333(t, a, 2)["started_at"])
	require.Equal(t, first["started_at"], playingState333(t, a, api)["started_at"])
	r = a.request("POST", submit, playingBody189("Second 189", 0, 180), "first-key", false)
	require.Equal(t, 200, r.Code, r.Body.String())
	changed := playingState333(t, a, api)
	require.GreaterOrEqual(t, changed["started_at"].(float64), first["started_at"].(float64))
	require.Equal(t, "Second 189", changed["track"].(map[string]interface{})["title"])
	// An implausible start on a new playback falls back to receipt time.
	for i, at := range []int64{time.Now().Unix() + 60, time.Now().Unix() - 181, 0, -62135596800} {
		body := playingBody189(fmt.Sprintf("Implausible %d", i), at, 180)
		if at <= 0 {
			// Explicit epoch zero and Go's zero time are invalid, rather than absent.
			body = strings.Replace(playingBody189(fmt.Sprintf("Implausible %d", i), 0, 180), `"payload":[{`, fmt.Sprintf(`"payload":[{"listened_at":%d,`, at), 1)
		}
		before = time.Now().Unix()
		r = a.request("POST", submit, body, "first-key", false)
		require.Equal(t, 200, r.Code, r.Body.String())
		started := int64(playingState333(t, a, api)["started_at"].(float64))
		require.GreaterOrEqual(t, started, before, "timestamp %d", at)
		require.LessOrEqual(t, started, time.Now().Unix())
	}
	r = a.request("POST", submit, playingBody189("Second 189", 0, 180), "first-key", false)
	require.Equal(t, 200, r.Code, r.Body.String())
	for _, table := range []string{"listens", "ingest_events", "outbox"} {
		n, err := a.store.Count("SELECT count(*) FROM " + table)
		require.NoError(t, err)
		require.Zero(t, n, table+" must not be written by playing_now")
	}
	// Finalized listens still use durable admission and the original client timestamp.
	const historical int64 = 1700000000
	r = a.request("POST", submit, listenBody("single", "Historical 189", historical), "first-key", false)
	require.Equal(t, 200, r.Code, r.Body.String())
	found, err := a.store.ResolveNextIngest(context.Background(), &mbz.MbzErrorCaller{})
	require.NoError(t, err)
	require.True(t, found)
	var saved int64
	require.NoError(t, a.store.QueryRow("SELECT listened_at FROM listens WHERE profile_id=1").Scan(&saved))
	require.Equal(t, historical, saved)
	require.Equal(t, "Second 189", playingState333(t, a, api)["track"].(map[string]interface{})["title"])
	// The shared state also survives removing unrelated profiles.
	require.NoError(t, a.store.Exec("DELETE FROM listening_profiles WHERE id IN (2,3)"))
	require.Contains(t, playingState333(t, a, 1), "started_at")
}

// receiptBody189 records when the handler first reads the submitted body.
type receiptBody189 struct {
	*strings.Reader
	firstRead time.Time
}

// Read records body access so the test can distinguish receipt from resolution time.
func (r *receiptBody189) Read(p []byte) (int, error) {
	if r.firstRead.IsZero() {
		r.firstRead = time.Now()
	}
	return r.Reader.Read(p)
}

// TestNowPlayingReceiptBoundary proves the fallback precedes decoding and catalog resolution.
func TestNowPlayingReceiptBoundary(t *testing.T) {
	a := newProfileTestApp(t)
	body := &receiptBody189{Reader: strings.NewReader(playingBody189("Receipt 189", 0, 180))}
	request := httptest.NewRequest("POST", "/apis/listenbrainz/1/submit-listens", body)
	request.Header.Set("Authorization", "Token first-key")
	response := httptest.NewRecorder()
	before := time.Now()
	a.router.ServeHTTP(response, request)
	require.Equal(t, 200, response.Code, response.Body.String())
	value, ok := memkv.Store.Get("now-playing:1")
	require.True(t, ok)
	entry, ok := value.(listening.NowPlayingEntry)
	require.True(t, ok)
	require.False(t, entry.StartedAt.Before(before))
	require.True(t, entry.StartedAt.Before(body.firstRead), "fallback must use handler receipt time")
}

// TestNowPlayingArtworkBeforeHistory checks the typed cache in the artwork visibility gate.
func TestNowPlayingArtworkBeforeHistory(t *testing.T) {
	a := newProfileTestApp(t)
	response := a.request("POST", "/apis/listenbrainz/1/submit-listens", playingBody189("Artwork 189", 0, 180), "first-key", false)
	require.Equal(t, 200, response.Code, response.Body.String())
	track := playingState333(t, a, 1)["track"].(map[string]interface{})
	imageID := uuid.New()
	require.NoError(t, a.store.Exec("UPDATE releases SET image=? WHERE id=?", imageID.String(), int64(track["album_id"].(float64))))
	var data bytes.Buffer
	require.NoError(t, png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 16, 16))))
	require.NoError(t, imagecache.SaveImage(imageID, bytes.NewReader(data.Bytes())))
	t.Cleanup(func() { require.NoError(t, imagecache.DeleteImage(imageID)) })
	response = a.request("GET", fmt.Sprintf("/image/profile/1/%s/128x128.webp", imageID), "", "", false)
	require.Equal(t, 200, response.Code)
	require.Equal(t, "image/webp", response.Header().Get("Content-Type"))
	require.Equal(t, 404, a.request("GET", fmt.Sprintf("/image/profile/2/%s/128x128.webp", imageID), "", "", false).Code)
	n, err := a.store.Count("SELECT count(*) FROM listens")
	require.NoError(t, err)
	require.Zero(t, n)
}

// playingState333 inspects internal start and catalog identity, absent from the ListenBrainz response.
func playingState333(t *testing.T, a *profileTestApp, id int32) map[string]any {
	t.Helper()
	state, err := listening.ReadNowPlaying(db.WithProfile(context.Background(), id), a.store)
	require.NoError(t, err)
	data, err := json.Marshal(state)
	require.NoError(t, err)
	var result map[string]any
	require.NoError(t, json.Unmarshal(data, &result))
	return result
}
