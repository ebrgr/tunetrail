package webui

import (
	"bytes"
	"image/png"
	"regexp"
	"strings"
	"testing"

	"github.com/ebrgr/tunetrail/internal/card"
)

var shareAlt = regexp.MustCompile(`<img src="[^"]*card\.png[^"]*" alt="([^"]*)"`)

// The recut set is a separate view of the share page: alpha has two artists and one
// album, so only the poster and the track can be built; the others are not offered.
func TestShareRecutSet366(t *testing.T) {
	h := shareHandler(t, shareStore(t))
	page := pageRequest(h, "/alpha/rewind/share?year=2026&month=5&tz=UTC").Body.String()
	if !strings.Contains(page, `set=recut`) || len(links(shareImage, page)) != 3 {
		t.Fatal("the default set keeps its three cards and links the recut set")
	}
	recut := pageRequest(h, "/alpha/rewind/share?year=2026&month=5&tz=UTC&set=recut").Body.String()
	images := links(shareImage, recut)
	if len(images) != 2 || !strings.Contains(images[0], "card=poster") || !strings.Contains(images[1], "card=track") {
		t.Fatalf("recut: %v", images)
	}
	for _, image := range images {
		if strings.Contains(image, "month=") || strings.Contains(image, "set=") {
			t.Errorf("a yearly card drops the month and the set: %s", image)
		}
		w := pageRequest(h, image)
		if config, err := png.DecodeConfig(bytes.NewReader(w.Body.Bytes())); w.Code != 200 || err != nil || config.Width != 1080 {
			t.Fatalf("%s: %d %v", image, w.Code, err)
		}
	}
	alts := links(shareAlt, recut)
	if len(alts) != 2 || !strings.Contains(alts[1], "Alpha Track") || !strings.Contains(alts[1], "TuneTrail · 2026") {
		t.Fatalf("the alt must carry the card data: %q", alts)
	}
	for _, kind := range []string{"records", "five", "collage"} {
		if w := pageRequest(h, "/alpha/rewind/card.png?card="+kind+"&year=2026&tz=UTC"); w.Code != 404 {
			t.Errorf("%s without enough data: %d", kind, w.Code)
		}
	}
	if w := pageRequest(h, "/alpha/rewind/card.png?card=poster&year=2026&tz=UTC&set=recut"); w.Code != 400 {
		t.Errorf("set is a page option only: %d", w.Code)
	}
}

func TestListeningPersona366(t *testing.T) {
	for _, c := range []struct {
		top5, plays int64
		want        string
	}{{60, 100, "devoted"}, {59, 100, "balanced"}, {35, 100, "balanced"}, {34, 100, "explorer"}, {0, 0, "balanced"}} {
		if got := listeningPersona(c.top5, c.plays); got != c.want {
			t.Errorf("%d/%d: %s, want %s", c.top5, c.plays, got, c.want)
		}
	}
}

func TestCollageSide366(t *testing.T) {
	for covers, want := range map[int]int{0: 0, 8: 0, 9: 3, 15: 3, 16: 4, 24: 4, 25: 5, 40: 5} {
		if got := collageSide(covers); got != want {
			t.Errorf("%d covers: %d, want %d", covers, got, want)
		}
	}
}

func TestCardAlt366(t *testing.T) {
	spec := card.Spec{Kind: card.KindPoster, Kicker: "TuneTrail · 2026", Period: "2026", Recut: &card.Recut{Big: "4.140", BigLabel: "minutes", MinutesPrefix: "≈"}}
	if alt := cardAlt(spec); strings.Contains(alt, "4.140") {
		t.Fatalf("hidden minutes must not be in the alt: %s", alt)
	}
	spec.Recut.ShowMinutes = true
	if alt := cardAlt(spec); !strings.Contains(alt, "≈4.140 minutes") {
		t.Fatalf("alt: %s", alt)
	}
}
