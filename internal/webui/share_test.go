package webui

import (
	"bytes"
	"context"
	"crypto/sha256"
	"html"
	"image/png"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/ebrgr/tunetrail/internal/testfixtures"
)

// shareStore has six alpha listens in May 2026, two beta ones and one in the open month.
func shareStore(t *testing.T) *sqlite.Sqlite {
	t.Helper()
	s := pageStore(t)
	at := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	for i := range 6 {
		testfixtures.OccurrenceListen(t, s, db.SaveListenOpts{ProfileID: 1, TrackID: int32(1 + i%2), Time: at.Add(time.Duration(i) * time.Hour)})
	}
	for i := range 2 {
		testfixtures.OccurrenceListen(t, s, db.SaveListenOpts{ProfileID: 2, TrackID: 1, Time: at.Add(time.Duration(i) * time.Hour)})
	}
	return s
}

func shareHandler(t *testing.T, s *sqlite.Sqlite) *Pages {
	t.Helper()
	h, err := NewHandler(s, Options{Now: func() time.Time { return time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC) }})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

var shareImage = regexp.MustCompile(`<img src="([^"]*card\.png[^"]*)"`)
var shareDownload = regexp.MustCompile(`class="share-download" href="([^"]*)"`)

func links(re *regexp.Regexp, body string) []string {
	out := []string{}
	for _, m := range re.FindAllStringSubmatch(body, -1) {
		out = append(out, html.UnescapeString(m[1]))
	}
	return out
}

func TestSharePage099(t *testing.T) {
	h := shareHandler(t, shareStore(t))
	if !IsPage("/alpha/rewind/share") || !IsPage("/alpha/rewind/card.png") {
		t.Fatal("share routes must be dispatched to Go")
	}
	rewind := pageRequest(h, "/alpha/rewind?year=2026&month=5&tz=UTC&show_time=1").Body.String()
	if !strings.Contains(rewind, `href="/alpha/rewind/share?month=5&amp;show_time=1&amp;tz=UTC&amp;year=2026" data-card-theme`) {
		t.Fatal("share entry missing")
	}
	if strings.Contains(pageRequest(h, "/empty/rewind?year=2026&month=5&tz=UTC").Body.String(), "rewind/share") {
		t.Fatal("an empty period has nothing to share")
	}
	monthly := pageRequest(h, "/alpha/rewind/share?year=2026&month=5&tz=UTC").Body.String()
	images, downloads := links(shareImage, monthly), links(shareDownload, monthly)
	if len(images) != 3 || len(downloads) != 3 {
		t.Fatalf("monthly page needs three images: %v", images)
	}
	for i, kind := range []string{"card=top5", "card=month", "card=annual"} {
		if !strings.Contains(images[i], kind) || !strings.Contains(downloads[i], "download=1") {
			t.Errorf("card %d: %s %s", i, images[i], downloads[i])
		}
		preview := pageRequest(h, images[i])
		download := pageRequest(h, downloads[i])
		if preview.Code != 200 || preview.Header().Get("Content-Type") != "image/png" || preview.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("%s: %d %v %s", images[i], preview.Code, preview.Header(), preview.Body.String())
		}
		if !bytes.Equal(preview.Body.Bytes(), download.Body.Bytes()) {
			t.Errorf("preview and download differ: %s", images[i])
		}
		if !strings.HasPrefix(download.Header().Get("Content-Disposition"), `attachment; filename="tunetrail-`) || strings.Contains(download.Header().Get("Content-Disposition"), "alpha") {
			t.Errorf("disposition: %s", download.Header().Get("Content-Disposition"))
		}
		config, err := png.DecodeConfig(bytes.NewReader(preview.Body.Bytes()))
		if err != nil || config.Width != 1080 || config.Height != 1350 {
			t.Fatal(config, err)
		}
	}
	// The name is a checkbox of a GET form that keeps the selection.
	named := pageRequest(h, "/alpha/rewind/share?year=2026&month=5&tz=UTC&format=stories&name=1").Body.String()
	for _, want := range []string{`name="name" value="1" checked`, `name="year" value="2026"`, `name="month" value="5"`, `name="format" value="stories"`} {
		if !strings.Contains(named, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(monthly, " checked") || strings.Contains(monthly, `type="hidden" name="name"`) {
		t.Error("the name must be unchecked by default")
	}
	// A yearly selection shows only the annual model.
	yearly := pageRequest(h, "/alpha/rewind/share?year=2026&tz=UTC&format=stories&theme=pearl").Body.String()
	images = links(shareImage, yearly)
	if len(images) != 1 || !strings.Contains(images[0], "card=annual") || !strings.Contains(images[0], "format=stories") || !strings.Contains(images[0], "theme=pearl") || strings.Contains(images[0], "month=") {
		t.Fatalf("yearly: %v", images)
	}
	stories := pageRequest(h, images[0])
	if config, err := png.DecodeConfig(bytes.NewReader(stories.Body.Bytes())); err != nil || config.Height != 1920 {
		t.Fatal(config, err)
	}
	if bytes.Equal(stories.Body.Bytes(), pageRequest(h, strings.Replace(images[0], "theme=pearl", "theme=yuu", 1)).Body.Bytes()) {
		t.Error("theme ignored")
	}
}

// The page asks for three images at once: none of them may be refused.
func TestShareConcurrentImages099(t *testing.T) {
	h := shareHandler(t, shareStore(t))
	images := links(shareImage, pageRequest(h, "/alpha/rewind/share?year=2026&month=5&tz=UTC").Body.String())
	var wg sync.WaitGroup
	for _, path := range images {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if w := pageRequest(h, path); w.Code != 200 {
				t.Errorf("%s: %d %s", path, w.Code, w.Body.String())
			}
		}()
	}
	wg.Wait()
}

// Below five plays there is a translated message and no image, per period.
func TestShareMinimumPlays099(t *testing.T) {
	h := shareHandler(t, shareStore(t))
	body := pageRequest(h, "/beta/rewind/share?year=2026&month=5&tz=UTC").Body.String()
	if len(links(shareImage, body)) != 0 || !strings.Contains(body, "Not enough plays") {
		t.Fatal("beta has two plays and no card")
	}
	if w := pageRequest(h, "/beta/rewind/card.png?card=top5&year=2026&month=5&tz=UTC"); w.Code != 404 || !strings.Contains(w.Body.String(), "Not enough plays") {
		t.Fatal(w.Code, w.Body.String())
	}
	// The year of an almost empty month still has its own card.
	body = pageRequest(h, "/alpha/rewind/share?year=2026&month=4&tz=UTC").Body.String()
	if images := links(shareImage, body); len(images) != 1 || !strings.Contains(images[0], "card=annual") {
		t.Fatalf("april: %v", images)
	}
}

func TestSharePrivacy099(t *testing.T) {
	s := shareStore(t)
	h := shareHandler(t, s)
	path := "/alpha/rewind/card.png?card=month&year=2026&month=5&tz=UTC"
	hidden, shown := pageRequest(h, path).Body.Bytes(), pageRequest(h, path+"&name=1").Body.Bytes()
	if bytes.Equal(hidden, shown) {
		t.Fatal("opting in must draw the name")
	}
	if err := s.Exec(`UPDATE listening_profiles SET display_name='Outro Nome Qualquer' WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(hidden, pageRequest(h, path).Body.Bytes()) {
		t.Fatal("a hidden name must not affect the image")
	}
	// Authorization is checked again by the image route, not only by the page.
	if err := s.Exec(`UPDATE listening_profiles SET require_login=1 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{path, path + "&download=1", "/alpha/rewind/share?year=2026&month=5"} {
		w := pageRequest(h, p)
		if w.Code != http.StatusNotFound || w.Header().Get("Content-Type") == "image/png" {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
}

// A listen that arrives after the preview does not change what is downloaded.
func TestShareFrozenClock099(t *testing.T) {
	s := shareStore(t)
	clock := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	h, err := NewHandler(s, Options{Now: func() time.Time { return clock }})
	if err != nil {
		t.Fatal(err)
	}
	images := links(shareImage, pageRequest(h, "/alpha/rewind/share?year=2026&tz=UTC").Body.String())
	if len(images) != 1 || !strings.Contains(images[0], "at=") {
		t.Fatal(images)
	}
	before := sha256.Sum256(pageRequest(h, images[0]).Body.Bytes())
	testfixtures.OccurrenceListen(t, s, db.SaveListenOpts{ProfileID: 1, TrackID: 2, Time: clock.Add(time.Minute)})
	clock = clock.Add(time.Hour)
	if before != sha256.Sum256(pageRequest(h, images[0]+"&download=1").Body.Bytes()) {
		t.Fatal("download differs from the preview")
	}
}

func TestShareRejectsBadRequests099(t *testing.T) {
	h := shareHandler(t, shareStore(t))
	for _, path := range []string{
		"/alpha/rewind/share?card=top5", "/alpha/rewind/share?format=a4", "/alpha/rewind/share?name=0", "/alpha/rewind/share?at=1",
		"/alpha/rewind/share?year=2027", "/alpha/rewind/share?unknown=1",
		"/alpha/rewind/card.png?year=2026", "/alpha/rewind/card.png?card=other&year=2026",
		"/alpha/rewind/card.png?card=top5&year=2025", "/alpha/rewind/card.png?card=annual&year=2026&at=99999999999",
		"/alpha/rewind/card.png?card=annual&year=2026&at=1000",
	} {
		if w := pageRequest(h, path); w.Code != 400 {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/alpha/rewind/card.png?card=month&year=2026&month=5&tz=UTC", nil).WithContext(ctx))
	if w.Code == 200 {
		t.Fatal("a cancelled request must not produce an image")
	}
}

func TestShareLocalized099(t *testing.T) {
	catalog, err := i18n.Load("../../langs")
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewHandler(shareStore(t), Options{Languages: catalog, Now: func() time.Time { return time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC) }})
	if err != nil {
		t.Fatal(err)
	}
	request := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("Accept-Language", "pt-BR")
		h.ServeHTTP(w, r)
		return w
	}
	body := request("/alpha/rewind/share?year=2026&month=5&tz=UTC").Body.String()
	for _, text := range []string{"Compartilhar", "Baixar PNG", "Mais ouvidos no mês", "Retrospectiva anual", "Mostrar o nome do perfil"} {
		if !strings.Contains(body, text) {
			t.Errorf("missing %q", text)
		}
	}
	for _, path := range links(shareImage, body) {
		english := pageRequest(h, path)
		if w := request(path); w.Code != 200 || bytes.Equal(w.Body.Bytes(), english.Body.Bytes()) {
			t.Errorf("%s must be localized: %d", path, w.Code)
		}
	}
}
