package handlers

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/stretchr/testify/require"
)

type unavailableEvolution352 struct{}

// ListenBrainzArtistEvolution injects a storage failure at the series boundary.
func (unavailableEvolution352) ListenBrainzArtistEvolution(context.Context, db.Timeframe, string) (*db.ListenBrainzStatistics, error) {
	return nil, errors.New("private storage details")
}

type emptyEvolution352 struct{}

func (emptyEvolution352) ListenBrainzArtistEvolution(context.Context, db.Timeframe, string) (*db.ListenBrainzStatistics, error) {
	return &db.ListenBrainzStatistics{Items: []map[string]any{}}, nil
}

// TestLBZ352EvolutionUnit fixes the range-to-unit mapping from stats_api.py.
func TestLBZ352EvolutionUnit(t *testing.T) {
	for _, tc := range []struct{ value, unit string }{
		{"all_time", "year"}, {"week", "weekday"}, {"this_week", "weekday"},
		{"month", "monthday"}, {"this_month", "monthday"},
		{"year", "month"}, {"this_year", "month"}, {"half_yearly", "month"}, {"quarter", "month"},
	} {
		require.Equal(t, tc.unit, lbzEvolutionUnit(tc.value), tc.value)
	}
}

// TestLBZ352EvolutionLabel converts SQLite buckets into upstream display tokens.
func TestLBZ352EvolutionLabel(t *testing.T) {
	for _, tc := range []struct{ unit, bucket, label string }{
		{"weekday", "0", "Sunday"}, {"weekday", "6", "Saturday"},
		{"monthday", "01", "1"}, {"monthday", "31", "31"},
		{"month", "01", "January"}, {"month", "12", "December"},
		{"year", "2023", "2023"},
		{"weekday", "7", "7"}, {"month", "13", "13"},
	} {
		require.Equal(t, tc.label, lbzEvolutionLabel(tc.unit, tc.bucket), tc)
	}
}

// TestLBZ352EvolutionFailure keeps storage details out of the error envelope.
func TestLBZ352EvolutionFailure(t *testing.T) {
	w := httptest.NewRecorder()
	LbzArtistEvolutionHandler(unavailableEvolution352{})(w, httptest.NewRequest("GET", "/stats/user/casa/artist-evolution-activity", nil))
	require.Equal(t, 503, w.Code)
	require.JSONEq(t, `{"code":503,"error":"failed to read statistics"}`, w.Body.String())
	require.NotContains(t, w.Body.String(), "private storage details")
}

// TestLBZ352EvolutionEmpty matches the upstream 204 when nothing was computed.
func TestLBZ352EvolutionEmpty(t *testing.T) {
	w := httptest.NewRecorder()
	LbzArtistEvolutionHandler(emptyEvolution352{})(w, httptest.NewRequest("GET", "/stats/user/casa/artist-evolution-activity", nil))
	require.Equal(t, 204, w.Code)
	require.Empty(t, w.Body.String())
}

// TestLBZ352EvolutionInvalidRange rejects ranges outside the upstream set.
func TestLBZ352EvolutionInvalidRange(t *testing.T) {
	w := httptest.NewRecorder()
	LbzArtistEvolutionHandler(emptyEvolution352{})(w, httptest.NewRequest("GET", "/stats/user/casa/artist-evolution-activity?range=decade", nil))
	require.Equal(t, 400, w.Code)
	require.JSONEq(t, `{"code":400,"error":"Invalid range: decade"}`, w.Body.String())
}
