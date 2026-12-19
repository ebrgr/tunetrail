package engine_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
)

// TestRunningServerFeedsLogBuffer checks that the server started by TestMain copies its request
// lines into the memory buffer as JSON and filters by the zerolog global level (ISSUE-294). It
// never touches the global logger, which the running server is reading.
func TestRunningServerFeedsLogBuffer(t *testing.T) {
	require.Equal(t, zerolog.Level(cfg.LogLevel()), zerolog.GlobalLevel())
	resp, err := http.Get(fmt.Sprintf("http://%s/apis/tunetrail/v1/health", cfg.ListenAddr()))
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	requestID := resp.Header.Get("X-Request-ID")
	require.NotEmpty(t, requestID)
	// The access line is written by a deferred call that may run after the response arrives.
	require.Eventually(t, func() bool {
		for _, entry := range logger.Recent().Snapshot() {
			var line map[string]any
			if json.Unmarshal(entry.Line, &line) == nil && line["request_id"] == requestID && line["type"] == "access" {
				return true
			}
		}
		return false
	}, 5*time.Second, 10*time.Millisecond)
}
