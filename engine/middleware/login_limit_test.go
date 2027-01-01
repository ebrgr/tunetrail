package middleware

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

// login115 returns a limiter that counts accepted attempts and a function that makes one attempt.
// Call it inside the synctest bubble: the limiter reads the clock when it is created.
func login115() (attempt func(address string) *httptest.ResponseRecorder, accepted *int) {
	accepted = new(int)
	h := LoginLimit(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTooManyRequests) })(
		http.HandlerFunc(func(http.ResponseWriter, *http.Request) { *accepted++ }))
	return func(address string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/admin/login", nil)
		r.RemoteAddr = address
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}, accepted
}

// TestLoginLimitPerClient115: a blocked client does not stop another one, does not spend the total, and
// gets its attempts back with time.
func TestLoginLimitPerClient115(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		attempt, accepted := login115()
		for i := range 500 {
			code := attempt("203.0.113.5:99").Code
			if i < LoginAttemptsPerClient {
				require.Equal(t, 200, code)
			} else {
				require.Equal(t, 429, code)
			}
		}
		require.Equal(t, LoginAttemptsPerClient, *accepted)
		require.Equal(t, "60", attempt("203.0.113.5:99").Header().Get("Retry-After"))
		other := attempt("203.0.113.6:99")
		require.Equal(t, 200, other.Code, "500 attempts of one client left the others their budget")
		require.Equal(t, "10", other.Header().Get("X-RateLimit-Limit"))

		time.Sleep(2 * time.Minute)
		require.Equal(t, 200, attempt("203.0.113.5:99").Code)
	})
}

// TestLoginLimitTotal115: many clients together reach the total, which also ends with time.
func TestLoginLimitTotal115(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		attempt, accepted := login115()
		for i := range 5000 {
			attempt(fmt.Sprintf("10.1.%d.%d:99", i/250, i%250))
		}
		require.Equal(t, LoginAttemptsTotal, *accepted)
		for range LoginAttemptsPerClient {
			refused := attempt("203.0.113.5:99")
			require.Equal(t, 429, refused.Code)
			require.Equal(t, "60", refused.Header().Get("Retry-After"))
		}

		// Half of the last minute still counts now. The client gets its whole limit only because nothing
		// was remembered about it while the total was spent, which also keeps the memory bounded.
		time.Sleep(90 * time.Second)
		for range LoginAttemptsPerClient {
			require.Equal(t, 200, attempt("203.0.113.5:99").Code)
		}
		require.Equal(t, 429, attempt("203.0.113.5:99").Code)
	})
}

// TestLoginLimitIPv6Network115: the addresses of one /64 share a limit and another /64 has its own.
func TestLoginLimitIPv6Network115(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		attempt, accepted := login115()
		for i := range 50 {
			attempt(fmt.Sprintf("[2001:db8:0:1::%x]:99", i+1))
		}
		require.Equal(t, LoginAttemptsPerClient, *accepted)
		require.Equal(t, 200, attempt("[2001:db8:0:2::1]:99").Code)
	})
}
