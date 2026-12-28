package engine

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/ebrgr/tunetrail/engine/handlers"
	"github.com/ebrgr/tunetrail/engine/middleware"
	"github.com/ebrgr/tunetrail/internal/db"
	feedbackview "github.com/ebrgr/tunetrail/internal/feedback"
	"github.com/ebrgr/tunetrail/internal/testfixtures"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// previousFeedback67 is get-feedback with metadata before #67: every entry of the page is
// matched with the whole catalog.
func previousFeedback67(t *testing.T, saved []db.RecordingFeedback, catalog []db.FeedbackTrack, user string, score, count, offset int) string {
	t.Helper()
	filtered := []db.RecordingFeedback{}
	for _, f := range saved {
		if score == 0 || score == f.Score {
			filtered = append(filtered, f)
		}
	}
	items := []map[string]any{}
	start := min(len(filtered), offset)
	for _, f := range filtered[start:min(len(filtered), start+count)] {
		item := map[string]any{"recording_mbid": nil, "recording_msid": nil, "score": f.Score, "created": f.Created, "user_id": user}
		if f.RecordingMBID != "" {
			item["recording_mbid"] = f.RecordingMBID
		}
		if f.RecordingMSID != "" {
			item["recording_msid"] = f.RecordingMSID
		}
		for _, track := range catalog {
			if f.RecordingMBID != "" && track.RecordingMBID == f.RecordingMBID || f.RecordingMSID != "" && track.RecordingMSID == f.RecordingMSID {
				item["track_metadata"] = track.Metadata
				break
			}
		}
		items = append(items, item)
	}
	return json62(t, map[string]any{"feedback": items, "count": len(items), "total_count": len(filtered), "offset": offset})
}

// TestFeedbackParity67 compares get-feedback and the MSID-only submit with the full catalog.
func TestFeedbackParity67(t *testing.T) {
	const path = "/apis/listenbrainz/1/feedback/user/%s/get-feedback?metadata=true&score=%d&count=%d&offset=%d"
	for seed := range uint64(2) {
		a := newProfileTestApp(t)
		entries := testfixtures.FeedbackHistory(t, a.store, seed)
		slugs := map[int32]string{2: "second"}
		first, err := a.store.GetListeningProfileByID(t.Context(), 1)
		require.NoError(t, err)
		slugs[1] = first.Slug
		catalogs := map[int32][]db.FeedbackTrack{}
		for profile := range slugs {
			ctx := db.WithProfile(t.Context(), profile)
			catalogs[profile], err = feedbackview.FeedbackCatalog(ctx, a.store)
			require.NoError(t, err)
			// The same preferences in both profiles, so an answer from the other history would differ.
			for i, f := range entries {
				if i%3 != 0 || profile == 1 {
					require.NoError(t, a.store.SetRecordingFeedback(ctx, f, false))
				}
			}
		}
		for profile, slug := range slugs {
			saved, err := a.store.RecordingFeedback(db.WithProfile(t.Context(), profile))
			require.NoError(t, err)
			for _, score := range []int{0, 1, -1} {
				for _, page := range [][2]int{{25, 0}, {25, 25}, {7, 3}, {1000, 0}, {25, len(saved) - 4}, {25, len(saved) + 10}, {0, 0}} {
					url := fmt.Sprintf(path, slug, score, page[0], page[1])
					got := a.request("GET", url, "", "", false)
					require.Equal(t, 200, got.Code, got.Body.String())
					require.JSONEq(t, previousFeedback67(t, saved, catalogs[profile], slug, score, page[0], page[1]), got.Body.String(), url)
				}
			}
		}

		// Each MSID is stored as the first MBID it names in this profile's catalog, or as itself.
		resolved, kept := 0, 0
		for profile, key := range map[int32]string{1: "first-key", 2: "second-key"} {
			ctx := db.WithProfile(t.Context(), profile)
			require.NoError(t, a.store.Exec(`DELETE FROM recording_feedback`))
			for i, f := range entries {
				if f.RecordingMSID == "" || i%2 == 0 {
					continue
				}
				want := db.RecordingFeedback{RecordingMSID: f.RecordingMSID, Score: f.Score}
				for _, track := range catalogs[profile] {
					if track.RecordingMSID == f.RecordingMSID && track.RecordingMBID != "" {
						want.RecordingMBID, want.RecordingMSID = track.RecordingMBID, ""
						break
					}
				}
				if want.RecordingMBID != "" {
					resolved++
				} else {
					kept++
				}
				for _, score := range []int{f.Score, 0} { // the removal resolves the same way
					got := a.request("POST", "/apis/listenbrainz/1/feedback/recording-feedback", fmt.Sprintf(`{"recording_msid":%q,"score":%d}`, f.RecordingMSID, score), key, false)
					require.Equal(t, 200, got.Code, got.Body.String())
					require.JSONEq(t, `{"status":"ok"}`, got.Body.String())
					saved, err := a.store.RecordingFeedback(ctx)
					require.NoError(t, err)
					if score == 0 {
						require.Empty(t, saved)
						continue
					}
					require.Len(t, saved, 1)
					saved[0].Created = 0
					require.Equal(t, want, saved[0])
				}
			}
		}
		require.Positive(t, resolved)
		require.Positive(t, kept)
	}
}

// failedLookup67 fails every history read of the feedback routes.
type failedLookup67 struct{ db.RecordingFeedbackReader }

func (failedLookup67) FeedbackCatalog(context.Context) ([]db.FeedbackTrack, error) {
	return nil, errors.New("unexpected full feedback catalog read")
}

func (failedLookup67) FeedbackRecordingTracks(context.Context, []string, []string, bool, func(map[string]any) (string, error)) ([]db.FeedbackTrack, error) {
	return nil, errors.New("fixture lookup unavailable")
}

// TestFeedbackFailure67 keeps the previous answers when the lookup fails, and needs no
// lookup without metadata, for an empty page or for an MBID.
func TestFeedbackFailure67(t *testing.T) {
	a := newProfileTestApp(t)
	store, router := failedLookup67{a.store}, chi.NewRouter()
	router.With(middleware.ListenBrainzStats(a.store)).Get("/feedback/user/{user}/get-feedback", handlers.LbzFeedbackHandler(store, false))
	router.With(middleware.ListenBrainzIngestion(a.store)).Post("/feedback/recording-feedback", handlers.LbzFeedbackWriteHandler(store))
	a.router = router
	id := uuid.NewString()
	require.NoError(t, a.store.SetRecordingFeedback(db.WithProfile(t.Context(), 2), db.RecordingFeedback{RecordingMSID: id, Score: 1, Created: 1}, false))
	for _, test := range []struct {
		method, path, body string
		code               int
		message            string
	}{
		{http.MethodGet, "/feedback/user/second/get-feedback?metadata=true", "", 503, "Cannot fetch feedback metadata right now."},
		{http.MethodGet, "/feedback/user/second/get-feedback?metadata=true&offset=1", "", 200, ""},
		{http.MethodGet, "/feedback/user/second/get-feedback", "", 200, ""},
		{http.MethodPost, "/feedback/recording-feedback", fmt.Sprintf(`{"recording_msid":%q,"score":1}`, id), 503, "Cannot resolve recording feedback right now."},
		{http.MethodPost, "/feedback/recording-feedback", fmt.Sprintf(`{"recording_mbid":%q,"score":1}`, id), 200, ""},
	} {
		got := a.request(test.method, test.path, test.body, "second-key", false)
		require.Equal(t, test.code, got.Code, got.Body.String())
		if test.message != "" {
			require.JSONEq(t, fmt.Sprintf(`{"code":%d,"error":%q}`, test.code, test.message), got.Body.String())
		}
	}
}
