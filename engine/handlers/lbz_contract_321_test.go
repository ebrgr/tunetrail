package handlers

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/stretchr/testify/require"
)

type unavailableLB321 struct{}

// ListenBrainzListenCount injects a storage failure without exposing its internal detail to clients.
func (unavailableLB321) ListenBrainzListenCount(context.Context) (int64, error) {
	return 0, errors.New("fictional secret storage detail")
}

// ListenBrainzStatistics supplies the same failure at the ranking boundary.
func (unavailableLB321) ListenBrainzStatistics(context.Context, string, db.Timeframe, int, int64) (*db.ListenBrainzStatistics, error) {
	return nil, errors.New("fictional secret storage detail")
}

type unavailableLB350 struct{}

// ListenBrainzDailyActivity injects a storage failure without exposing its internal detail to clients.
func (unavailableLB350) ListenBrainzDailyActivity(context.Context, db.Timeframe) (*db.ListenBrainzStatistics, error) {
	return nil, errors.New("fictional secret storage detail")
}

// ListenBrainzGenreActivity supplies the same failure at the genre boundary.
func (unavailableLB350) ListenBrainzGenreActivity(context.Context, db.Timeframe) (*db.ListenBrainzStatistics, error) {
	return nil, errors.New("fictional secret storage detail")
}

// TestListenBrainz321Unavailable fixes the 503 error envelope without leaking underlying storage errors.
func TestListenBrainz321Unavailable(t *testing.T) {
	for _, handler := range []struct {
		name string
		call func(*httptest.ResponseRecorder)
	}{
		{"listen-count", func(w *httptest.ResponseRecorder) {
			LbzListenCountHandler(unavailableLB321{}).ServeHTTP(w, httptest.NewRequest("GET", "/user/casa/listen-count", nil))
		}},
		{"artists", func(w *httptest.ResponseRecorder) {
			LbzStatsHandler(unavailableLB321{}, "artists").ServeHTTP(w, httptest.NewRequest("GET", "/stats/user/casa/artists", nil))
		}},
		{"releases", func(w *httptest.ResponseRecorder) {
			LbzStatsHandler(unavailableLB321{}, "releases").ServeHTTP(w, httptest.NewRequest("GET", "/stats/user/casa/releases", nil))
		}},
		{"listening-activity", func(w *httptest.ResponseRecorder) {
			LbzActivityHandler(unavailableLB321{}).ServeHTTP(w, httptest.NewRequest("GET", "/stats/user/casa/listening-activity", nil))
		}},
		{"recordings", func(w *httptest.ResponseRecorder) {
			LbzStatsHandler(unavailableLB321{}, "recordings").ServeHTTP(w, httptest.NewRequest("GET", "/stats/user/casa/recordings", nil))
		}},
		{"daily-activity", func(w *httptest.ResponseRecorder) {
			LbzDailyActivityHandler(unavailableLB350{}).ServeHTTP(w, httptest.NewRequest("GET", "/stats/user/casa/daily-activity", nil))
		}},
		{"genre-activity", func(w *httptest.ResponseRecorder) {
			LbzGenreActivityHandler(unavailableLB350{}).ServeHTTP(w, httptest.NewRequest("GET", "/stats/user/casa/genre-activity", nil))
		}},
	} {
		t.Run(handler.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			handler.call(w)
			require.Equal(t, 503, w.Code)
			require.Contains(t, w.Body.String(), `"code":503`)
			require.NotContains(t, w.Body.String(), "secret storage detail")
			require.Equal(t, "application/json", w.Header().Get("Content-Type"))
		})
	}
}
