package middleware

import (
	"net/http"

	"github.com/ebrgr/tunetrail/internal/db"
)

// profileReadStore supplies profile resolution and session authorization for listening reads.
type profileReadStore interface {
	db.ProfileStore
	db.UserStore
}

// PlayerHistoryRead grants a player key history access using only profile and user stores.
// An explicit credential never falls back to a session or an anonymous profile.
func PlayerHistoryRead(store profileReadStore) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		player := IngestionKey(store)(next)
		ordinary := ProfileScope(store)(RequireListening(store)(next))
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "private, no-store")
			w.Header().Add("Vary", "Authorization")
			if _, present := r.Header["Authorization"]; present {
				player.ServeHTTP(w, r)
				return
			}
			ordinary.ServeHTTP(w, r)
		})
	}
}
