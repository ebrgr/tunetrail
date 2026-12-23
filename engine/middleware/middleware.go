package middleware

import (
	"context"
	"crypto/rand"
	"fmt"
	"math/big"
	"net/http"
	"runtime/debug"
	"strings"
	"time"

	"github.com/go-chi/chi/v5/middleware"
	"github.com/rs/zerolog"

	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/utils"
)

const requestIDKey MiddlwareContextKey = "requestID"

const base62Chars = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

func GenerateRequestID() string {
	const length = 8 // ~0.23% chance of collision in 1M requests
	id := make([]byte, length)
	for i := 0; i < length; i++ {
		n, _ := rand.Int(rand.Reader, big.NewInt(int64(len(base62Chars))))
		id[i] = base62Chars[n.Int64()]
	}
	return string(id)
}

func WithRequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqID := GenerateRequestID()
		ctx := context.WithValue(r.Context(), requestIDKey, reqID)

		w.Header().Set("X-Request-ID", reqID)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// GetRequestID extracts the request ID from context
func GetRequestID(ctx context.Context) string {
	if val, ok := ctx.Value(requestIDKey).(string); ok {
		return val
	}
	return ""
}

// Logger logs requests and injects a request-scoped logger with a request ID into the context.
func Logger(baseLogger *zerolog.Logger) func(next http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		fn := func(w http.ResponseWriter, r *http.Request) {
			reqID := GetRequestID(r.Context())

			loggerCtx := baseLogger.With().Str("request_id", reqID)

			// Query keys and values are untrusted and may contain credentials or nested URLs.

			l := loggerCtx.Logger()

			// Inject logger into context
			r = logger.Inject(r, &l)
			ctx, trace := logger.WithRequestSQL(r.Context(), &l)
			if trace != nil {
				r = r.WithContext(ctx)
			}

			ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
			t1 := time.Now()
			defer func() {
				t2 := time.Now()
				trace.Log(&l)
				if rec := recover(); rec != nil {
					// The common-fields hook derives type=error from the level.
					l.Error().
						Timestamp().
						Interface("recover_info", rec).
						Bytes("debug_stack", debug.Stack()).
						Msg("log system error")
					utils.WriteError(ww, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
					return
				}

				pathS := strings.Split(r.URL.Path, "/")
				msg := fmt.Sprintf("Received %s %s - Responded with %d in %.2fms",
					r.Method, r.URL.Path, ww.Status(), float64(t2.Sub(t1).Nanoseconds())/1_000_000.0)

				// TypeCtx marks these events as access lines for the common-fields hook.
				if len(pathS) > 1 && pathS[1] == "apis" {
					l.Info().Ctx(logger.TypeCtx("access")).Timestamp().Msg(msg)
				} else {
					l.Debug().Ctx(logger.TypeCtx("access")).Timestamp().Msg(msg)
				}
			}()

			next.ServeHTTP(ww, r)
		}
		return http.HandlerFunc(fn)
	}
}
