package engine_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/engine/handlers"
	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var session string
var apikey string
var loginOnce sync.Once
var apikeyOnce sync.Once

func login(t *testing.T) {
	// Fixture authentication is setup; browser login has dedicated HTML contract tests.
	loginOnce.Do(func() {
		identity, err := admin.Login(t.Context(), store, cfg.DefaultUsername(), cfg.DefaultPassword(), false)
		require.NoError(t, err)
		session = identity.ID.String()
	})
}

func makeAuthRequest(t *testing.T, session, method, endpoint string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequest(method, host()+endpoint, body)
	require.NoError(t, err)
	req.AddCookie(&http.Cookie{
		Name:  "tunetrail_session",
		Value: session,
	})
	req.Header.Set("Content-Type", "application/json")
	t.Logf("Making request to %s with session: %s", endpoint, session)
	return http.DefaultClient.Do(req)
}

// Expects a valid session
func getApiKey(t *testing.T, session string) {
	// Read the bootstrapped fixture key without depending on a retired JSON management route.
	apikeyOnce.Do(func() {
		require.NoError(t, store.QueryRow("SELECT key FROM api_keys WHERE profile_id=1 ORDER BY id LIMIT 1").Scan(&apikey))
	})
}

// truncateTestData removes all music data from the server's database, leaving
// users, sessions, and api_keys intact. Deleting artists cascades to
// artist_aliases, artist_tracks, and artist_releases; the orphan trigger then
// deletes releases, which cascade to release_aliases, tracks, and track_aliases.
func truncateTestData(t *testing.T) {
	t.Helper()
	require.NoError(t, store.Exec("DELETE FROM ingest_events; DELETE FROM listens"))
	require.NoError(t, store.Exec("DELETE FROM artists"))
	// Belt-and-suspenders: delete any releases the trigger may have missed
	// (e.g. releases that were never associated with an artist).
	require.NoError(t, store.Exec("DELETE FROM releases"))
	// Each scenario uses fixed fixture IDs. Only reset the test catalog sequence.
	require.NoError(t, store.Exec("DELETE FROM sqlite_sequence WHERE name='occurrences'"))
}

func newTestDB() *sqlite.Sqlite {
	s, err := sqlite.NewInMemory()
	if err != nil {
		panic(err)
	}

	// Seed the explicit account/profile pair required by the current schema.
	err = s.Exec(`INSERT INTO users(id,username,password) VALUES(1,'test',X'0123'); INSERT INTO listening_profiles(user_id,slug,display_name,created_at) VALUES(1,'default','test',0)`)
	if err != nil {
		panic(err)
	}

	return s
}

func doSubmitListens(t *testing.T) {
	login(t)
	getApiKey(t, session)
	bodies := []string{fmt.Sprintf(`{
		"listen_type": "single",
		"payload": [
			{
				"listened_at": %d,
				"track_metadata": {
					"additional_info": {
						"artist_mbids": [
							"efc787f0-046f-4a60-beff-77b398c8cdf4"
						],
						"artist_names": [
							"さユり"
						],
						"duration_ms": 275960,
						"recording_mbid": "21524d55-b1f8-45d1-b172-976cba447199",
						"release_group_mbid": "3281e0d9-fa44-4337-a8ce-6f264beeae16",
						"release_mbid": "eb790e90-0065-4852-b47d-bbeede4aa9fc",
						"submission_client": "navidrome",
						"submission_client_version": "0.56.1 (fa2cf362)"
					},
					"artist_name": "さユり",
					"release_name": "酸欠少女",
					"track_name": "花の塔"
				}
			}
		]
	}`, time.Now().Add(-2*time.Hour).Unix()), // yesterday
		fmt.Sprintf(`{
		"listen_type": "single",
		"payload": [
			{
				"listened_at": %d,
				"track_metadata": {
					"additional_info": {
						"artist_mbids": [
							"80b3cb83-b7a3-4f79-ad42-8325cefb3626"
						],
						"artist_names": [
							"キタニタツヤ"
						],
						"duration_ms": 197270,
						"recording_mbid": "4e909c21-e7a8-404d-b75a-0c8c2926efb0",
						"release_group_mbid": "89069d92-e495-462c-b189-3431551868ed",
						"release_mbid": "e16a49d6-77f3-4d73-b93c-cac855ce6ad5",
						"submission_client": "navidrome",
						"submission_client_version": "0.56.1 (fa2cf362)"
					},
					"artist_name": "キタニタツヤ",
					"release_name": "Where Our Blue Is",
					"track_name": "Where Our Blue Is"
				}
			}
		]
	}`, time.Now().Unix()),
		fmt.Sprintf(`{
		"listen_type": "single",
		"payload": [
			{
				"listened_at": %d,
				"track_metadata": {
					"additional_info": {
						"artist_mbids": [
							"1262ab85-308b-46e7-b0b5-91fef8e46b62"
						],
						"artist_names": [
							"ネクライトーキー"
						],
						"duration_ms": 241560,
						"recording_mbid": "8eec4f3f-a059-4217-aad1-fbf82e33e756",
						"release_group_mbid": "14f1aff0-dd19-4b42-82dd-720386b6d4c1",
						"release_mbid": "7762d7af-7b6c-454f-977e-1b261743e265",
						"submission_client": "navidrome",
						"submission_client_version": "0.56.1 (fa2cf362)"
					},
					"artist_name": "ネクライトーキー",
					"release_name": "ONE!",
					"track_name": "こんがらがった！"
				}
			}
		]
	}`, time.Now().Add(-1*time.Hour).Unix())}
	for _, body := range bodies {
		submitFixtureListen(t, body)
		waitFixtureResolution(t)
	}
}

// waitFixtureResolution separates HTTP receipt acknowledgement from history assertions.
func waitFixtureResolution(t *testing.T) {
	t.Helper()
	require.Eventually(t, func() bool {
		open, err := store.Count(`SELECT count(*) FROM ingest_events WHERE state IN ('received','retryable')`)
		return err == nil && open == 0
	}, 15*time.Second, 20*time.Millisecond)
}

func doSubmitListensForMergeConflict(t *testing.T) {
	login(t)
	getApiKey(t, session)
	tt := time.Now().Add(-2 * time.Hour).Unix() // yesterday
	bodies := []string{fmt.Sprintf(`{
		"listen_type": "single",
		"payload": [
			{
				"listened_at": %d,
				"track_metadata": {
					"additional_info": {
						"artist_mbids": [
							"efc787f0-046f-4a60-beff-77b398c8cdf4"
						],
						"artist_names": [
							"さユり"
						],
						"duration_ms": 275960,
						"recording_mbid": "21524d55-b1f8-45d1-b172-976cba447199",
						"release_group_mbid": "3281e0d9-fa44-4337-a8ce-6f264beeae16",
						"release_mbid": "eb790e90-0065-4852-b47d-bbeede4aa9fc",
						"submission_client": "navidrome",
						"submission_client_version": "0.56.1 (fa2cf362)"
					},
					"artist_name": "さユり",
					"release_name": "酸欠少女",
					"track_name": "花の塔"
				}
			}
		]
	}`, tt),
		fmt.Sprintf(`{
		"listen_type": "single",
		"payload": [
			{
				"listened_at": %d,
				"track_metadata": {
					"additional_info": {
						"artist_mbids": [
							"efc787f0-046f-4a60-beff-77b398c8cdf4"
						],
						"artist_names": [
							"Sayuri"
						],
						"duration_ms": 241560,
						"recording_mbid": "21524d55-b1f8-45d1-b172-976cba447199",
						"release_group_mbid": "3281e0d9-fa44-4337-a8ce-6f264beeae16",
						"release_mbid": "eb790e90-0065-4852-b47d-bbeede4aa9fc",
						"submission_client": "navidrome",
						"submission_client_version": "0.56.1 (fa2cf362)"
					},
					"artist_name": "Sayuri",
					"release_name": "Sanketsu Girl",
					"track_name": "Tower of Flower"
				}
			}
		]
	}`, tt)}
	for _, body := range bodies {
		submitFixtureListen(t, body)
	}

	waitFixtureResolution(t)
}

// TestGetters follows ingestion through browser catalog pages and ListenBrainz rankings.
func TestGetters(t *testing.T) {
	truncateTestData(t)
	t.Run("Submit Listens", doSubmitListens)
	// Browser entity pages keep the local catalog independently of retired JSON adapters.
	for path, title := range map[string]string{"artist/1": "さユり", "album/1": "酸欠少女", "track/1": "花の塔"} {
		resp, err := http.DefaultClient.Get(host() + "/default/" + path)
		require.NoError(t, err)
		require.Equal(t, 200, resp.StatusCode)
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		require.Contains(t, string(body), title)
	}
	// Listen was saved
	resp, err := http.DefaultClient.Get(host() + "/apis/tunetrail/v1/listens?period=all_time")
	assert.NoError(t, err)
	var listens db.PaginatedResponse[models.Listen]
	err = json.NewDecoder(resp.Body).Decode(&listens)
	require.NoError(t, err)
	require.Len(t, listens.Items, 3)
	assert.EqualValues(t, 2, listens.Items[0].Track.ID)
	assert.Equal(t, "Where Our Blue Is", listens.Items[0].Track.Title)

	// ListenBrainz rankings expose upstream arrays and counts rather than legacy items.
	for _, kind := range []string{"artists", "releases", "recordings"} {
		resp, err = http.DefaultClient.Get(host() + "/apis/listenbrainz/1/stats/user/default/" + kind + "?range=all_time")
		require.NoError(t, err)
		require.Equal(t, 200, resp.StatusCode)
		var ranking struct{ Payload map[string]json.RawMessage }
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&ranking))
		require.NoError(t, resp.Body.Close())
		var items []map[string]any
		require.NoError(t, json.Unmarshal(ranking.Payload[kind], &items))
		require.Len(t, items, 3)
	}

	truncateTestData(t)
}

// TestValidateToken covers the upstream invalid-token contract without changing submission authorization.
func TestValidateToken(t *testing.T) {
	login(t)
	getApiKey(t, session)

	req, err := http.NewRequest("GET", host()+"/apis/listenbrainz/1/validate-token", nil)
	require.NoError(t, err)
	req.Header.Add("Authorization", fmt.Sprintf("Token %s", apikey))
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	var actual handlers.LbzValidateResponse
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&actual))
	t.Log(actual)
	var expected handlers.LbzValidateResponse
	expected.Code = 200
	expected.Message = "Token valid."
	expected.Valid = true
	expected.UserName = "default"
	assert.True(t, assert.ObjectsAreEqual(expected, actual))

	req, err = http.NewRequest("GET", host()+"/apis/listenbrainz/1/validate-token", nil)
	require.NoError(t, err)
	req.Header.Add("Authorization", "Token thisisasuperinvalidtoken")
	resp, err = http.DefaultClient.Do(req)
	require.NoError(t, err)
	assert.Equal(t, 200, resp.StatusCode)

	req, err = http.NewRequest("GET", host()+"/apis/listenbrainz/1/validate-token", nil)
	require.NoError(t, err)
	resp, err = http.DefaultClient.Do(req)
	require.NoError(t, err)
	assert.Equal(t, 400, resp.StatusCode)
}

func TestStats(t *testing.T) {
	truncateTestData(t)
	// zeroes
	resp, err := http.DefaultClient.Get(host() + "/apis/tunetrail/v1/stats")
	t.Log(resp)
	require.NoError(t, err)

	t.Run("Submit Listens", doSubmitListens)

	resp, err = http.DefaultClient.Get(host() + "/apis/tunetrail/v1/stats?period=all_time")
	t.Log(resp)
	require.NoError(t, err)
	var actual handlers.StatsResponse
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&actual))
	assert.EqualValues(t, 3, actual.ListenCount)
	assert.EqualValues(t, 3, actual.TrackCount)
	assert.EqualValues(t, 3, actual.AlbumCount)
	assert.EqualValues(t, 3, actual.ArtistCount)
	assert.EqualValues(t, 11, actual.MinutesListened)
	assert.EqualValues(t, 1, actual.AlbumsPerArtist)
	assert.EqualValues(t, 1, actual.TracksPerArtist)

	// TODO: Make a better test for this
	assert.Contains(t, []float32{1.5, 3}, actual.AvgDailyPlays)

	// there is most certainly a better way to do this
	// so that the time of day does not effect counts
	assert.Contains(t, []int{1, 2}, actual.LongestStreak)
	assert.Contains(t, []int{1, 2}, actual.DaysActive)
}

// TestNowPlaying verifies the upstream playing-now envelope after submission.
func TestNowPlaying(t *testing.T) {
	truncateTestData(t)
	t.Run("Submit Listens", doSubmitListens)

	// no playing
	resp, err := http.DefaultClient.Get(host() + "/apis/listenbrainz/1/user/default/playing-now")
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	var result struct {
		Payload struct {
			Count   int
			Listens []struct {
				TrackMetadata struct {
					TrackName string `json:"track_name"`
				} `json:"track_metadata"`
			}
		}
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&result))
	require.Zero(t, result.Payload.Count)

	body := `{
		"listen_type": "playing_now",
		"payload": [
			{
				"track_metadata": {
					"additional_info": {
						"artist_mbids": [
							"efc787f0-046f-4a60-beff-77b398c8cdf4"
						],
						"artist_names": [
							"さユり"
						],
						"duration_ms": 275960,
						"recording_mbid": "21524d55-b1f8-45d1-b172-976cba447199",
						"release_group_mbid": "3281e0d9-fa44-4337-a8ce-6f264beeae16",
						"release_mbid": "eb790e90-0065-4852-b47d-bbeede4aa9fc",
						"submission_client": "navidrome",
						"submission_client_version": "0.56.1 (fa2cf362)"
					},
					"artist_name": "さユり",
					"release_name": "酸欠少女",
					"track_name": "花の塔"
				}
			}
		]
	}`

	req, err := http.NewRequest("POST", host()+"/apis/listenbrainz/1/submit-listens", strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Add("Authorization", fmt.Sprintf("Token %s", apikey))
	resp, err = http.DefaultClient.Do(req)
	require.NoError(t, err)
	respBytes, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, `{"status": "ok"}`, string(respBytes))

	// yes playing
	resp, err = http.DefaultClient.Get(host() + "/apis/listenbrainz/1/user/default/playing-now")
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&result))
	require.Equal(t, 1, result.Payload.Count)
	require.Equal(t, "花の塔", result.Payload.Listens[0].TrackMetadata.TrackName)
}

// submitFixtureListen lets bulk server fixtures honor production rate limits without disabling login tests.
func submitFixtureListen(t *testing.T, body string) {
	t.Helper()
	// The integration client honors the same fixed-window budget as deployed players.
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequest("POST", host()+"/apis/listenbrainz/1/submit-listens", strings.NewReader(body))
		require.NoError(t, err)
		req.Header.Add("Authorization", fmt.Sprintf("Token %s", apikey))
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		respBytes, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		if resp.StatusCode == http.StatusTooManyRequests && attempt < 2 {
			delay, err := strconv.Atoi(resp.Header.Get("X-RateLimit-Reset-In"))
			require.NoError(t, err)
			require.LessOrEqual(t, delay, 10)
			time.Sleep(time.Duration(delay)*time.Second + 100*time.Millisecond)
			continue
		}
		assert.Equal(t, `{"status": "ok"}`, string(respBytes))
		break
	}
}
