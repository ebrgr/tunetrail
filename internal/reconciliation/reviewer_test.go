package reconciliation

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/listenbrainz"
	"github.com/ebrgr/tunetrail/internal/testfixtures"
	"github.com/stretchr/testify/require"
)

type observedStore087 struct {
	Store
	admissions int
}

// AdmitOccurrence counts admissions to prove reviewing a snapshot cannot import it.
func (s *observedStore087) AdmitOccurrence(ctx context.Context, b ingest.Batch) ([]ingest.Result, error) {
	s.admissions++
	return s.Store.AdmitOccurrence(ctx, b)
}

// TestReviewTimestamp087 renews only time on local reads and keeps exact-list consent binding.
func TestReviewTimestamp087(t *testing.T) {
	ctx := t.Context()
	s, err := sqlite.NewInMemory()
	require.NoError(t, err)
	defer s.Close(ctx)
	testfixtures.Profile(t, s, 1, "fictional", "Fictional", 0)
	calls := 0
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		require.Equal(t, "/validate-token", r.URL.Path)
		fmt.Fprint(w, `{"valid":true,"user_name":"fictional"}`)
	}))
	defer remote.Close()
	// UTC matches what JSON reads back in any host time zone (ISSUE-322).
	now := time.Unix(1800000000, 0).UTC()
	observed := &observedStore087{Store: s}
	m := Manager{Root: t.TempDir(), Client: Client{Base: remote.URL}, Store: observed, Now: func() time.Time { return now }}
	// ListenedAt is UTC so it equals what the JSON round trip returns on a UTC runner (ISSUE-323).
	j := Job{Version: 1, Profile: 1, ID: "fictional-job", Account: "fictional", Phase: "ready", Digest: ingest.Digest([]byte("unchanged")), Updated: now, Entries: []Entry{{Key: "stable:1", Item: ingest.Item{ListenedAt: time.Unix(1700000000, 0).UTC(), Snapshot: ingest.Snapshot{Artist: "Fictional artist", Title: "Fictional track"}}}}}
	path := filepath.Join(m.Root, "reconciliation", "1", "job.json")
	require.NoError(t, WriteJSON(path, j))
	now = now.Add(31 * time.Minute)
	// Without any review, the old snapshot expires.
	require.ErrorIs(t, m.Update(ctx, 1, "synthetic", j.ID, Confirmation(j)), ErrChanged)
	beforeCalls := calls
	for range 3 {
		now = now.Add(29 * time.Minute)
		loaded, e := m.Load(ctx, 1)
		require.NoError(t, e)
		require.Equal(t, now, loaded.Updated)
		var stored Job
		require.NoError(t, ReadJSON(path, &stored))
		expected := j
		expected.Updated = now
		require.Equal(t, expected, stored, "GET stores only time, not derived decisions or consent")
	}
	require.Equal(t, beforeCalls, calls)
	require.Zero(t, observed.admissions)
	loaded, err := m.Load(ctx, 1)
	require.NoError(t, err)
	consent := Confirmation(loaded)
	now = now.Add(29 * time.Minute)
	require.NoError(t, m.Exclude(ctx, 1, j.ID, []string{"stable:1"}, false))
	var stored Job
	require.NoError(t, ReadJSON(path, &stored))
	require.Equal(t, now, stored.Updated)
	require.ErrorIs(t, m.Update(ctx, 1, "synthetic", j.ID, consent), ErrChanged, "selection invalidates old exact-list consent")
	require.NoError(t, m.Exclude(ctx, 1, j.ID, []string{"stable:1"}, true))
	loaded, err = m.Load(ctx, 1)
	require.NoError(t, err)
	require.NoError(t, m.Update(ctx, 1, "synthetic", j.ID, Confirmation(loaded)))
	require.Zero(t, observed.admissions, "POST only queues durable intent")
	_, err = m.Advance(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, 1, observed.admissions)
}

// TestExportRecovery087 covers local cancellation, vanished exports and permanently unusable downloads.
func TestExportRecovery087(t *testing.T) {
	var oversized bytes.Buffer
	zw := zip.NewWriter(&oversized)
	for n := range 1001 {
		_, err := zw.Create(fmt.Sprintf("ignored/%d", n))
		require.NoError(t, err)
	}
	require.NoError(t, zw.Close())
	for _, tc := range []struct {
		name, reason string
		statusCode   int
		body         []byte
		content      string
	}{
		{"missing-status", "export_missing", 404, nil, ""},
		{"bad-zip", "export_format", 200, []byte("invalid synthetic archive"), "application/zip"},
		{"wrong-format", "export_format", 200, []byte("synthetic html"), "text/html"},
		{"limit", "export_limit", 200, oversized.Bytes(), "application/zip"},
		{"missing-download", "export_missing", 200, nil, "404"},
		{"download-error", "download_failed", 200, nil, "500"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			s, err := sqlite.NewInMemory()
			require.NoError(t, err)
			defer s.Close(ctx)
			testfixtures.Profile(t, s, 1, "fictional", "Fictional", 0)
			created := 0
			// UTC matches what JSON reads back in any host time zone (ISSUE-322).
			now := time.Unix(1800000000, 0).UTC()
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				require.Empty(t, r.URL.RawQuery)
				switch r.URL.Path {
				case "/validate-token":
					fmt.Fprint(w, `{"valid":true,"user_name":"fictional"}`)
				case "/export/list":
					fmt.Fprint(w, `[{"export_id":42,"status":"waiting"}]`)
				case "/export/":
					created++
					fmt.Fprint(w, `{"export_id":43,"status":"waiting"}`)
				case "/export/42":
					if tc.statusCode == 404 {
						w.WriteHeader(404)
					} else {
						fmt.Fprint(w, `{"export_id":42,"status":"completed"}`)
					}
				case "/export/42/download":
					if tc.content == "404" {
						w.WriteHeader(404)
					} else if tc.content == "500" {
						w.WriteHeader(500)
					} else {
						w.Header().Set("Content-Type", tc.content)
						_, err := w.Write(tc.body)
						require.NoError(t, err)
					}
				default:
					t.Errorf("unexpected %s", r.URL.Path)
					w.WriteHeader(500)
				}
			}))
			defer remote.Close()
			m := Manager{Root: t.TempDir(), Client: Client{Base: remote.URL}, Store: s, Now: func() time.Time { return now }}
			require.NoError(t, m.Start(ctx, 1, "synthetic"))
			j, err := m.Load(ctx, 1)
			require.NoError(t, err)
			require.Equal(t, "waiting", j.Phase)
			now = now.Add(time.Minute)
			require.NoError(t, m.Update(ctx, 1, "synthetic", j.ID, ""))
			failed, err := m.Load(ctx, 1)
			require.NoError(t, err)
			require.Equal(t, "failed", failed.Phase)
			require.Equal(t, tc.reason, failed.Error)
			require.NoError(t, m.Start(ctx, 1, "synthetic"))
			retry, err := m.Load(ctx, 1)
			require.NoError(t, err)
			require.EqualValues(t, 43, retry.ExportID)
			require.Equal(t, 1, created)
			require.ErrorIs(t, m.Cancel(ctx, 1, j.ID), ErrChanged)
			require.NoError(t, m.Cancel(ctx, 1, retry.ID))
			cancelled, err := m.Load(ctx, 1)
			require.NoError(t, err)
			require.Equal(t, "export_cancelled", cancelled.Error)
			// An interrupted request with no known export ID can also be abandoned locally, without a network call.
			cancelled.Phase = "requesting"
			cancelled.ExportID = 0
			require.NoError(t, WriteJSON(filepath.Join(m.Root, "reconciliation", "1", "job.json"), cancelled))
			require.NoError(t, m.Cancel(ctx, 1, cancelled.ID))
		})
	}
}

// TestOriginSenders087 uses the public field shapes with entirely fictional tracks and identifiers.
func TestOriginSenders087(t *testing.T) {
	for _, tc := range []struct{ name, info, origin, sender string }{
		{"Spotify importer", `{"music_service":"spotify.com","submission_client":"listenbrainz","spotify_id":"fictional-track"}`, "Spotify", "listenbrainz"},
		{"Navidrome", `{"submission_client":"navidrome"}`, "Navidrome", ""},
		{"Pano", `{"media_player":"sPoTiFy","submission_client":"Pano Scrobbler"}`, "Spotify", "Pano Scrobbler"},
		{"Web", `{"music_service_name":"Spotify","submission_client":"Web Scrobbler"}`, "Spotify", "Web Scrobbler"},
		{"multi", `{"music_service":"SPOTIFY.COM","music_service_name":"ignored name","media_player":"ignored player","submission_client":"multi-scrobbler"}`, "Spotify", "multi-scrobbler"},
		{"Android", `{"media_player":"Spotify","submission_client":"ListenBrainz Android"}`, "Spotify", "ListenBrainz Android"},
		{"BrainzPlayer Spotify", `{"music_service":"spotify","music_service_name":"ignored","media_player":"BrainzPlayer","submission_client":"BrainzPlayer"}`, "Spotify", "BrainzPlayer"},
		{"BrainzPlayer Apple", `{"music_service":"apple_music","media_player":"BrainzPlayer","submission_client":"BrainzPlayer"}`, "Apple Music", "BrainzPlayer"},
		{"BrainzPlayer SoundCloud", `{"music_service":"soundcloud","media_player":"BrainzPlayer","submission_client":"BrainzPlayer"}`, "SoundCloud", "BrainzPlayer"},
		{"BrainzPlayer YouTube", `{"music_service":"youtube.com","media_player":"BrainzPlayer","submission_client":"BrainzPlayer"}`, "YouTube", "BrainzPlayer"},
		{"BrainzPlayer Funkwhale", `{"music_service":"fictional-funkwhale.example","media_player":"BrainzPlayer","submission_client":"BrainzPlayer"}`, "fictional-funkwhale.example", "BrainzPlayer"},
		{"BrainzPlayer Navidrome", `{"music_service_name":"Navidrome","media_player":"BrainzPlayer","submission_client":"BrainzPlayer"}`, "Navidrome", "BrainzPlayer"},
		{"Lastfm importer", `{"original_submission_client":"Fictional player","submission_client":"Last.fm importer"}`, "Fictional player", "Last.fm importer"},
		{"Audioscrobbler importer", `{"original_submission_client":"Fictional player","submission_client":"Audioscrobbler importer"}`, "Fictional player", "Audioscrobbler importer"},
		{"Maloja importer", `{"submission_client":"Maloja importer"}`, "Maloja importer", ""},
		{"Spinitron importer", `{"submission_client":"Spinitron importer"}`, "Spinitron importer", ""},
		{"Libre importer", `{"music_service":"libre.fm","submission_client":"listenbrainz"}`, "Libre.fm", "listenbrainz"},
		{"Pano importer", `{"media_player":"Spotify","original_submission_client":"ignored original","submission_client":"Pano importer"}`, "Spotify", "Pano importer"},
		{"Manual", `{"submission_client":"listenbrainz web"}`, "listenbrainz web", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var info listenbrainz.LbzAdditionalInfo
			require.NoError(t, json.Unmarshal([]byte(tc.info), &info))
			var b bytes.Buffer
			z := zip.NewWriter(&b)
			f, err := z.Create("listens/2024/1.jsonl")
			require.NoError(t, err)
			_, err = fmt.Fprintf(f, `{"listened_at":1700000000.25,"track_metadata":{"artist_name":"Fictional artist","track_name":"Fictional track","additional_info":%s}}`, tc.info)
			require.NoError(t, err)
			require.NoError(t, z.Close())
			items, err := ReadArchive(t.Context(), bytes.NewReader(b.Bytes()), int64(b.Len()))
			require.NoError(t, err)
			require.Len(t, items, 1)
			e := Entry{Item: items[0]}
			require.Equal(t, tc.origin, e.Origin())
			require.Equal(t, tc.sender, e.Sender())
			require.Equal(t, info.SubmissionClient, e.Item.Snapshot.SubmissionClient)
			require.Equal(t, info.MusicService, e.Item.Snapshot.MusicService)
			require.Equal(t, info.MusicServiceName, e.Item.Snapshot.MusicServiceName)
			require.Equal(t, info.OriginalSubmissionClient, e.Item.Snapshot.OriginalSubmissionClient)
			general := ingest.ListenBrainzSnapshot(listenbrainz.LbzTrackMeta{AdditionalInfo: info})
			expected := info.MediaPlayer
			if expected == "" {
				expected = info.SubmissionClient
			}
			require.Equal(t, expected, general.Client, "existing client grouping must not change")
		})
	}
}

// TestLegacyManifestOrigins087 preserves old manifests, exclusions and import identity when a new export adds provenance.
func TestLegacyManifestOrigins087(t *testing.T) {
	ctx := t.Context()
	s, err := sqlite.NewInMemory()
	require.NoError(t, err)
	defer s.Close(ctx)
	testfixtures.Profile(t, s, 1, "fictional", "Fictional", 0)
	richer := false
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/validate-token":
			fmt.Fprint(w, `{"valid":true,"user_name":"fictional"}`)
		case "/export/list":
			fmt.Fprint(w, `[]`)
		case "/export/":
			fmt.Fprint(w, `{"export_id":42,"status":"completed"}`)
		case "/export/42/download":
			info := `{"submission_client":"listenbrainz"}`
			if richer {
				info = `{"music_service":"spotify.com","submission_client":"listenbrainz","spotify_id":"fictional"}`
			}
			var b bytes.Buffer
			z := zip.NewWriter(&b)
			f, err := z.Create("listens/2024/1.jsonl")
			require.NoError(t, err)
			_, err = fmt.Fprintf(f, `{"listened_at":1700000000,"track_metadata":{"artist_name":"Fictional artist","track_name":"Fictional track","additional_info":%s}}`, info)
			require.NoError(t, err)
			require.NoError(t, z.Close())
			w.Header().Set("Content-Type", "application/zip")
			_, err = w.Write(b.Bytes())
			require.NoError(t, err)
		default:
			t.Errorf("unexpected %s", r.URL.Path)
			w.WriteHeader(500)
		}
	}))
	defer remote.Close()
	// UTC matches what JSON reads back in any host time zone (ISSUE-322).
	now := time.Unix(1800000000, 0).UTC()
	m := Manager{Root: t.TempDir(), Client: Client{Base: remote.URL}, Store: s, Now: func() time.Time { return now }}
	require.NoError(t, m.Start(ctx, 1, "synthetic"))
	old, err := m.Load(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, "listenbrainz", old.Entries[0].Origin())
	require.NoError(t, m.Exclude(ctx, 1, old.ID, []string{old.Entries[0].Key}, false))
	now = now.Add(time.Hour)
	loaded, err := m.Load(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, old.Digest, loaded.Digest)
	require.Equal(t, old.Entries[0].Item, loaded.Entries[0].Item)
	richer = true
	require.NoError(t, m.Start(ctx, 1, "synthetic"))
	fresh, err := m.Load(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, old.Entries[0].Key, fresh.Entries[0].Key)
	require.Equal(t, "excluded", fresh.Entries[0].Status)
	require.Equal(t, "Spotify", fresh.Entries[0].Origin())
	require.Equal(t, "listenbrainz", fresh.Entries[0].Item.Snapshot.Client, "raw service does not change recorded client grouping")
}
