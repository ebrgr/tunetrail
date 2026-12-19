package middleware

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
)

// TestListenBrainzLogExcludesCredentials protects header/query secrets even on unsupported paths.
func TestListenBrainzLogExcludesCredentials(t *testing.T) {
	var output bytes.Buffer
	log := zerolog.New(&output).Level(zerolog.DebugLevel)
	r := httptest.NewRequest("GET", "http://fictional.invalid/apis/listenbrainz/1/unknown?token=query-secret", nil)
	r.Header.Set("Authorization", "Token header-secret")
	r = logger.Inject(r, &log)
	w := httptest.NewRecorder()
	ListenBrainzRequests(http.NotFoundHandler()).ServeHTTP(w, r)
	require.Contains(t, output.String(), `"path":"/apis/listenbrainz/1/unknown"`)
	require.NotContains(t, output.String(), "query-secret")
	require.NotContains(t, output.String(), "header-secret")
	require.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
}
