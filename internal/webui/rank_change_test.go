package webui

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/i18n"
)

// rankFixture093 has May 2024 followed by an April with the opposite track order.
// Track 4 is heard in May only; the fixed clock sits on 20 May.
func rankFixture093(t *testing.T) *sqlite.Sqlite {
	t.Helper()
	s := pageStore(t)
	at := func(month time.Month, day int) int64 {
		return time.Date(2024, month, day, 12, 0, 0, 0, time.UTC).Unix()
	}
	if err := s.Exec(`DELETE FROM listens;
 INSERT INTO tracks(id,release_id,duration) VALUES(4,1,180);
 INSERT INTO track_aliases VALUES(4,'Fresh Track','User',1);
 INSERT INTO artist_tracks VALUES(1,4,1)`); err != nil {
		t.Fatal(err)
	}
	insert := func(track, count int, month time.Month, day int) {
		for i := range count {
			if err := s.Exec(`INSERT INTO listens(profile_id,track_id,listened_at) VALUES(1,?,?)`, track, at(month, day)+int64(track*100+i)); err != nil {
				t.Fatal(err)
			}
		}
	}
	insert(2, 3, time.April, 10)
	insert(1, 1, time.April, 10)
	// After the 20th: outside the same-stage comparison for a running May.
	insert(1, 9, time.April, 25)
	insert(1, 3, time.May, 15)
	insert(2, 2, time.May, 15)
	insert(4, 1, time.May, 15)
	return s
}

func rankHandler093(t *testing.T, store ReadStore, now time.Time) *Pages {
	t.Helper()
	catalog, err := i18n.Load("../../langs")
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewHandler(store, Options{Languages: catalog, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// TestRankingComparisonHTML093 covers direction text, screen reader sentences,
// the same-stage rule, pagination, Home and the selections that never compare.
func TestRankingComparisonHTML093(t *testing.T) {
	s := rankFixture093(t)
	h := rankHandler093(t, s, time.Date(2024, 5, 20, 12, 0, 0, 0, time.UTC))
	body := func(path string) string {
		t.Helper()
		w := pageRequest(h, path)
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	contains := func(path string, wanted ...string) {
		t.Helper()
		page := body(path)
		for _, want := range wanted {
			if !strings.Contains(page, want) {
				t.Errorf("%s: missing %q", path, want)
			}
		}
	}
	// Up to 20 April the order was track 2 then track 1, so they swap places.
	contains("/alpha/chart/top/tracks?year=2024&month=5&tz=UTC",
		`<span aria-hidden="true">↑ Up 1</span>`, `<span class="sr-only">Up 1 place since the previous period</span>`,
		`<span aria-hidden="true">↓ Down 1</span>`, `<span aria-hidden="true">New</span>`,
		"New: not played in the previous period", "Compared with", "same stage as now")
	// Pagination keeps comparing against the whole previous ranking.
	page := body("/alpha/chart/top/tracks?year=2024&month=5&tz=UTC&limit=1&page=2")
	if !strings.Contains(page, "↓ Down 1") || strings.Contains(page, "↑ Up 1") {
		t.Error("second page lost its previous position")
	}
	contains("/alpha/chart/top/artists?year=2024&month=5&tz=UTC", `<span aria-hidden="true">Same</span>`, "Same position as in the previous period")
	contains("/alpha/chart/top/albums?year=2024&month=5&tz=UTC", `class="rank-change rank-change-same"`)
	// The rolling month and the Home track list compare too.
	contains("/alpha/chart/top/tracks?period=month&tz=UTC", `class="rank-change rank-change-`, "Compared with")
	contains("/alpha?period=month&tz=UTC", `class="rank-change rank-change-`, "Compared with")
	for _, path := range []string{
		"/alpha/chart/top/tracks?tz=UTC",
		"/alpha/chart/top/tracks?period=all_time&tz=UTC",
		"/alpha/chart/top/tracks?from=1713000000&tz=UTC",
		// March has no plays, so April has nothing to compare with.
		"/alpha/chart/top/tracks?year=2024&month=4&tz=UTC",
		"/alpha/chart/top/tracks?year=2025&tz=UTC",
		"/alpha/chart/top/genres?year=2024&month=5&tz=UTC",
		"/alpha?period=all_time&tz=UTC",
	} {
		if page := body(path); strings.Contains(page, "rank-change") || strings.Contains(page, "rank-comparison") {
			t.Errorf("%s: unexpected comparison", path)
		}
	}
}

// TestRankingComparisonPortuguese093 checks the localized labels and plurals, a
// finished period, and the English fallback used without a catalog.
func TestRankingComparisonPortuguese093(t *testing.T) {
	s := rankFixture093(t)
	page := func(now time.Time) string {
		t.Helper()
		r := httptest.NewRequest("GET", "/alpha/chart/top/tracks?year=2024&month=5&tz=UTC", nil)
		r.AddCookie(&http.Cookie{Name: "tunetrail_language", Value: "pt-BR"})
		w := httptest.NewRecorder()
		rankHandler093(t, s, now).ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("status %d", w.Code)
		}
		return w.Body.String()
	}
	running := page(time.Date(2024, 5, 20, 12, 0, 0, 0, time.UTC))
	for _, want := range []string{"↓ Caiu 1", "↑ Subiu 1", ">Novo</span>", "Caiu 1 posição em relação ao período anterior", "Subiu 1 posição em relação ao período anterior", "Novo: não ouvido no período anterior", "Comparado com", "mesmo trecho até agora"} {
		if !strings.Contains(running, want) {
			t.Errorf("missing %q", want)
		}
	}
	// All of April counts for a finished May, where the first two keep their places.
	finished := page(time.Date(2024, 6, 2, 0, 0, 0, 0, time.UTC))
	if !strings.Contains(finished, ">Igual</span>") || strings.Contains(finished, "mesmo trecho") || strings.Contains(finished, "Subiu") {
		t.Error("finished month compared as running")
	}
	if got := rankChange(nil, 1, 3, true); got.Label != "Up 2 places since the previous period" || got.Text != "Up 2" {
		t.Fatalf("fallback: %+v", got)
	}
}

// brokenPositions093 fails only the previous-period lookup.
type brokenPositions093 struct{ *sqlite.Sqlite }

func (brokenPositions093) RankPositions(context.Context, string, db.GetItemsOpts, []int32) (db.RankPositions, error) {
	return db.RankPositions{}, errors.New("lookup failed")
}

// TestRankingComparisonFailureKeepsRanking093 treats the comparison as optional.
func TestRankingComparisonFailureKeepsRanking093(t *testing.T) {
	h := rankHandler093(t, brokenPositions093{rankFixture093(t)}, time.Date(2024, 5, 20, 12, 0, 0, 0, time.UTC))
	w := pageRequest(h, "/alpha/chart/top/tracks?year=2024&month=5&tz=UTC")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Alpha Track") || strings.Contains(w.Body.String(), "rank-change") {
		t.Fatalf("status %d", w.Code)
	}
}
