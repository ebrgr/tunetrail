package handlers

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/stretchr/testify/require"
)

type unavailableStats339 struct{ statsStore }

// GetFirstListenUnix fails before other reads to exercise the statistics error transport.
func (unavailableStats339) GetFirstListenUnix(context.Context) (int64, error) {
	return 0, errors.New("fictional private storage failure")
}

// TestDashboardStatsFailure preserves the legacy 500 while safely adding the code field.
func TestDashboardStatsFailure(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, cfg.Load(func(key string) string {
		if key == cfg.CONFIG_DIR_ENV {
			return dir
		}
		return ""
	}, "test"))
	w := httptest.NewRecorder()
	DashboardStatsHandler(unavailableStats339{}, nil).ServeHTTP(w, httptest.NewRequest("GET", "/stats?period=all_time", nil))
	require.Equal(t, 500, w.Code)
	require.JSONEq(t, `{"code":500,"error":"failed to get statistics"}`, w.Body.String())
}
