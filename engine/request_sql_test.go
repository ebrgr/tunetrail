package engine

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/ebrgr/tunetrail/engine/middleware"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
)

// TestRequestSQL matches a real page and a JSON read to their access lines under concurrency.
func TestRequestSQL(t *testing.T) {
	app := newProfileTestApp(t)
	res := app.request("POST", "/apis/listenbrainz/1/submit-listens",
		listenBody("single", "fictional-private-track-65", 1700000000), "first-key", false)
	require.Equal(t, http.StatusOK, res.Code)
	resolveFixtureHistory(t, app)

	old := zerolog.GlobalLevel()
	t.Cleanup(func() { zerolog.SetGlobalLevel(old) })
	zerolog.SetGlobalLevel(zerolog.TraceLevel)
	var out bytes.Buffer
	log := logger.New(zerolog.SyncWriter(&out), zerolog.TraceLevel)
	app.router = middleware.WithRequestID(middleware.Logger(log)(app.router))

	paths := []string{"/default?period=all_time", "/apis/tunetrail/v1/listens?period=all_time"}
	ids := make([]string, len(paths))
	status := make([]int, len(paths))
	var requests sync.WaitGroup
	for i, path := range paths {
		requests.Go(func() {
			response := app.request("GET", path, "", "first-key", true)
			status[i], ids[i] = response.Code, response.Header().Get("X-Request-ID")
		})
	}
	requests.Wait()
	require.Equal(t, []int{http.StatusOK, http.StatusOK}, status)
	require.NotEqual(t, ids[0], ids[1])

	access := map[string]string{}
	sql := map[string]struct {
		Count      int `json:"statement_count"`
		Statements []struct {
			SQL     string `json:"sql"`
			TotalNS int64  `json:"total_ns"`
		}
	}{}
	for _, line := range bytes.Split(bytes.TrimSpace(out.Bytes()), []byte("\n")) {
		var event struct {
			ID, Kind, Message string
		}
		var fields map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(line, &fields))
		require.NoError(t, json.Unmarshal(fields["request_id"], &event.ID))
		require.NoError(t, json.Unmarshal(fields["type"], &event.Kind))
		require.NoError(t, json.Unmarshal(fields["message"], &event.Message))
		switch {
		case event.Kind == "access":
			access[event.ID] = event.Message
		case event.Message == "request_sql":
			entry := sql[event.ID]
			require.Zero(t, entry.Count)
			require.NoError(t, json.Unmarshal(line, &entry))
			sql[event.ID] = entry
		}
	}
	require.Len(t, sql, 2)
	for i, id := range ids {
		require.Contains(t, access[id], "GET "+strings.Split(paths[i], "?")[0]+" ")
		require.NotZero(t, sql[id].Count)
		require.NotEmpty(t, sql[id].Statements)
		for _, statement := range sql[id].Statements {
			require.Positive(t, statement.TotalNS)
			require.NotEmpty(t, statement.SQL)
		}
	}
	require.NotContains(t, out.String(), "fictional-private-track-65")
	require.NotContains(t, out.String(), "first-key")
	require.NotContains(t, out.String(), app.cookie)
	require.NotContains(t, out.String(), "test-password")

	// The same handler keeps serving at debug and info without an SQL event.
	for _, level := range []zerolog.Level{zerolog.DebugLevel, zerolog.InfoLevel} {
		out.Reset()
		zerolog.SetGlobalLevel(level)
		require.Equal(t, http.StatusOK, app.request("GET", paths[1], "", "first-key", true).Code)
		require.NotEmpty(t, out.String())
		require.NotContains(t, out.String(), "request_sql")
	}
}
