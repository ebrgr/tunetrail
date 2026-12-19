package middleware

import (
	"context"
	"errors"
	"net/http"

	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/adminweb"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/ebrgr/tunetrail/internal/utils"
	"github.com/go-chi/chi/v5"
)

type profileKey struct{}

func ProfileFromContext(ctx context.Context) *models.ListeningProfile {
	p, _ := ctx.Value(profileKey{}).(*models.ListeningProfile)
	return p
}
func withProfile(ctx context.Context, p *models.ListeningProfile) context.Context {
	scoped := db.WithProfile(context.WithValue(ctx, profileKey{}, p), p.ID)
	// Re-inject the request logger with the profile slug so every downstream
	// line, including background work started by the request, carries it.
	return logger.WithProfile(scoped, p.Slug)
}

// ProfileScope resolves an explicit profile without masking store failures as absence.
func ProfileScope(store db.ProfileStore) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			slug := chi.URLParam(r, "slug")
			var p *models.ListeningProfile
			if slug != "" {
				var err error
				p, err = store.GetListeningProfile(r.Context(), slug)
				if err != nil {
					if errors.Is(err, db.ErrNotFound) {
						listeningNotFound(w)
					} else {
						logger.FromContext(r.Context()).Err(err).Msg("Profile lookup failed")
						utils.WriteError(w, "failed to resolve profile", http.StatusInternalServerError)
					}
					return
				}
			} else {
				profiles, err := store.ListListeningProfiles(r.Context())
				if err != nil {
					utils.WriteError(w, "failed to resolve profile", 500)
					return
				}
				if len(profiles) != 1 {
					utils.WriteError(w, "select an explicit profile", 409)
					return
				}
				p = &profiles[0]
			}
			next.ServeHTTP(w, r.WithContext(withProfile(r.Context(), p)))
		})
	}
}

// DisplayRead resolves the ?user= profile for network displays (ISSUE-389). Public
// profiles need no credential; private ones need one of their own API keys, and a
// session cookie never authorizes. Every denial is the same "not found" answer.
func DisplayRead(store db.ProfileStore) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "private, no-store")
			w.Header().Add("Vary", "Authorization")
			notFound := func() { utils.WriteError(w, "not found", http.StatusNotFound) }
			fail := func(err error) {
				logger.FromContext(r.Context()).Err(err).Msg("Display profile lookup failed")
				utils.WriteError(w, "failed to resolve profile", http.StatusInternalServerError)
			}
			p, err := store.GetListeningProfile(r.Context(), r.URL.Query().Get("user"))
			if errors.Is(err, db.ErrNotFound) {
				notFound()
				return
			}
			if err != nil {
				fail(err)
				return
			}
			allowed, err := DisplayAllowed(r, store, p)
			if err != nil {
				fail(err)
				return
			}
			if !allowed {
				notFound()
				return
			}
			next.ServeHTTP(w, r.WithContext(withProfile(r.Context(), p)))
		})
	}
}

// DisplayAllowed applies the network display read rule to one profile. The event
// stream repeats it while open (ISSUE-392); the error is only a store failure.
func DisplayAllowed(r *http.Request, store db.ProfileStore, p *models.ListeningProfile) (bool, error) {
	if admin.AuthorizeAction(nil, admin.ReadListening, p) == nil {
		return true, nil
	}
	principal, err := ResolveAPIKey(r, store)
	if errors.Is(err, db.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return principal.ID == p.ID, nil
}

// IngestionKey binds a valid player credential to its profile and reports store failures separately.
func IngestionKey(store db.ProfileStore) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, err := ResolveAPIKey(r, store)
			if err != nil {
				if errors.Is(err, db.ErrNotFound) {
					utils.WriteError(w, "invalid API key", http.StatusUnauthorized)
				} else {
					logger.FromContext(r.Context()).Err(err).Msg("Ingestion key lookup failed")
					utils.WriteError(w, "failed to validate API key", http.StatusInternalServerError)
				}
				return
			}
			next.ServeHTTP(w, r.WithContext(withProfile(r.Context(), p)))
		})
	}
}

// RequireManagement authenticates on every request and delegates to the common policy.
// The caller explicitly selects a capability; no route inherits access by proximity.
func RequireManagement(store db.UserStore, action admin.Action) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			u, err := validateSession(r.Context(), store, r)
			if err == nil {
				err = admin.AuthorizeAction(u, action, ProfileFromContext(r.Context()))
			}
			if err != nil {
				if adminweb.ErrorStatus(err) == 500 {
					logger.FromContext(r.Context()).Err(err).Msg("Administrative session lookup failed")
				}
				utils.WriteError(w, adminweb.PublicError(err), adminweb.ErrorStatus(err))
				return
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), UserContextKey, u)))
		})
	}
}

// RequireAdmin keeps global administration behind an explicit root capability.
func RequireAdmin(store db.UserStore) func(http.Handler) http.Handler {
	return RequireManagement(store, admin.ManageServer)
}

// SameOrigin delegates the shared policy used by JSON and prepared HTML handlers.
func SameOrigin(next http.Handler) http.Handler { return adminweb.SameOrigin(next) }

// RequireListening applies the same policy to explicit and transitional reads.
func RequireListening(store db.UserStore) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !adminweb.CanReadListening(r, store, ProfileFromContext(r.Context())) {
				listeningNotFound(w)
				return
			}
			w.Header().Set("Cache-Control", "private, no-store")
			w.Header().Add("Vary", "Cookie")
			next.ServeHTTP(w, r)
		})
	}
}

// listeningNotFound keeps protected reads indistinguishable from missing profiles.
func listeningNotFound(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Add("Vary", "Cookie")
	utils.WriteError(w, "not found", http.StatusNotFound)
}

// RequireExport hides protected listening data before invoking ordinary management authorization.
func RequireExport(store db.UserStore) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		managed := RequireManagement(store, admin.ManageProfile)(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p := ProfileFromContext(r.Context())
			if p != nil && p.RequireLogin && !adminweb.CanReadListening(r, store, p) {
				listeningNotFound(w)
				return
			}
			managed.ServeHTTP(w, r)
		})
	}
}
