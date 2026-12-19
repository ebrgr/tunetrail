package middleware

import (
	"errors"
	"net/http"
	"strings"

	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/listenbrainz"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/go-chi/chi/v5"
)

// ResolveAPIKey resolves the full live player credential without granting session authority.
// It never creates a session actor or combines a cookie with token permissions.
func ResolveAPIKey(r *http.Request, store db.ProfileStore) (*models.ListeningProfile, error) {
	headers := r.Header.Values("Authorization")
	if len(headers) != 1 {
		return nil, db.ErrNotFound
	}
	fields := strings.Fields(headers[0])
	if len(fields) != 2 || !strings.EqualFold(fields[0], "Token") || len(fields[1]) > 1024 {
		return nil, db.ErrNotFound
	}
	p, err := store.GetProfileByAPIKey(r.Context(), fields[1])
	if err != nil {
		return nil, err
	}
	return p, nil
}

// ListenBrainzRequests records only the path, never headers, query strings or credentials.
func ListenBrainzRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		logger.FromContext(r.Context()).Debug().Str("path", r.URL.Path).Msg("ListenBrainz request")
		next.ServeHTTP(w, r)
	})
}

// ListenBrainzStats reads public profiles independently of credentials, as upstream does.
// Every denied target is hidden alike, including missing profiles and insufficient credentials.
func ListenBrainzStats(store db.ProfileStore) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "private, no-store")
			w.Header().Add("Vary", "Authorization")
			notFound := func() { listenbrainz.WriteError(w, "Cannot find user: "+chi.URLParam(r, "user"), 404) }
			p, err := store.GetListeningProfile(r.Context(), chi.URLParam(r, "user"))
			if err != nil {
				if !errors.Is(err, db.ErrNotFound) {
					listenbrainz.WriteError(w, "failed to resolve profile", 500)
				} else {
					notFound()
				}
				return
			}
			if admin.AuthorizeAction(nil, admin.ReadListening, p) != nil {
				principal, err := ResolveAPIKey(r, store)
				if err != nil && !errors.Is(err, db.ErrNotFound) {
					listenbrainz.WriteError(w, "failed to validate API key", 500)
					return
				}
				if err != nil || principal.ID != p.ID {
					notFound()
					return
				}
			}
			next.ServeHTTP(w, r.WithContext(withProfile(r.Context(), p)))
		})
	}
}
