package webui

import (
	"bytes"
	"context"
	"errors"
	"image/png"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
)

// extrasStore367 is pageStore plus testdata/extras367.sql. Its base listens stay in 2026, the year
// these tests assert, whatever the current date is.
func extrasStore367(t *testing.T) *sqlite.Sqlite {
	t.Helper()
	s := pageStoreAt(t, "", time.Date(2026, 12, 9, 11, 0, 0, 0, time.UTC))
	sql, err := os.ReadFile("../../testdata/extras367.sql")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Exec(string(sql)); err != nil {
		t.Fatal(err)
	}
	return s
}

var extraImage = regexp.MustCompile(`<img src="([^"]*card=(?:genres|phases|countries)[^"]*)" alt="([^"]*)"`)

// TestShareExtras367 checks the Extras block: its place after the rewind cards, the alt
// text with the card data, the 404 of a direct link without data and the monthly rule.
func TestShareExtras367(t *testing.T) {
	h := shareHandler(t, extrasStore367(t))
	yearly := pageRequest(h, "/alpha/rewind/share?year=2026&tz=UTC").Body.String()
	extrasAt := strings.Index(yearly, `id="share-extras-title"`)
	if extrasAt < 0 || extrasAt < strings.Index(yearly, "card=annual") {
		t.Fatal("the Extras block must follow the rewind cards")
	}
	found := extraImage.FindAllStringSubmatch(yearly, -1)
	if len(found) != 3 {
		t.Fatalf("yearly extras: %v", found)
	}
	for i, want := range []string{"Brazilian", "Shared Artist (Jan 26–Mar 26, 27 plays); Second Artist (Apr 26–Jun 26", "Brazil 33 plays, Jamaica 30 plays. 100%"} {
		if !strings.Contains(found[i][2], want) {
			t.Errorf("alt %d = %q, want %q", i, found[i][2], want)
		}
		image := pageRequest(h, strings.ReplaceAll(found[i][1], "&amp;", "&"))
		config, err := png.DecodeConfig(bytes.NewReader(image.Body.Bytes()))
		if image.Code != 200 || err != nil || config.Width != 1080 {
			t.Fatalf("%s: %d %v", found[i][1], image.Code, err)
		}
	}
	for _, link := range []string{`href="/alpha/chart/top/genres?period=year&amp;year=2026"`, `href="/alpha/obsessions?period=year&amp;year=2026"`} {
		if !strings.Contains(yearly, link) {
			t.Errorf("missing page link %s", link)
		}
	}
	// A single month never offers the genre flow; its phases state the real count.
	monthly := pageRequest(h, "/alpha/rewind/share?year=2026&month=2&tz=UTC").Body.String()
	if strings.Contains(monthly, "card=genres") || !strings.Contains(monthly, "card=countries") {
		t.Error("monthly extras: genres must be absent, origins present")
	}
	if !strings.Contains(monthly, "Phases need listens in at least 3 periods; this one has 2.") {
		t.Error("monthly phases reason missing")
	}
	// A direct link to a period without data answers 404, never an empty PNG.
	if w := pageRequest(h, "/beta/rewind/card.png?card=genres&year=2026&tz=UTC"); w.Code != 404 {
		t.Fatalf("empty extra card: %d", w.Code)
	}
}

// TestExtraPages367 checks the genre flow and the origins map on the rankings and the
// phases page, with the real numbers when the period cannot fill them.
func TestExtraPages367(t *testing.T) {
	h, err := NewHandler(extrasStore367(t), Options{Now: func() time.Time { return time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC) }})
	if err != nil {
		t.Fatal(err)
	}
	genres := pageRequest(h, "/alpha/chart/top/genres?period=year&year=2026&tz=UTC").Body.String()
	for _, want := range []string{`class="genre-flow-plot"`, `<desc id="genre-flow-desc">Genre families by month, Jan 26 to Dec 26: Brazilian 52%, Pop 24%, Rock 24%.`, `class="flow-band flow-band-0"`, "<summary>Table</summary>"} {
		if !strings.Contains(genres, want) {
			t.Errorf("genres page: missing %q", want)
		}
	}
	if strings.Index(genres, "genre-flow-plot") < strings.Index(genres, "metadata-graph") {
		t.Error("the list stays first")
	}
	short := pageRequest(h, "/alpha/chart/top/genres?period=month&year=2026&month=2&tz=UTC").Body.String()
	if !strings.Contains(short, "The flow needs genres in at least 3 months; this period has 1.") {
		t.Error("short period reason missing")
	}
	countries := pageRequest(h, "/alpha/chart/top/countries?period=year&year=2026&tz=UTC").Body.String()
	for _, want := range []string{`class="origins-plot"`, `<title>Brazil · 33 plays</title>`, "Not on the map: Jamaica."} {
		if !strings.Contains(countries, want) {
			t.Errorf("countries page: missing %q", want)
		}
	}
	artists := pageRequest(h, "/alpha/chart/top/artists?period=year&year=2026&tz=UTC").Body.String()
	if !strings.Contains(artists, `href="/alpha/obsessions?tz=UTC&amp;year=2026"`) {
		t.Error("artists ranking must link to the phases page")
	}
	if !IsPage("/alpha/obsessions") {
		t.Fatal("the phases page must be dispatched to Go")
	}
	page := pageRequest(h, "/alpha/obsessions?period=year&year=2026&tz=UTC")
	body := page.Body.String()
	if page.Code != 200 || !strings.Contains(body, `class="obsession-block`) || !strings.Contains(body, "Longest phase:") {
		t.Fatalf("obsessions page: %d", page.Code)
	}
	if strings.Contains(body, "Exclusive Beta Track") {
		t.Error("profile scope leaked")
	}
	if w := pageRequest(h, "/nobody/obsessions"); w.Code != 404 {
		t.Errorf("unknown profile: %d", w.Code)
	}
}

// TestExtrasUndated367 keeps an undated listen from stretching all time back to 1970.
func TestExtrasUndated367(t *testing.T) {
	s := extrasStore367(t)
	if err := s.Exec(`INSERT INTO listens(profile_id,track_id,listened_at) VALUES(1,1,0)`); err != nil {
		t.Fatal(err)
	}
	h := shareHandler(t, s)
	genres := pageRequest(h, "/alpha/chart/top/genres?period=all_time&tz=UTC").Body.String()
	if !strings.Contains(genres, "Genre families by month, Jan 26 to Dec 26") {
		t.Error("the flow must start at the first dated listen")
	}
	phases := pageRequest(h, "/alpha/obsessions?period=all_time&tz=UTC").Body.String()
	if !strings.Contains(phases, "Longest phase: Shared Artist, Jan 26–Mar 26") {
		t.Error("the phases must stay monthly and start in 2026")
	}
}

// TestExtrasMetadataOff367 answers a direct link to a metadata card with 404.
func TestExtrasMetadataOff367(t *testing.T) {
	h, err := NewHandler(extrasStore367(t), Options{
		Now:               func() time.Time { return time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC) },
		EnrichmentEnabled: func(context.Context) (bool, error) { return false, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	for kind, want := range map[string]int{"genres": 404, "countries": 404, "phases": 200} {
		if w := pageRequest(h, "/alpha/rewind/card.png?card="+kind+"&year=2026&tz=UTC"); w.Code != want {
			t.Errorf("%s: %d, want %d", kind, w.Code, want)
		}
	}
}

// brokenExtras367 is a store whose extra readers fail.
type brokenExtras367 struct{ *sqlite.Sqlite }

func (brokenExtras367) RewindGenreListens(context.Context, db.Timeframe) (*db.GenreListens, error) {
	return nil, errors.New("broken")
}

func (brokenExtras367) RewindArtistListens(context.Context, db.Timeframe) ([]db.ArtistListen, error) {
	return nil, errors.New("broken")
}

// TestExtrasReadFailure367 keeps the rewind cards and the ranking when an extra read fails.
func TestExtrasReadFailure367(t *testing.T) {
	h, err := NewHandler(brokenExtras367{extrasStore367(t)}, Options{Now: func() time.Time { return time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC) }})
	if err != nil {
		t.Fatal(err)
	}
	share := pageRequest(h, "/alpha/rewind/share?year=2026&tz=UTC")
	if share.Code != 200 || !strings.Contains(share.Body.String(), "card=annual") || strings.Contains(share.Body.String(), "share-extras-title") {
		t.Errorf("share page: %d", share.Code)
	}
	genres := pageRequest(h, "/alpha/chart/top/genres?period=year&year=2026&tz=UTC")
	if genres.Code != 200 || !strings.Contains(genres.Body.String(), "metadata-graph") || strings.Contains(genres.Body.String(), "genre-flow") {
		t.Errorf("genres page: %d", genres.Code)
	}
}

// TestExtrasBothSets367 keeps the extras in the original set only, with the format and
// name choices carried by both sets (ISSUE-366 recut set).
func TestExtrasBothSets367(t *testing.T) {
	h := shareHandler(t, extrasStore367(t))
	const choice = "/alpha/rewind/share?year=2026&tz=UTC&format=stories&name=1"
	original := pageRequest(h, choice).Body.String()
	found := extraImage.FindAllStringSubmatch(original, -1)
	if len(found) != 3 {
		t.Fatalf("original set extras: %v", found)
	}
	for _, m := range found {
		if !strings.Contains(m[1], "format=stories") || !strings.Contains(m[1], "name=1") {
			t.Errorf("extra card lost the choices: %s", m[1])
		}
		image := pageRequest(h, strings.ReplaceAll(m[1], "&amp;", "&"))
		config, err := png.DecodeConfig(bytes.NewReader(image.Body.Bytes()))
		if image.Code != 200 || err != nil || config.Height != 1920 {
			t.Fatalf("%s: %d %v", m[1], image.Code, err)
		}
	}
	recut := pageRequest(h, choice+"&set=recut").Body.String()
	if strings.Contains(recut, "share-extras-title") || extraImage.MatchString(recut) {
		t.Error("the recut set must not list the extras")
	}
	if !strings.Contains(recut, "card=poster") || !strings.Contains(recut, "format=stories") {
		t.Error("recut set missing")
	}
	// The set belongs to the page: an image link refuses it.
	if w := pageRequest(h, "/alpha/rewind/card.png?card=phases&year=2026&tz=UTC&set=recut"); w.Code != 400 {
		t.Errorf("set on an image: %d", w.Code)
	}
}
