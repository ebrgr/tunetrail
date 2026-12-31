package adminui

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/adminweb"
	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestMediaActionGuards exercises every mutation through the real route and checks when
// the one-use ticket is consumed relative to the session, form and profile checks.
func TestMediaActionGuards(t *testing.T) {
	ctx := t.Context()
	configDir := t.TempDir()
	require.NoError(t, cfg.Load(func(key string) string {
		if key == cfg.CONFIG_DIR_ENV {
			return configDir
		}
		return ""
	}, "test"))
	s, err := sqlite.NewInMemory()
	require.NoError(t, err)
	defer s.Close(ctx)
	newIdentity := func(name string, role models.UserRole) admin.Identity {
		t.Helper()
		user, err := s.SaveUser(ctx, db.SaveUserOpts{Username: name, Password: "test-password", Role: role})
		require.NoError(t, err)
		session, err := s.SaveSession(ctx, user.ID, time.Now().Add(time.Hour), false)
		require.NoError(t, err)
		return admin.Identity{User: user, SessionID: session.ID}
	}
	root := newIdentity("admin", models.UserRoleAdmin)
	owner := newIdentity("listener", models.UserRoleUser)
	other := newIdentity("other", models.UserRoleUser)
	profile, err := s.GetListeningProfile(ctx, "user-"+strconv.Itoa(int(owner.User.ID)))
	require.NoError(t, err)
	require.Equal(t, owner.User.ID, profile.UserID)
	require.NoError(t, s.Exec(`
		INSERT INTO artists(id) VALUES(42),(43);
		INSERT INTO artist_aliases VALUES(42,'Artist','User',1),(43,'Other artist','User',1);
		INSERT INTO releases(id) VALUES(42);
		INSERT INTO release_aliases VALUES(42,'Album','User',1);
		INSERT INTO artist_releases VALUES(42,42,1);
		INSERT INTO tracks(id,release_id) VALUES(42,42);
		INSERT INTO track_aliases VALUES(42,'Track','User',1);
		INSERT INTO artist_tracks VALUES(42,42,1);
		INSERT INTO recordings(id) VALUES(90);
		INSERT INTO occurrences(id,recording_id,presented_title) VALUES(90,90,'Standalone');
		INSERT INTO occurrence_credits VALUES(90,0,'Unlinked credit',NULL);`))
	h, err := New(s, Options{TempDir: t.TempDir(), RequireSubmissionToken: true, DisableRateLimit: true})
	require.NoError(t, err)

	for _, action := range []struct {
		name, item string
		personal   bool
		fields     url.Values
	}{
		{name: "alias-add", item: "artist/42", fields: url.Values{"alias": {"New artist"}}},
		{name: "alias-primary", item: "artist/42", fields: url.Values{"alias": {"Artist"}}},
		{name: "alias-delete", item: "artist/42", fields: url.Values{"alias": {"Artist"}}},
		{name: "metadata", item: "album/42", fields: url.Values{"various": {"1"}}},
		{name: "recording-mbid", item: "track/90", fields: url.Values{"mbid": {"d8a4d7fd-b5a8-4a1e-9d59-f55fcd742a53"}}},
		{name: "merge-undo", item: "track/42", fields: url.Values{"source": {"90"}, "destination": {"42"}}},
		{name: "credit-link", item: "track/90", fields: url.Values{"position": {"0"}, "credit_name": {"Unlinked credit"}, "artist_id": {"43"}}},
		{name: "artist-add", item: "track/42", fields: url.Values{"artist_id": {"43"}}},
		{name: "artist-remove", item: "track/42", fields: url.Values{"artist_id": {"42"}}},
		{name: "primary-artist", item: "track/42", fields: url.Values{"artist_id": {"42"}, "primary": {"0"}}},
		{name: "listen-add", item: "track/42", personal: true, fields: url.Values{"local_time": {"2025-01-01T12:00"}, "timezone": {"UTC"}}},
		{name: "listen-delete", item: "track/42", personal: true, fields: url.Values{"unix": {"100"}, "confirm": {"1"}}},
		{name: "artwork-refetch", item: "artist/42"},
		{name: "artwork", item: "album/42", fields: url.Values{"image_url": {"https://example.invalid/image.png"}}},
	} {
		t.Run(action.name, func(t *testing.T) {
			allowed := root
			ownerStatus := http.StatusForbidden
			if action.personal {
				allowed = owner
				ownerStatus = http.StatusBadRequest // The owner reaches form validation.
			}
			for _, check := range []struct {
				name     string
				actor    admin.Identity
				change   func(url.Values)
				status   int
				consumed bool
			}{
				{"signed-out", admin.Identity{}, nil, http.StatusUnauthorized, false},
				{"regular-owner", owner, func(f url.Values) { f.Set("unknown", "value") }, ownerStatus, action.personal},
				{"other-profile", other, nil, http.StatusForbidden, false},
				{"missing-csrf", allowed, func(f url.Values) { f.Del("csrf_token"); f.Set("unknown", "value") }, http.StatusForbidden, false},
				{"wrong-csrf", allowed, func(f url.Values) { f.Set("csrf_token", "wrong") }, http.StatusForbidden, false},
				{"missing-submission", allowed, func(f url.Values) { f.Del("submission_token") }, http.StatusConflict, false},
				{"wrong-submission", allowed, func(f url.Values) { f.Set("submission_token", uuid.NewString()) }, http.StatusConflict, false},
				{"wrong-profile", allowed, func(f url.Values) { f.Set("profile_slug", "other"); f.Set("unknown", "value") }, http.StatusConflict, true},
				{"unknown-field", allowed, func(f url.Values) { f.Set("unknown", "value") }, http.StatusBadRequest, true},
				{"repeated-field", allowed, func(f url.Values) { f.Add("profile_id", f.Get("profile_id")) }, http.StatusBadRequest, false},
			} {
				t.Run(check.name, func(t *testing.T) {
					signer := check.actor
					if signer.User == nil {
						signer = allowed
					}
					csrf, err := h.csrf.SessionToken(signer)
					require.NoError(t, err)
					ticket, err := h.newSubmission(signer.SessionID)
					require.NoError(t, err)
					form := url.Values{
						"csrf_token": {csrf}, "submission_token": {ticket},
						"profile_id": {strconv.Itoa(int(profile.ID))}, "profile_slug": {profile.Slug},
					}
					for key, values := range action.fields {
						form[key] = values
					}
					if check.change != nil {
						check.change(form)
					}
					r := httptest.NewRequest(http.MethodPost, "/"+profile.Slug+"/manage/"+action.item+"/"+action.name, strings.NewReader(form.Encode()))
					r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
					if check.actor.User != nil {
						r.AddCookie(&http.Cookie{Name: adminweb.SessionCookie, Value: check.actor.SessionID.String()})
					}
					w := httptest.NewRecorder()
					h.ServeHTTP(w, r)
					require.Equal(t, check.status, w.Code, w.Body.String())
					_, retained := h.submissions[uuid.MustParse(ticket)]
					require.Equal(t, !check.consumed, retained, "ticket retention")
					delete(h.submissions, uuid.MustParse(ticket))
				})
			}
		})
	}
}
