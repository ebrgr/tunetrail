package webui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	feedbackview "github.com/ebrgr/tunetrail/internal/feedback"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/memkv"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/ebrgr/tunetrail/internal/testfixtures"
	"github.com/stretchr/testify/require"
)

// targeted360 fails any read of the whole catalog and records the targeted ones.
type targeted360 struct {
	*sqlite.Sqlite
	t    *testing.T
	read *[][]int32
}

func (s targeted360) FeedbackCatalog(context.Context) ([]db.FeedbackTrack, error) {
	s.t.Error("the whole history was read")
	return nil, nil
}

func (s targeted360) FeedbackTracks(ctx context.Context, ids []int32) ([]db.FeedbackTrack, error) {
	*s.read = append(*s.read, ids)
	return s.Sqlite.FeedbackTracks(ctx, ids)
}

// TestFeedbackTracks360 requires the targeted read to equal the full one, including
// every MSID variant of an occurrence and the profile boundary.
func TestFeedbackTracks360(t *testing.T) {
	s := pageStore(t)
	require.NoError(t, s.Exec(`UPDATE tracks SET duration=200 WHERE id=1`))
	testfixtures.OccurrenceListen(t, s, db.SaveListenOpts{ProfileID: 1, TrackID: 1, Time: time.Now().Add(-time.Minute)})
	ctx := db.WithProfile(t.Context(), 1)
	full, err := feedbackview.FeedbackCatalog(ctx, s)
	require.NoError(t, err)

	// Occurrence 3 was heard only by beta.
	for _, ids := range [][]int32{{1}, {2}, {1, 2}, {3}, {1, 3}} {
		want := []db.FeedbackTrack{}
		for _, track := range full {
			if slices.Contains(ids, track.OccurrenceID) {
				want = append(want, track)
			}
		}
		got, err := feedbackview.FeedbackTracks(ctx, s, ids)
		require.NoError(t, err)
		require.Equal(t, want, got, ids)
	}
	variants, err := feedbackview.FeedbackTracks(ctx, s, []int32{1})
	require.NoError(t, err)
	require.Len(t, variants, 2)
	require.NotEqual(t, variants[0].RecordingMSID, variants[1].RecordingMSID)
	none, err := s.FeedbackTracks(ctx, nil)
	require.NoError(t, err)
	require.Empty(t, none)
}

// TestFavoriteCost360 renders hearts and saves them without reading the history,
// keeping an MSID preference after the recording gains an MBID.
func TestFavoriteCost360(t *testing.T) {
	s := pageStore(t)
	ctx := db.WithProfile(t.Context(), 1)
	_, err := s.SaveUser(t.Context(), db.SaveUserOpts{Username: "cost-admin", Password: "fictional-password", Role: models.UserRoleAdmin})
	require.NoError(t, err)
	session, err := admin.Login(t.Context(), s, "cost-admin", "fictional-password", false)
	require.NoError(t, err)
	memkv.Store.Update("now-playing:1", func(any, bool) (any, time.Time) {
		return listening.NowPlayingEntry{TrackID: 1, StartedAt: time.Now()}, time.Now().Add(time.Minute)
	})
	t.Cleanup(func() { memkv.Store.Delete("now-playing:1") })
	var read [][]int32
	h, err := NewHandler(targeted360{s, t, &read}, Options{Sessions: s})
	require.NoError(t, err)
	paths := []string{"/alpha?period=all_time&tz=UTC", "/alpha/listens?period=all_time&tz=UTC", "/alpha/chart/top/tracks?period=all_time&tz=UTC", "/alpha/track/1", "/alpha?partial=playing"}
	hearts := func(path string) int {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("X-TuneTrail-Partial", "1")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		require.Equal(t, 200, w.Code, w.Body.String())
		return strings.Count(w.Body.String(), `class="favorite-marker"`)
	}

	// Without a loved recording nothing is resolved, even with a stored dislike.
	require.NoError(t, s.SetRecordingFeedback(ctx, db.RecordingFeedback{RecordingMBID: "00000000-0000-4000-8000-000000000001", Score: -1, Created: 1}, false))
	for _, path := range append(paths, "/alpha/favorites") {
		require.Zero(t, hearts(path), path)
	}
	require.Empty(t, read)

	heard, err := feedbackview.FeedbackTracks(ctx, s, []int32{1})
	require.NoError(t, err)
	require.NoError(t, s.SetRecordingFeedback(ctx, db.RecordingFeedback{RecordingMSID: heard[0].RecordingMSID, Score: 1, Created: 2}, false))
	for _, enriched := range []bool{false, true} {
		if enriched {
			require.NoError(t, s.Exec(`UPDATE recordings SET musicbrainz_id='00000000-0000-4000-8000-000000000002' WHERE id=(SELECT recording_id FROM occurrences WHERE id=1)`))
		}
		for _, path := range paths {
			require.Positive(t, hearts(path), "%s enriched=%v", path, enriched)
		}
	}
	require.NotEmpty(t, read)

	// Unloving resolves the posted occurrence alone and still removes the older MSID key.
	read = nil
	r := httptest.NewRequest(http.MethodPost, "http://koito.test/alpha/favorite/1", strings.NewReader(url.Values{"score": {"0"}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", "http://koito.test")
	r.AddCookie(&http.Cookie{Name: "tunetrail_session", Value: session.ID.String()})
	w := httptest.NewRecorder()
	h.FavoriteAction(w, r)
	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
	require.Equal(t, [][]int32{{1}}, read)
	saved, err := s.RecordingFeedback(ctx)
	require.NoError(t, err)
	require.Len(t, saved, 1)
	require.Equal(t, -1, saved[0].Score)
}
