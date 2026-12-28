package webui

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	feedbackview "github.com/ebrgr/tunetrail/internal/feedback"
	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/ebrgr/tunetrail/internal/testfixtures"
	"github.com/stretchr/testify/require"
)

// previousFavorites67 is the page before #67: it matched every preference with the
// whole catalog and only then cut the page.
func previousFavorites67(h *Pages, w http.ResponseWriter, r *http.Request, p LivePage) error {
	store := h.store.(db.FeedbackStore)
	feedback, err := store.RecordingFeedback(r.Context())
	if err != nil {
		return err
	}
	catalog, err := feedbackview.FeedbackCatalog(r.Context(), store)
	if err != nil {
		return err
	}
	page := 1
	if raw := r.URL.Query().Get("page"); raw != "" {
		page, err = strconv.Atoi(raw)
		if err != nil || page < 1 {
			h.fail(w, r, p, 400)
			return nil
		}
	}
	items := []Item{}
	for _, f := range feedback {
		if f.Score != 1 {
			continue
		}
		identity := f.RecordingMBID
		if identity == "" {
			identity = f.RecordingMSID
		}
		item := Item{Title: identity, Favorite: true, Unheard: true}
		if f.RecordingMBID != "" {
			item.URL = "https://musicbrainz.org/recording/" + f.RecordingMBID
		}
		for _, t := range catalog {
			if f.RecordingMBID != "" && f.RecordingMBID == t.RecordingMBID || f.RecordingMSID != "" && f.RecordingMSID == t.RecordingMSID {
				item.Title, _ = t.Metadata["track_name"].(string)
				artist, _ := t.Metadata["artist_name"].(string)
				item.ID = t.OccurrenceID
				item.URL = mediaURL(p.Profile.Slug, "track", t.OccurrenceID)
				item.Artists = []Link{{Label: artist}}
				item.Unheard = false
				break
			}
		}
		items = append(items, item)
	}
	p.Section, p.Title = "favorites", "Favorites"
	page = min(page, len(items)/25+1)
	start := min(len(items), (page-1)*25)
	end := min(len(items), start+25)
	p.Items = items[start:end]
	p.Pager = Pager{Current: page, Count: int64(len(items))}
	if page > 1 {
		p.Pager.Previous = "?page=" + strconv.Itoa(page-1)
	}
	if end < len(items) {
		p.Pager.Next = "?page=" + strconv.Itoa(page+1)
	}
	h.render(w, r, p)
	return nil
}

// TestFavoritesParity67 compares whole documents with the previous implementation, for
// every page around the sizes where the pager changes.
func TestFavoritesParity67(t *testing.T) {
	for seed := range uint64(2) {
		s := pageStore(t)
		entries := testfixtures.FeedbackHistory(t, s, seed)
		h, err := NewHandler(s, Options{Now: func() time.Time { return time.Unix(1_800_000_000, 0) }})
		require.NoError(t, err)
		ctx := db.WithProfile(t.Context(), 1)
		serve := func(query string, previous bool) *httptest.ResponseRecorder {
			t.Helper()
			w := httptest.NewRecorder()
			r := httptest.NewRequest("GET", "http://koito.test/alpha/favorites"+query, nil).WithContext(ctx)
			p := LivePage{Page: Page{Locale: i18n.ViewOf(w), Live: true, SwitchLinks: map[string]string{}, Profile: &Profile{ID: 1, Slug: "alpha", Name: "Alpha"}}, Section: "favorites", CurrentURL: "/alpha/favorites", Status: 200, Errors: map[string]bool{}}
			if previous {
				require.NoError(t, previousFavorites67(h, w, r, p))
			} else {
				h.serveFavorites(w, r, p)
			}
			return w
		}
		loved, heard, unheard := 0, 0, 0
		compare := func() {
			t.Helper()
			for _, query := range []string{"", "?page=1", "?page=2", "?page=3", "?page=" + strconv.Itoa(loved/25+1), "?page=" + strconv.Itoa(loved/25+2), "?page=9223372036854775807", "?page=0", "?page=-1", "?page=x"} {
				want, got := serve(query, true), serve(query, false)
				require.Equal(t, want.Code, got.Code, "%d loved %s", loved, query)
				require.Equal(t, want.Body.String(), got.Body.String(), "%d loved %s", loved, query)
			}
		}
		compare()
		catalog, err := feedbackview.FeedbackCatalog(ctx, s)
		require.NoError(t, err)
		for i, f := range entries {
			require.NoError(t, s.SetRecordingFeedback(ctx, f, false))
			if f.Score == 1 {
				loved++
				known := false
				for _, track := range catalog {
					known = known || feedbackview.Matches(f, track)
				}
				if known {
					heard++
				} else {
					unheard++
				}
			}
			if f.Score == 1 && (loved == 1 || loved == 25 || loved == 26 || loved == 50) || i == len(entries)-1 {
				compare()
			}
		}
		require.Greater(t, loved, 60)
		require.Positive(t, heard)
		require.Positive(t, unheard)
	}
}

// lookups67 fails reads of the whole catalog and records the identifiers looked up.
type lookups67 struct {
	*sqlite.Sqlite
	t       *testing.T
	fail    bool
	entries *[]int
}

func (s lookups67) FeedbackCatalog(context.Context) ([]db.FeedbackTrack, error) {
	s.t.Error("the whole history was read")
	return nil, nil
}

func (s lookups67) FeedbackRecordingTracks(ctx context.Context, mbids, msids []string, metadata bool, derive func(map[string]any) (string, error)) ([]db.FeedbackTrack, error) {
	*s.entries = append(*s.entries, len(mbids)+len(msids))
	if s.fail {
		return nil, errors.New("fixture lookup unavailable")
	}
	return s.Sqlite.FeedbackRecordingTracks(ctx, mbids, msids, metadata, derive)
}

// TestFavoritesLookup67 asks only for the entries of the page and reports a failed lookup.
func TestFavoritesLookup67(t *testing.T) {
	s := pageStore(t)
	loved := 0
	for _, f := range testfixtures.FeedbackHistory(t, s, 9) {
		if f.Score == -1 || loved < 30 {
			require.NoError(t, s.SetRecordingFeedback(db.WithProfile(t.Context(), 1), f, false))
		}
		if f.Score == 1 {
			loved++
		}
	}
	for _, test := range []struct {
		path string
		fail bool
		code int
		want []int
	}{
		{"/alpha/favorites", false, 200, []int{25}},
		{"/alpha/favorites?page=2", false, 200, []int{5}},
		{"/alpha/favorites?page=x", false, 400, nil},
		{"/beta/favorites", false, 200, nil},
		{"/alpha/favorites", true, 500, []int{25}},
	} {
		var asked []int
		h, err := NewHandler(lookups67{s, t, test.fail, &asked}, Options{})
		require.NoError(t, err)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "http://koito.test"+test.path, nil))
		require.Equal(t, test.code, w.Code, test.path)
		require.Equal(t, test.want, asked, test.path)
	}
}
