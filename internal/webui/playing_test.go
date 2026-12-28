package webui

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/memkv"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/stretchr/testify/require"
)

// TestPlayingItem356 covers submitted values, catalog fallbacks and unknown optional fields.
func TestPlayingItem356(t *testing.T) {
	for _, tc := range []struct {
		name, metadata, album, duration string
		track                           models.Track
	}{
		{name: "unknown"},
		{name: "synthetic release", track: models.Track{Title: "Single", AlbumTitle: "Single", AlbumID: 2}},
		{name: "explicit eponymous release", metadata: `{"release_name":"Single"}`, track: models.Track{Title: "Single", AlbumTitle: "Single", AlbumID: 2}, album: "Single"},
		{name: "catalog", track: models.Track{AlbumTitle: "Album", AlbumID: 2, Duration: 180}, album: "Album", duration: "3:00"},
		{name: "submitted seconds", metadata: `{"release_name":"Other edition","additional_info":{"duration":330}}`, track: models.Track{AlbumTitle: "Album", AlbumID: 2, Duration: 180}, album: "Other edition", duration: "5:30"},
		{name: "submitted milliseconds", metadata: `{"release_name":" Album ","additional_info":{"duration_ms":330999}}`, track: models.Track{AlbumTitle: "Album", AlbumID: 2}, album: "Album", duration: "5:30"},
		{name: "empty release", metadata: `{"release_name":"  ","additional_info":{"duration":0}}`, track: models.Track{AlbumTitle: "Album", Duration: 60}, album: "Album", duration: "1:00"},
		{name: "negative unknown", metadata: `{"additional_info":{"duration":-1}}`},
		{name: "subsecond unknown", metadata: `{"additional_info":{"duration_ms":500}}`},
		{name: "malformed cache", metadata: `{`, track: models.Track{Duration: 61}, duration: "1:01"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := playingItem("alpha", listening.NowPlaying{Track: tc.track, Submitted: listening.SubmittedMetadata{TrackMeta: json.RawMessage(tc.metadata)}})
			require.Equal(t, tc.album, got.Album)
			require.Equal(t, tc.duration, got.Duration)
		})
	}
}

// TestPlayingDocumentFragmentAndSSE356 exercises live same-track updates without leaking metadata in events.
func TestPlayingDocumentFragmentAndSSE356(t *testing.T) {
	s := pageStore(t)
	catalog, err := i18n.Load("../../langs")
	require.NoError(t, err)
	h, err := NewHandler(s, Options{Languages: catalog})
	require.NoError(t, err)
	server := httptest.NewServer(h)
	defer server.Close()
	t.Cleanup(func() { memkv.Store.Delete("now-playing:1") })
	memkv.Store.Delete("now-playing:1")
	card := regexp.MustCompile(`(?s)<section class="home-playing".*?</section>`)
	readCard := func(partial bool) string {
		t.Helper()
		path := "/alpha?tz=UTC"
		if partial {
			path += "&partial=playing"
		}
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.AddCookie(&http.Cookie{Name: "tunetrail_language", Value: "pt-BR"})
		if partial {
			r.Header.Set("X-TuneTrail-Partial", "1")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		require.Equal(t, http.StatusOK, w.Code)
		if partial {
			require.Contains(t, w.Header().Get("Cache-Control"), "no-store")
		}
		return card.FindString(w.Body.String())
	}
	require.Contains(t, readCard(false), ` hidden`)
	client := &http.Client{Timeout: 5 * time.Second}
	response, err := client.Get(server.URL + "/alpha/events")
	require.NoError(t, err)
	defer response.Body.Close()
	scanner := bufio.NewScanner(response.Body)
	nextToken := func() string {
		t.Helper()
		for scanner.Scan() {
			if value, ok := strings.CutPrefix(scanner.Text(), "data: "); ok {
				return value
			}
		}
		t.Fatalf("missing event: %v", scanner.Err())
		return ""
	}
	require.Equal(t, "none", nextToken())
	started := time.Now().Truncate(time.Second)
	previous := "none"
	for _, metadata := range []string{
		`{"release_name":"Edition <script>bad()</script>","additional_info":{"duration":330,"media_player":"PRIVATE_SOFTWARE","origin_url":"https://private.invalid"}}`,
		`{"release_name":"Updated edition","additional_info":{"duration_ms":331000}}`,
	} {
		memkv.Store.Set("now-playing:1", listening.NowPlayingEntry{TrackID: 1, StartedAt: started, Metadata: listening.SubmittedMetadata{TrackMeta: json.RawMessage(metadata)}}, time.Minute)
		listening.Notify(1)
		token := nextToken()
		require.Regexp(t, `^v[0-9a-f-]+\.[0-9]+$`, token)
		require.NotEqual(t, previous, token)
		previous = token
		full, partial := readCard(false), readCard(true)
		require.NotEmpty(t, full)
		require.Equal(t, full, partial)
		require.Contains(t, full, `data-now-playing="`+token+`"`)
		require.Contains(t, full, `home-playing-album`)
		require.Contains(t, full, `Duração: 5:3`)
		require.Contains(t, full, `Shared Artist`)
		require.NotContains(t, full, `<script>`)
		require.NotContains(t, full, `PRIVATE_SOFTWARE`)
		require.NotContains(t, full, `private.invalid`)
	}
	// An unlinked playback uses the same revision stream, card and expiry.
	memkv.Store.Set("now-playing:1", listening.NowPlayingEntry{
		StartedAt: started,
		UnlinkedTrack: &models.Track{
			Title: "Submitted title", AlbumTitle: "Submitted release", Duration: 60,
			Artists: []models.SimpleArtist{{Name: "Submitted artist"}},
		},
	}, time.Second)
	listening.Notify(1)
	token := nextToken()
	require.NotEqual(t, previous, token)
	full, partial := readCard(false), readCard(true)
	require.Equal(t, full, partial)
	require.Contains(t, full, `data-now-playing="`+token+`"`)
	require.Contains(t, full, "Submitted title")
	require.Contains(t, full, "Submitted release")
	require.Contains(t, full, "Submitted artist")
	require.Contains(t, full, "1:00")
	require.NotContains(t, full, `href=`)
	require.Equal(t, "none", nextToken())
	require.Contains(t, readCard(true), ` hidden`)
}
