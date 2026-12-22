package middleware

import (
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/listenbrainz"
)

// ListenBrainzProtocol supplies crossdomain headers even on errors and non-browser requests.
func ListenBrainzProtocol(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		methods := "GET, HEAD, OPTIONS"
		if strings.HasSuffix(r.URL.Path, "/submit-listens") || strings.HasSuffix(r.URL.Path, "/delete-listen") || strings.HasSuffix(r.URL.Path, "/playing-now/delete") || strings.HasSuffix(r.URL.Path, "/feedback/recording-feedback") {
			methods = "POST, OPTIONS"
		}
		if strings.HasSuffix(r.URL.Path, "/get-feedback-for-recordings") {
			methods = "GET, HEAD, POST, OPTIONS"
		}
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", methods)
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
		w.Header().Set("Access-Control-Max-Age", "21600")
		next.ServeHTTP(w, r)
	})
}

// ListenBrainzRateLimit implements brainzutils v3.0.0 fixed windows without durable state.
// Counters belong to one server process; only the current window is retained.
func ListenBrainzRateLimit(limit int, window time.Duration) func(http.Handler) http.Handler {
	return listenBrainzRateLimit(limit, window, time.Now)
}

// listenBrainzRateLimit accepts a clock so rollover and parallel admission can be tested without sleeps.
func listenBrainzRateLimit(limit int, window time.Duration, now func() time.Time) func(http.Handler) http.Handler {
	return listenBrainzBudget(limit, window, now, true)
}

// StatsRateHeaders reports an advisory budget without throttling existing dashboard clients.
func StatsRateHeaders(limit int, window time.Duration) func(http.Handler) http.Handler {
	return listenBrainzBudget(limit, window, time.Now, false)
}

// listenBrainzBudget shares header calculation while keeping advisory counters isolated.
func listenBrainzBudget(limit int, window time.Duration, now func() time.Time, enforce bool) func(http.Handler) http.Handler {
	var mu sync.Mutex
	var reset int64
	counts := make(map[string]int)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// crossdomain answers preflight outside the upstream ratelimit decorator.
			if r.Method == http.MethodOptions {
				next.ServeHTTP(w, r)
				return
			}
			host, _, err := net.SplitHostPort(r.RemoteAddr)
			if err != nil {
				host = r.RemoteAddr
			}
			// Sample the clock under the lock so a delayed request cannot reset a newer bucket.
			mu.Lock()
			current := now().Unix()
			seconds := int64(window / time.Second)
			boundary := current/seconds*seconds + seconds
			if boundary != reset {
				reset = boundary
				clear(counts)
			}
			counts[host]++
			used := counts[host]
			mu.Unlock()
			w.Header().Set("X-RateLimit-Limit", strconv.Itoa(limit))
			w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(max(limit-used, 0)))
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(boundary, 10))
			w.Header().Set("X-RateLimit-Reset-In", strconv.FormatInt(boundary-current, 10))
			w.Header().Set("Access-Control-Expose-Headers", "X-RateLimit-Remaining,X-RateLimit-Limit,X-RateLimit-Reset,X-RateLimit-Reset-In")
			if enforce && used > limit {
				listenbrainz.WriteError(w, "You have exceeded your rate limit. See the X-RateLimit-* response headers for more information on your current rate limit.", 429)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// ListenBrainzIngestion preserves upstream authorization errors without changing legacy web auth.
func ListenBrainzIngestion(store db.ProfileStore) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			header := r.Header.Get("Authorization")
			if header == "" {
				listenbrainz.WriteError(w, "You need to provide an Authorization header.", 401)
				return
			}
			parts := strings.Split(header, " ")
			if len(parts) < 2 {
				listenbrainz.WriteError(w, "Provided Authorization header is invalid.", 401)
				return
			}
			p, err := store.GetProfileByAPIKey(r.Context(), parts[1])
			if err != nil {
				if errors.Is(err, db.ErrNotFound) {
					listenbrainz.WriteError(w, "Invalid authorization token.", 401)
				} else {
					listenbrainz.WriteError(w, "failed to validate API key", 500)
				}
				return
			}
			next.ServeHTTP(w, r.WithContext(withProfile(r.Context(), p)))
		})
	}
}
