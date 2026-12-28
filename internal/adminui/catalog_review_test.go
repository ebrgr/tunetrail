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
	"github.com/ebrgr/tunetrail/internal/adminweb"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/ebrgr/tunetrail/internal/ingest"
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

// TestAlbumMergeReviewWithReceipt exercises both review surfaces with an actual ingested listen.
func TestAlbumMergeReviewWithReceipt(t *testing.T) {
	ctx := t.Context()
	s, err := sqlite.NewInMemory()
	require.NoError(t, err)
	defer s.Close(ctx)
	user, err := s.SaveUser(ctx, db.SaveUserOpts{Username: "admin", Password: "test-password", Role: models.UserRoleAdmin})
	require.NoError(t, err)
	session, err := s.SaveSession(ctx, user.ID, time.Now().Add(time.Hour), false)
	require.NoError(t, err)
	_, err = s.SaveUser(ctx, db.SaveUserOpts{Username: "listener", Password: "test-password", Role: models.UserRoleUser})
	require.NoError(t, err)
	profiles, err := s.ListListeningProfiles(ctx)
	require.NoError(t, err)
	require.Len(t, profiles, 2)
	var otherProfile int32
	for _, profile := range profiles {
		if profile.Slug != "default" {
			otherProfile = profile.ID
		}
	}
	require.NotZero(t, otherProfile)
	require.NoError(t, s.SetIngestReview(ctx, otherProfile, false))
	require.NoError(t, s.Exec(`
		INSERT INTO artists(id) VALUES(42);
		INSERT INTO artist_aliases VALUES(42,'Artist','User',1);
		INSERT INTO releases(id) VALUES(42),(43);
		INSERT INTO release_aliases VALUES(42,'Source','User',1),(43,'Destination','User',1);
		INSERT INTO artist_releases VALUES(42,42,1),(42,43,1);
		INSERT INTO tracks(id,release_id) VALUES(42,42),(43,43);
		INSERT INTO track_aliases VALUES(42,'Source track','User',1),(43,'Destination track','User',1);
		INSERT INTO artist_tracks VALUES(42,42,1),(42,43,1);`))
	_, err = s.SaveManualListen(ctx, db.SaveListenOpts{ProfileID: 1, TrackID: 43, Time: time.Unix(90, 0)})
	require.NoError(t, err)
	languages, err := i18n.Load("../../langs")
	require.NoError(t, err)
	h, err := New(s, Options{Languages: languages, TempDir: t.TempDir()})
	require.NoError(t, err)
	csrf, err := h.csrf.SessionToken(admin.Identity{User: user, SessionID: session.ID})
	require.NoError(t, err)

	const route = "/default/manage/album/42"
	const review = route + "/review?action=merge&to=43"
	request := func(method, path, lang string, dialog bool, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		r.AddCookie(&http.Cookie{Name: adminweb.SessionCookie, Value: session.ID.String()})
		r.Header.Set("Accept-Language", lang)
		if form != nil {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if dialog {
			r.Header.Set("X-TuneTrail-Partial", "1")
			r.Header.Set("X-TuneTrail-Dialog", "1")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	reviewForm := func(path string) url.Values {
		t.Helper()
		w := request(http.MethodGet, path, "en", false, nil)
		require.Equal(t, http.StatusOK, w.Code)
		require.Contains(t, w.Body.String(), route+"/confirm")
		require.Len(t, h.catalogPlans, 1)
		for token := range h.catalogPlans {
			return url.Values{"csrf_token": {csrf}, "profile_id": {"1"}, "profile_slug": {"default"}, "plan": {token.String()}, "confirm": {"1"}}
		}
		t.Fatal("review issued no confirmation")
		return nil
	}
	stale := reviewForm(review)
	_, err = s.SaveManualListen(ctx, db.SaveListenOpts{ProfileID: 1, TrackID: 42, Time: time.Unix(100, 0)})
	require.NoError(t, err)
	w := request(http.MethodPost, route+"/confirm", "en", true, stale)
	require.Equal(t, http.StatusConflict, w.Code)
	require.Equal(t, "review", w.Header().Get("X-TuneTrail-Fragment"))
	require.Contains(t, w.Body.String(), "data changed; refresh and try again")
	late := reviewForm(review)

	_, err = s.AdmitOccurrence(ctx, ingest.Batch{
		ProfileID: otherProfile, Source: ingest.ShadowSourceListenBrainz, Operation: "single", ReceivedAt: time.Now(),
		Items: []ingest.Item{{ListenedAt: time.Unix(1600, 0), Snapshot: ingest.Snapshot{
			Title: "Source track", Artist: "Artist", Release: "Source",
		}}},
	})
	require.NoError(t, err)
	resolved, err := s.ResolveNextIngest(ctx, nil)
	require.NoError(t, err)
	require.True(t, resolved)

	const ptMessage = "A mesclagem está bloqueada porque algumas reproduções precisam permanecer no álbum registrado no envio original. Isso vale, por exemplo, para reproduções enviadas pela API do ListenBrainz."
	w = request(http.MethodPost, route+"/confirm", "pt-BR", true, late)
	require.Equal(t, http.StatusConflict, w.Code)
	require.Equal(t, "review", w.Header().Get("X-TuneTrail-Fragment"))
	require.Contains(t, w.Body.String(), ptMessage)
	require.NotContains(t, w.Body.String(), route+"/confirm")
	require.Contains(t, w.Body.String(), "“Source” é mantido e “Destination” é mesclado nele")

	w = request(http.MethodGet, review, "en", false, nil)
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), adminweb.AlbumMergeReceiptMessage)
	require.Contains(t, w.Body.String(), "“Source” is kept and “Destination” is merged into it")
	require.Contains(t, w.Body.String(), `href="`+route+`/review?action=merge&amp;reverse=1&amp;to=43"`)
	// Opened from the other album, the blocked review links to the plain direction.
	w = request(http.MethodGet, "/default/manage/album/43/review?action=merge&to=42&reverse=1", "en", false, nil)
	require.Contains(t, w.Body.String(), `href="/default/manage/album/43/review?action=merge&amp;to=42"`)
	require.NotContains(t, w.Body.String(), route+"/confirm")
	w = request(http.MethodGet, review+"&partial=1", "pt-BR", true, nil)
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, "review", w.Header().Get("X-TuneTrail-Fragment"))
	require.Contains(t, w.Body.String(), ptMessage)
	require.NotContains(t, w.Body.String(), route+"/confirm")
	require.Empty(t, h.catalogPlans)

	// Reversing the direction moves only the album without receipt links.
	reverse := reviewForm(review + "&reverse=1")
	w = request(http.MethodPost, route+"/confirm", "en", true, reverse)
	require.Equal(t, http.StatusNoContent, w.Code)
	require.NotEmpty(t, w.Header().Get("X-TuneTrail-Navigate"))
}

// TestReversePath offers no link when neither direction can proceed.
func TestReversePath(t *testing.T) {
	v := catalogReviewView{Profile: &models.ListeningProfile{Slug: "default"}, Kind: "album", RouteID: 42,
		Plan: db.CatalogPlan{From: 42, To: 43, AlbumMergeLinkedReceipts: true}}
	require.Empty(t, v.ReversePath())
}
