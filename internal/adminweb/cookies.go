package adminweb

import (
	"net/http"

	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/httpx"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/google/uuid"
)

// SecureRequest preserves the existing TLS/proxy deployment contract.
func SecureRequest(r *http.Request) bool {
	return httpx.SecureRequest(r)
}

// SessionCookie identifies the authenticated account independently of its role. Renamed from koito_session
// in ISSUE-111 without a fallback (user decision): sessions from before the
// upgrade are ignored, so administrators sign in again once.
const SessionCookie = "tunetrail_session"

// SetSessionCookie uses the expiration actually committed by the authentication store.
func SetSessionCookie(w http.ResponseWriter, r *http.Request, s *models.Session) {
	http.SetCookie(w, &http.Cookie{Name: SessionCookie, Value: s.ID.String(), Expires: s.ExpiresAt, Path: "/", HttpOnly: true, Secure: SecureRequest(r), SameSite: http.SameSiteStrictMode}) //nolint:gosec // Secure follows the connection, so sign-in also works over HTTP at home
}

// ClearSessionCookie mirrors the session cookie's security attributes.
func ClearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: SessionCookie, Value: "", Path: "/", HttpOnly: true, Secure: SecureRequest(r), SameSite: http.SameSiteStrictMode, MaxAge: -1}) //nolint:gosec // the attributes match the cookie being removed
}

// SessionIdentity rejects ambiguous cookies and resolves the actor again on every request.
func SessionIdentity(r *http.Request, store admin.SessionReader) (admin.Identity, error) {
	value, ok := oneCookie(r, SessionCookie)
	if !ok {
		return admin.Identity{}, admin.ErrUnauthorized
	}
	id, err := uuid.Parse(value)
	if err != nil {
		return admin.Identity{}, admin.ErrUnauthorized
	}
	return admin.Authenticate(r.Context(), store, id)
}

// AdminIdentity preserves administrative authorization for adapters that require it.
func AdminIdentity(r *http.Request, store admin.SessionReader) (admin.Identity, error) {
	identity, err := SessionIdentity(r, store)
	if err != nil {
		return admin.Identity{}, err
	}
	if err := admin.Authorize(identity.User); err != nil {
		return admin.Identity{}, err
	}
	return identity, nil
}
