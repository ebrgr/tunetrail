package middleware

import (
	"math"
	"net/http"
	"time"

	"github.com/ebrgr/tunetrail/internal/httpx"
	"github.com/go-chi/httprate"
)

// Sign-in attempts accepted per minute. The total protects the processor, because each attempt
// calculates a password hash (#115).
const (
	LoginAttemptsPerClient = 10
	LoginAttemptsTotal     = 100
)

// LoginLimit limits sign-in attempts by client and then for the whole server. An attempt refused by the
// client's own limit does not count towards the total.
func LoginLimit(refused http.HandlerFunc) func(http.Handler) http.Handler {
	const everyone = "*"
	perClient := httprate.NewRateLimiter(LoginAttemptsPerClient, time.Minute, httprate.WithLimitHandler(refused))
	// Only the limit per client is described in the response headers.
	total := httprate.NewRateLimiter(LoginAttemptsTotal, time.Minute, httprate.WithLimitHandler(refused),
		httprate.WithResponseHeaders(httprate.ResponseHeaders{RetryAfter: "Retry-After"}))
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// With the total already spent, refuse before remembering another address: this keeps the
			// memory of the limit per client bounded, however many addresses arrive.
			if _, rate, err := total.Status(everyone); err == nil && math.Round(rate) >= LoginAttemptsTotal {
				w.Header().Set("Retry-After", "60")
				refused(w, r)
				return
			}
			if perClient.RespondOnLimit(w, r, httpx.ClientKey(r)) || total.RespondOnLimit(w, r, everyone) {
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
