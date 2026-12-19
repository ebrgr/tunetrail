package middleware

import (
	"errors"
	"net/http"

	"github.com/ebrgr/tunetrail/internal/adminweb"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/listenbrainz"
	"github.com/ebrgr/tunetrail/internal/models"
)

// DashboardStatsRead preserves decision-025 resolution using only profile and user stores.
// Public slug-based LB reads ignore invalid credentials; this key-based extension must not.
func DashboardStatsRead(store profileReadStore) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "private, no-store")
			w.Header().Add("Vary", "Authorization")
			var p *models.ListeningProfile
			if _, present := r.Header["Authorization"]; present {
				var err error
				p, err = ResolveAPIKey(r, store)
				if err != nil {
					if errors.Is(err, db.ErrNotFound) {
						listenbrainz.WriteError(w, "invalid API key", 401)
					} else {
						listenbrainz.WriteError(w, "failed to validate API key", 500)
					}
					return
				}
			} else {
				// The anonymous/session path still requires exactly one configured profile.
				w.Header().Add("Vary", "Cookie")
				profiles, err := store.ListListeningProfiles(r.Context())
				if err != nil {
					listenbrainz.WriteError(w, "failed to resolve profile", 500)
					return
				}
				if len(profiles) != 1 {
					listenbrainz.WriteError(w, "select an explicit profile", 409)
					return
				}
				p = &profiles[0]
				if !adminweb.CanReadListening(r, store, p) {
					listenbrainz.WriteError(w, "not found", 404)
					return
				}
			}
			next.ServeHTTP(w, r.WithContext(withProfile(r.Context(), p)))
		})
	}
}
