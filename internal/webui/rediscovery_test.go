package webui

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	feedbackview "github.com/ebrgr/tunetrail/internal/feedback"
	"github.com/ebrgr/tunetrail/internal/i18n"
)

// TestRediscoveryHome renders the section above the recent history, localized and independent
// of the period filter, only when there is a candidate of the visited profile.
func TestRediscoveryHome(t *testing.T) {
	s := pageStore(t)
	old := time.Now().AddDate(0, -8, 0)
	// A new occurrence heard by beta only; the shared fixture tracks were all played today.
	for _, q := range []string{
		`INSERT INTO tracks(id,release_id,duration) VALUES(20,2,120)`,
		`INSERT INTO track_aliases VALUES(20,'Forgotten Beta Song','User',1)`,
		`INSERT INTO artist_tracks VALUES(2,20,1)`,
	} {
		if err := s.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 12 {
		if err := s.Exec(fmt.Sprintf(`INSERT INTO listens(profile_id,track_id,listened_at,event_id) VALUES(2,20,%d,'old-%d')`, old.Unix()-int64(i), i)); err != nil {
			t.Fatal(err)
		}
	}
	catalog, err := i18n.Load("../../langs")
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewHandler(s, Options{Languages: catalog})
	if err != nil {
		t.Fatal(err)
	}
	get := func(path, language string) string {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("Accept-Language", language)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Body.String()
	}
	// Beta has 12 plays not heard for eight months, plus none since.
	page := get("/beta?period=week", "en")
	section := strings.Index(page, `<section class="rediscovery">`)
	if section < 0 || section > strings.Index(page, `<section class="last-played">`) {
		t.Fatalf("section missing or after Last played: %d", section)
	}
	for _, want := range []string{"Worth rediscovering", `href="/beta/track/20">Forgotten Beta Song</a>`,
		`width="48" height="48" alt=""`, "12 plays", "last on " + old.In(time.Local).Format("01/02/2006")} {
		if !strings.Contains(page[section:], want) {
			t.Fatalf("missing %q", want)
		}
	}
	if pt := get("/beta", "pt-BR"); !strings.Contains(pt, "Para redescobrir") || !strings.Contains(pt, "nenhuma desde ") || !strings.Contains(pt, "última em ") {
		t.Fatal("pt-BR texts missing")
	}
	// A favorite of this profile gets the shared heart, placed before the title (ISSUE-357).
	rediscovery := func() string {
		page := get("/beta", "en")
		page = page[strings.Index(page, `<section class="rediscovery">`):]
		return page[:strings.Index(page, `</section>`)]
	}
	if strings.Contains(rediscovery(), `class="favorite-marker"`) {
		t.Fatal("heart without a favorite")
	}
	beta := db.WithProfile(t.Context(), 2)
	tracks, err := feedbackview.FeedbackCatalog(beta, s)
	if err != nil {
		t.Fatal(err)
	}
	for _, track := range tracks {
		if track.OccurrenceID != 20 {
			continue
		}
		f := db.RecordingFeedback{RecordingMBID: track.RecordingMBID, Score: 1, Created: 100}
		if f.RecordingMBID == "" {
			f.RecordingMSID = track.RecordingMSID
		}
		if err := s.SetRecordingFeedback(beta, f, false); err != nil {
			t.Fatal(err)
		}
	}
	marked := rediscovery()
	marker, title := strings.Index(marked, `class="favorite-marker"`), strings.Index(marked, `class="media-title"`)
	if marker < 0 || title < marker {
		t.Fatalf("favorite heart missing or after the title: %d %d", marker, title)
	}
	// Alpha never accumulates ten old plays, so nothing of beta leaks into its page.
	if other := get("/alpha", "en"); strings.Contains(other, `class="rediscovery"`) || strings.Contains(other, "Forgotten Beta Song") {
		t.Fatal("alpha must have no section")
	}
	// A private profile answers an anonymous visitor without its history.
	if err := s.Exec(`UPDATE listening_profiles SET require_login=1 WHERE id=2`); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/beta", nil).WithContext(context.Background())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code == 200 || strings.Contains(rec.Body.String(), "Forgotten Beta Song") {
		t.Fatalf("private profile leaked: %d", rec.Code)
	}
}
