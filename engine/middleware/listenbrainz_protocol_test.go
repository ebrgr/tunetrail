package middleware

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestListenBrainz321RateLimit compares brainzutils v3.0.0 RateLimit and inject_x_rate_headers.
func TestListenBrainz321RateLimit(t *testing.T) {
	now := time.Unix(1700000001, 0)
	h := ListenBrainzProtocol(listenBrainzRateLimit(30, 10*time.Second, func() time.Time { return now })(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })))
	request := func(ip string, method string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/validate-token?token=not-a-limit-key", nil)
		r.RemoteAddr = ip
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	for i := 1; i <= 31; i++ {
		w := request("192.0.2.1:1234", "GET")
		want := 200
		if i == 31 {
			want = 429
		}
		require.Equal(t, want, w.Code)
		require.Equal(t, strconv.Itoa(max(30-i, 0)), w.Header().Get("X-RateLimit-Remaining"))
		require.Equal(t, "30", w.Header().Get("X-RateLimit-Limit"))
		require.Equal(t, "1700000010", w.Header().Get("X-RateLimit-Reset"))
		require.Equal(t, "9", w.Header().Get("X-RateLimit-Reset-In"))
		require.Contains(t, w.Header().Get("Access-Control-Expose-Headers"), "X-RateLimit-Remaining")
		if i == 31 {
			require.Equal(t, "application/json", w.Header().Get("Content-Type"))
			require.Contains(t, w.Body.String(), `"code":429`)
		}
	}
	require.Equal(t, 200, request("192.0.2.2:1234", "GET").Code)
	require.Equal(t, 200, request("192.0.2.1:9999", "OPTIONS").Code)
	now = now.Add(9 * time.Second)
	require.Equal(t, "29", request("192.0.2.1:9999", "GET").Header().Get("X-RateLimit-Remaining"))
}

// TestListenBrainz321ParallelLimit ensures competing requests cannot exceed the same window budget.
func TestListenBrainz321ParallelLimit(t *testing.T) {
	var passed atomic.Int64
	h := listenBrainzRateLimit(30, 10*time.Second, func() time.Time { return time.Unix(1700000001, 0) })(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { passed.Add(1) }))
	var wg sync.WaitGroup
	for range 100 {
		wg.Go(func() {
			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/validate-token", bytes.NewReader(nil)))
		})
	}
	wg.Wait()
	require.EqualValues(t, 30, passed.Load())
}
