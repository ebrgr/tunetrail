package engine

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/adminui"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/stretchr/testify/require"
)

// TestMergeUndoAdmin346 reviews, merges and undoes through the server-rendered pages only.
func TestMergeUndoAdmin346(t *testing.T) {
	a := newProfileTestApp(t)
	for _, q := range []string{
		`INSERT INTO artists(id) VALUES(50)`,
		`INSERT INTO artist_aliases VALUES(50,'Shared Artist','User',1)`,
		`INSERT INTO releases(id,various_artists) VALUES(50,0)`,
		`INSERT INTO release_aliases VALUES(50,'Album','User',1)`,
		`INSERT INTO tracks(id,release_id,duration) VALUES(60,50,180)`,
		`INSERT INTO track_aliases VALUES(60,'Song','User',1)`,
		`INSERT INTO artist_tracks VALUES(50,60,1)`,
		`INSERT INTO recordings(id) VALUES(90),(91)`,
		`INSERT INTO occurrences(id,recording_id,presented_title) VALUES(10,90,'Song single'),(11,91,'Song live')`,
		`INSERT INTO occurrence_credits VALUES(10,0,'Shared Artist',50),(11,0,'Shared Artist',50)`,
		`INSERT INTO listens(profile_id,track_id,listened_at) VALUES(2,60,100),(2,10,101),(2,11,102)`,
		`UPDATE users SET status='active',role='user',password=X'01' WHERE id=2`,
	} {
		require.NoError(t, a.store.Exec(q))
	}
	member, err := a.store.SaveSession(t.Context(), 2, time.Now().Add(time.Hour), false)
	require.NoError(t, err)
	languages, err := i18n.Load("../langs")
	require.NoError(t, err)
	h, err := adminui.New(a.store, adminui.Options{ImageCache: TestImageCache(), Imports: TestImports(), TempDir: t.TempDir(), Languages: languages, DisableRateLimit: true, RequireSubmissionToken: true})
	require.NoError(t, err)

	call := func(method, path string, values url.Values, cookie string, headers ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(values.Encode()))
		if values != nil {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		r.Header.Set("Accept-Language", "pt-BR")
		for i := 0; i+1 < len(headers); i += 2 {
			r.Header.Set(headers[i], headers[i+1])
		}
		r.AddCookie(&http.Cookie{Name: "tunetrail_session", Value: cookie})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	page := func(id int) *httptest.ResponseRecorder {
		t.Helper()
		w := call("GET", "/second/manage/track/"+strconv.Itoa(id)+"/merge", nil, a.cookie)
		require.Equal(t, 200, w.Code, w.Body.String())
		return w
	}
	// merge runs the same review and confirmation the interface offers.
	merge := func(from, to int) {
		t.Helper()
		base := "/second/manage/track/" + strconv.Itoa(from)
		review := call("GET", base+"/review?action=merge&to="+strconv.Itoa(to), nil, a.cookie)
		require.Equal(t, 200, review.Code, review.Body.String())
		field := func(name string) string {
			m := regexp.MustCompile(`name="` + name + `" value="([^"]+)"`).FindStringSubmatch(review.Body.String())
			require.Len(t, m, 2)
			return m[1]
		}
		done := call("POST", base+"/confirm", url.Values{"csrf_token": {field("csrf_token")}, "plan": {field("plan")},
			"confirm": {"1"}, "profile_id": {"2"}, "profile_slug": {"second"}}, a.cookie)
		require.Equal(t, 303, done.Code, done.Body.String())
	}
	// form collects the hidden fields of the listed undo for one pair, exactly as a browser would.
	forms := regexp.MustCompile(`(?s)<form method="post" action="([^"]+/merge-undo)">(.*?)</form>`)
	hidden := regexp.MustCompile(`type="hidden" name="([^"]+)" value="([^"]*)"`)
	form := func(body string, source, destination int) (string, url.Values) {
		t.Helper()
		for _, m := range forms.FindAllStringSubmatch(body, -1) {
			values := url.Values{}
			for _, field := range hidden.FindAllStringSubmatch(m[2], -1) {
				values.Set(field[1], strings.ReplaceAll(field[2], "&amp;", "&"))
			}
			// Every input is hidden: nothing is typed, not even an ID.
			require.Equal(t, strings.Count(m[2], "<input"), strings.Count(m[2], `type="hidden"`))
			if values.Get("source") == strconv.Itoa(source) && values.Get("destination") == strconv.Itoa(destination) {
				return m[1], values
			}
		}
		t.Fatalf("no undo form for %d -> %d: %s", source, destination, body)
		return "", nil
	}
	joined := func(x, y int) bool {
		t.Helper()
		var same bool
		require.NoError(t, a.store.QueryRow(`SELECT (SELECT recording_id FROM occurrences WHERE id=?)=(SELECT recording_id FROM occurrences WHERE id=?)`, x, y).Scan(&same))
		return same
	}

	require.NotContains(t, page(60).Body.String(), "merge-undo")
	merge(10, 60)
	require.True(t, joined(10, 60))

	// Both sides list the merge with names, release, artists and the deadline.
	for _, id := range []int{10, 60} {
		body := page(id).Body.String()
		for _, text := range []string{"Mesclagens que podem ser desfeitas", "Song single", "Shared Artist", "Lançamento desconhecido", "Album", "Pode ser desfeita até", `<time datetime="`} {
			require.Contains(t, body, text)
		}
	}
	action, values := form(page(60).Body.String(), 10, 60)

	// The dialog receives the same forms, with a usable ticket.
	fragment := call("GET", "/second/manage/track/60/merge?partial=1", nil, a.cookie, "X-TuneTrail-Partial", "1", "X-TuneTrail-Dialog", "1")
	require.Equal(t, 200, fragment.Code, fragment.Body.String())
	require.Equal(t, "task", fragment.Header().Get("X-TuneTrail-Fragment"))
	_, dialogValues := form(fragment.Body.String(), 10, 60)
	require.NotEmpty(t, dialogValues.Get("submission_token"))

	// The profile owner who is not an administrator cannot see or undo catalog merges.
	require.Equal(t, 403, call("GET", "/second/manage/track/60/merge", nil, member.ID.String()).Code)
	require.Equal(t, 403, call("POST", action, values, member.ID.String()).Code)
	bad := url.Values{}
	maps.Copy(bad, values)
	bad.Set("csrf_token", "bad")
	require.Equal(t, 403, call("POST", action, bad, a.cookie).Code)
	// The listed pair must belong to the page that submits it.
	foreign := strings.Replace(action, "/60/", "/11/", 1)
	_, foreignValues := form(page(60).Body.String(), 10, 60)
	require.Equal(t, 400, call("POST", foreign, foreignValues, a.cookie).Code)
	require.True(t, joined(10, 60))

	// A later merge moves the same occurrences: the older undo is refused with advice.
	merge(60, 11)
	action, values = form(page(60).Body.String(), 10, 60)
	conflict := call("POST", action, values, a.cookie)
	require.Equal(t, 409, conflict.Code, conflict.Body.String())
	require.Contains(t, conflict.Body.String(), "desfaça aquela primeiro")
	require.True(t, joined(10, 11))

	// Undo the later one first, then the older one, without JavaScript.
	for _, pair := range [][2]int{{60, 11}, {10, 60}} {
		action, values = form(page(60).Body.String(), pair[0], pair[1])
		done := call("POST", action, values, a.cookie)
		require.Equal(t, 303, done.Code, done.Body.String())
		require.Contains(t, call("GET", done.Header().Get("Location"), nil, a.cookie).Body.String(), "Mesclagem desfeita.")
		require.False(t, joined(pair[0], pair[1]))
		// The ticket is single-use.
		require.Equal(t, 409, call("POST", action, values, a.cookie).Code)
	}

	// Through the dialog, success answers with the refreshed task.
	merge(10, 60)
	action, values = form(page(60).Body.String(), 10, 60)
	done := call("POST", action, values, a.cookie, "X-TuneTrail-Partial", "1", "X-TuneTrail-Dialog", "1")
	require.Equal(t, 200, done.Code, done.Body.String())
	require.Equal(t, "task", done.Header().Get("X-TuneTrail-Fragment"))
	require.Contains(t, done.Body.String(), "Mesclagem desfeita.")
	require.NotContains(t, done.Body.String(), "/merge-undo")
	require.False(t, joined(10, 60))

	// An expired merge leaves the list, and a form opened before explains why it fails.
	merge(10, 60)
	action, values = form(page(60).Body.String(), 10, 60)
	require.NoError(t, a.store.Exec(`UPDATE recording_moves SET expires_at=1`))
	require.NotContains(t, page(60).Body.String(), "/merge-undo")
	expired := call("POST", action, values, a.cookie)
	require.Equal(t, 404, expired.Code, expired.Body.String())
	require.Contains(t, expired.Body.String(), "expirou ou já foi desfeita")
	require.True(t, joined(10, 60))

	// Deleting one side later keeps the merge listed and reversible for the remaining occurrences.
	merge(10, 11)
	require.NoError(t, a.store.Exec(`DELETE FROM listens WHERE track_id=11`))
	require.NoError(t, a.store.Exec(`DELETE FROM occurrences WHERE id=11`))
	body := page(10).Body.String()
	require.Contains(t, body, "Faixa excluída")
	action, values = form(body, 10, 11)
	restored := call("POST", strings.Replace(action, "/60/", "/10/", 1), values, a.cookie)
	require.Equal(t, 303, restored.Code, restored.Body.String())
	require.NotContains(t, page(10).Body.String(), "/merge-undo")

	// Merge, separate and merge the same pair again, then undo it with the control (ISSUE-349).
	split := func(id int32) {
		t.Helper()
		plan, err := a.store.PreviewCatalogMutation(t.Context(), db.CatalogPlan{Action: "split", Kind: "track", From: id})
		require.NoError(t, err)
		require.NoError(t, a.store.ApplyCatalogMutation(t.Context(), plan))
	}
	split(10)
	merge(10, 60)
	split(10)
	merge(10, 60)
	action, values = form(page(60).Body.String(), 10, 60)
	again := call("POST", action, values, a.cookie)
	require.Equal(t, 303, again.Code, again.Body.String())
	require.False(t, joined(10, 60))
	require.NotContains(t, page(60).Body.String(), "/merge-undo")
}
