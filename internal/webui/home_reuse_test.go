package webui

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/ebrgr/tunetrail/internal/testfixtures"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// uncachedStore56 reads every aggregate again, as Home did before #56.
type uncachedStore56 struct{ *sqlite.Sqlite }

func (uncachedStore56) ReuseReads(ctx context.Context) context.Context { return ctx }

// homes56 serves the same store with and without reuse, under one adjustable clock.
type homes56 struct {
	t               *testing.T
	store           *sqlite.Sqlite
	now             time.Time
	reused, control *Pages
}

func newHomes56(t *testing.T) *homes56 {
	t.Helper()
	h := &homes56{t: t, store: pageStore(t), now: time.Now().Truncate(time.Second)}
	// The background rediscovery scan has its own cache, state and tests.
	require.NoError(t, h.store.Exec(`UPDATE listening_profiles SET home_hidden='rediscovery'`))
	catalog, err := i18n.Load("../../langs")
	require.NoError(t, err)
	options := Options{Sessions: h.store, Languages: catalog, Now: func() time.Time { return h.now }}
	h.reused, err = NewHandler(h.store, options)
	require.NoError(t, err)
	h.control, err = NewHandler(uncachedStore56{h.store}, options)
	require.NoError(t, err)
	return h
}

// same requires the reused page, asked twice, to equal the page built from uncached reads.
func (h *homes56) same(path string, cookies ...*http.Cookie) string {
	h.t.Helper()
	get := func(pages *Pages) string {
		r := httptest.NewRequest("GET", path, nil)
		for _, cookie := range cookies {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		pages.ServeHTTP(w, r)
		return fmt.Sprintf("%d\n%s", w.Code, w.Body.String())
	}
	first, second, want := get(h.reused), get(h.reused), get(h.control)
	require.Equal(h.t, want, first, path)
	require.Equal(h.t, want, second, path)
	return want
}

const home56 = "/alpha?period=all_time&tz=UTC"

// TestHomeReuseIsolation56 interleaves profiles, zones, week starts, languages and accounts over
// one shared cache and compares each page with uncached reads.
func TestHomeReuseIsolation56(t *testing.T) {
	h := newHomes56(t)
	// Listens near midnight fall on different days and hours in each zone.
	for i := range 12 {
		at := time.Date(2026, 3, 1+i, 23, 30, 0, 0, time.UTC).Unix()
		require.NoError(t, h.store.Exec(`INSERT INTO listens(profile_id,track_id,listened_at,client) VALUES(1,?,?,'one'),(2,3,?,'two')`, 1+i%2, at, at+1800))
	}
	sessions := map[string]*http.Cookie{}
	for _, role := range []string{"user", "admin"} {
		_, err := h.store.SaveUser(t.Context(), db.SaveUserOpts{Username: "viewer-" + role, Password: "test-password", Role: models.UserRole(role)})
		require.NoError(t, err)
		session, err := admin.Login(t.Context(), h.store, "viewer-"+role, "test-password", false)
		require.NoError(t, err)
		sessions[role] = &http.Cookie{Name: "tunetrail_session", Value: session.ID.String()}
	}
	pages := map[string]string{}
	for range 2 {
		for _, profile := range []string{"alpha", "beta", "empty"} {
			for _, zone := range []string{"UTC", "Asia/Tokyo", "America/Sao_Paulo"} {
				for _, week := range []string{"0", "1"} {
					for _, language := range []string{"en", "pt-BR"} {
						path := "/" + profile + "?period=all_time&tz=" + zone
						pages[path+week+language] = h.same(path, &http.Cookie{Name: "tunetrail-weekstart", Value: week}, &http.Cookie{Name: "tunetrail_language", Value: language})
					}
				}
			}
			for _, cookie := range sessions {
				h.same("/"+profile+"?period=all_time&tz=UTC", cookie)
			}
		}
	}
	alpha := "/alpha?period=all_time&tz="
	require.NotEqual(t, pages[alpha+"UTC0en"], pages[alpha+"UTC1en"])
	require.NotEqual(t, pages[alpha+"UTC0en"], pages[alpha+"UTC0pt-BR"])
	clock := func(page string) string {
		return strings.SplitN(strings.SplitN(page, `class="listening-clock"`, 2)[1], "</div>", 2)[0]
	}
	require.NotEqual(t, clock(pages[alpha+"UTC0en"]), clock(pages[alpha+"Asia/Tokyo0en"]))
	require.NotContains(t, pages[alpha+"UTC0en"], "Exclusive Beta Track")
	require.Contains(t, pages["/beta?period=all_time&tz=UTC0en"], "Exclusive Beta Track")

	// A profile that becomes private is refused although its aggregates are kept.
	require.NoError(t, h.store.Exec(`UPDATE listening_profiles SET require_login=1 WHERE id=1`))
	require.True(t, strings.HasPrefix(h.same(home56), "404"))
	require.True(t, strings.HasPrefix(h.same(home56, sessions["admin"]), "200"))
	require.True(t, strings.HasPrefix(h.same(home56), "404"))
}

// TestHomeReuseFollowsWrites56 requires every kind of change to show on the next request.
func TestHomeReuseFollowsWrites56(t *testing.T) {
	h := newHomes56(t)
	s, ctx := h.store, db.WithProfile(t.Context(), 1)
	image := uuid.New()
	id := func(query string) (n int) {
		n, err := s.Count(query)
		require.NoError(t, err)
		return n
	}
	for _, step := range []struct {
		name  string
		write func() error
		want  string
	}{
		{"new listen", func() error {
			testfixtures.OccurrenceListen(t, s, db.SaveListenOpts{ProfileID: 1, TrackID: 2, Time: h.now.Add(-20 * time.Minute), Client: "New Client"})
			return nil
		}, "New Client"},
		{"listen of another profile", func() error {
			testfixtures.OccurrenceListen(t, s, db.SaveListenOpts{ProfileID: 2, TrackID: 3, Time: h.now.Add(-50 * time.Hour)})
			return nil
		}, ""},
		{"deleted listen", func() error {
			var event string
			if err := s.QueryRow(`SELECT event_id FROM listens WHERE profile_id=1 ORDER BY listened_at LIMIT 1`).Scan(&event); err != nil {
				return err
			}
			return s.DeleteListenEvent(ctx, event)
		}, ""},
		{"import", func() error {
			client := "Imported Client"
			alias := func(name string) []models.Alias { return []models.Alias{{Alias: name, Source: "User", Primary: true}} }
			artist := models.ArtistWithFullAliases{ID: 901, Name: "Imported Artist", IsPrimary: true, Aliases: alias("Imported Artist")}
			count, err := s.RestoreArchive(ctx, 1, []*db.ExportItem{{EventID: "imported", EventNamespace: "origin", CatalogNamespace: "origin", TrackID: 701, RecordingID: 801,
				Origin: "listenbrainz_api", Provenance: []byte("[]"), ListenedAt: h.now.Add(-900 * 24 * time.Hour), Client: &client, TrackAliases: alias("Imported Track"),
				Artists: []models.ArtistWithFullAliases{artist}, ReleaseID: 601, ReleaseAliases: alias("Imported Album"), ReleaseArtists: []models.ArtistWithFullAliases{artist}}})
			if err == nil && count != 1 {
				err = fmt.Errorf("imported %d listens", count)
			}
			return err
		}, "Imported Track"},
		{"artist rename", func() error {
			if err := s.SaveArtistAliases(ctx, 1, []string{"Renamed Artist"}, "User"); err != nil {
				return err
			}
			return s.SetPrimaryArtistAlias(ctx, 1, "Renamed Artist")
		}, "Renamed Artist"},
		{"album image", func() error { return s.UpdateAlbum(ctx, db.UpdateAlbumOpts{ID: 1, Image: image, ImageSrc: "test"}) }, image.String()},
		{"track duration", func() error { return s.UpdateTrack(ctx, db.UpdateTrackOpts{ID: 1, Duration: 1800}) }, ""},
		{"metadata", func() error {
			return s.Exec(`INSERT INTO metadata_sources(id,source,instance) VALUES(90,'test','one');
				INSERT INTO descriptive_metadata(profile_id,occurrence_id,source_id,kind,value,observed_at) VALUES(1,1,90,'genre','invented genre','2026')`)
		}, "invented genre"},
		{"track merge", func() error { return s.MergeTracks(ctx, 2, 1) }, ""},
		{"artist merge", func() error {
			return s.MergeArtists(ctx, int32(id(`SELECT artist_id FROM artist_aliases WHERE alias='Imported Artist'`)), 1, false)
		}, ""},
		{"hidden section", func() error { return s.SetProfileHomeHidden(ctx, 1, "rediscovery,software") }, ""},
	} {
		t.Run(step.name, func(t *testing.T) {
			h.t = t
			before := h.same(home56)
			require.NoError(t, step.write())
			after := h.same(home56)
			require.NotEqual(t, before, after)
			if step.want != "" {
				require.NotContains(t, before, step.want)
				require.Contains(t, after, step.want)
			}
			// The zones asked before the write must not survive it either.
			h.same("/alpha?period=all_time&tz=Asia/Tokyo")
		})
	}
}

// TestHomeReuseFollowsClock56 moves only the clock: relative dates, day boundaries, chart buckets
// and listens dated in the future must follow it without any write.
func TestHomeReuseFollowsClock56(t *testing.T) {
	h := newHomes56(t)
	soon := h.now.Add(90 * time.Minute)
	require.NoError(t, h.store.Exec(`INSERT INTO listens(profile_id,track_id,listened_at,client) VALUES(1,1,?,'Future Client')`, soon.Unix()))
	last := h.same(home56)
	require.NotContains(t, last, "Future Client")
	for _, step := range []time.Duration{time.Second, 5 * time.Minute, 2 * time.Hour, 24 * time.Hour, 8 * 24 * time.Hour, 40 * 24 * time.Hour, 400 * 24 * time.Hour} {
		h.now = h.now.Add(step)
		page := h.same(home56)
		if step > time.Second {
			require.NotEqual(t, last, page, step)
		}
		if h.now.After(soon) {
			require.Contains(t, page, "Future Client", step)
		}
		last = page
	}
}
