package adminui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestCatalogReviewRejectsRemovedDeleteAndExpiredPlans exercises the real confirmation route.
func TestCatalogReviewRejectsRemovedDeleteAndExpiredPlans(t *testing.T) {
	for _, kind := range []string{"artist", "album", "track"} {
		for _, mode := range []string{"expired-merge", "legacy-delete", "forged-action"} {
			t.Run(kind+"/"+mode, func(t *testing.T) {
				ctx := context.Background()
				s, err := sqlite.NewInMemory()
				require.NoError(t, err)
				defer s.Close(ctx)
				user, err := s.SaveUser(ctx, db.SaveUserOpts{Username: "admin", Password: "test-password", Role: models.UserRoleAdmin})
				require.NoError(t, err)
				session, err := s.SaveSession(ctx, user.ID, time.Now().Add(time.Hour), false)
				require.NoError(t, err)
				_, err = s.SaveUser(ctx, db.SaveUserOpts{Username: "other", Password: "test-password", Role: models.UserRoleUser})
				require.NoError(t, err)
				for _, q := range []string{
					`INSERT INTO artists(id) VALUES(42),(43)`,
					`INSERT INTO artist_aliases VALUES(42,'Artist','User',1),(43,'Destination','User',1)`,
					`INSERT INTO releases(id,various_artists) VALUES(42,0),(43,0)`,
					`INSERT INTO release_aliases VALUES(42,'Album','User',1),(43,'Destination','User',1)`,
					`INSERT INTO artist_releases VALUES(42,42,1),(43,43,1)`,
					`INSERT INTO tracks(id,release_id,duration) VALUES(42,42,180),(43,43,180)`,
					`INSERT INTO track_aliases VALUES(42,'Track','User',1),(43,'Destination','User',1)`,
					`INSERT INTO artist_tracks VALUES(42,42,1),(43,43,1)`,
				} {
					require.NoError(t, s.Exec(q))
				}
				require.NoError(t, s.Exec(`INSERT INTO listens(profile_id,track_id,listened_at) SELECT id,42,100 FROM listening_profiles`))
				profiles, err := s.ListListeningProfiles(ctx)
				require.NoError(t, err)
				require.Len(t, profiles, 2)
				before := make([]*models.Track, len(profiles))
				for i, profile := range profiles {
					before[i], err = s.GetTrack(db.WithProfile(ctx, profile.ID), db.GetTrackOpts{ID: 42})
					require.NoError(t, err)
				}
				h, err := New(s, Options{TempDir: t.TempDir()})
				require.NoError(t, err)
				csrf, err := h.csrf.SessionToken(admin.Identity{User: user, SessionID: session.ID})
				require.NoError(t, err)
				token := uuid.New()
				plan, err := s.PreviewCatalogMutation(ctx, db.CatalogPlan{Action: "merge", Kind: kind, From: 42, To: 43})
				require.NoError(t, err)
				expires := time.Now().Add(time.Minute)
				if mode == "expired-merge" {
					expires = time.Now().Add(-time.Second)
				}
				if mode == "legacy-delete" {
					plan.Action = "delete"
					plan.To = 0
				}
				h.catalogPlans[token] = pendingCatalogPlan{Session: session.ID, ProfileID: 1, ProfileSlug: "default", RouteID: 42, Kind: kind, Plan: plan, Expires: expires}
				v := url.Values{"csrf_token": {csrf}, "profile_id": {"1"}, "profile_slug": {"default"}, "plan": {token.String()}, "confirm": {"1"}}
				if mode == "forged-action" {
					v.Set("action", "delete")
				}
				r := httptest.NewRequest("POST", "/default/manage/"+kind+"/42/confirm", strings.NewReader(v.Encode()))
				r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				r.AddCookie(&http.Cookie{Name: "tunetrail_session", Value: session.ID.String()})
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				if mode == "expired-merge" {
					require.Equal(t, http.StatusConflict, w.Code)
				} else {
					require.Equal(t, http.StatusBadRequest, w.Code)
				}
				if mode != "forged-action" {
					require.Empty(t, h.catalogPlans)
				}
				for i, profile := range profiles {
					after, err := s.GetTrack(db.WithProfile(ctx, profile.ID), db.GetTrackOpts{ID: 42})
					require.NoError(t, err)
					require.Equal(t, before[i], after)
				}
			})
		}
	}
}
