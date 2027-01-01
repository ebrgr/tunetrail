package webui

import (
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"os/exec"
	"strings"
	"testing"

	"github.com/ebrgr/tunetrail/internal/coveraccent"
)

func plainAccent(t *testing.T, c color.RGBA) coveraccent.Palette {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = c.R, c.G, c.B, c.A
	}
	p, ok := coveraccent.Extract(img)
	if !ok {
		t.Fatal("no accent for", c)
	}
	return p
}

// TestPlayingAccent366 sends nothing for a missing cover, and renders the attribute only
// when there is a colour.
func TestPlayingAccent366(t *testing.T) {
	if value := (&Pages{}).playingAccent(context.Background(), ""); value != "" {
		t.Fatal("no cover, no accent")
	}
	if got := strings.Count(accentColors(plainAccent(t, color.RGBA{40, 150, 170, 255})), ","); got != 2 {
		t.Fatal("expected three colours")
	}
	// The fixture covers have no colour.
	if body := pageRequest(shareHandler(t, shareStore(t)), "/alpha").Body.String(); strings.Contains(body, "data-accent") {
		t.Fatal("no cover colour keeps today's look")
	}
}

// TestCoverAccentScript391 runs cover-accent.js for every built-in theme and compares it
// with the Go solver, which carries the contrast guarantees.
func TestCoverAccentScript391(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	shareHandler(t, pageStore(t)) // loads the theme palettes

	type sample struct {
		Name, Colors string
		Theme        map[string]string
	}
	var samples []sample
	want := map[string]map[string]string{}
	covers := []color.RGBA{{40, 150, 170, 255}, {200, 40, 40, 255}, {240, 200, 30, 255},
		{30, 40, 190, 255}, {120, 200, 60, 255}, {150, 50, 160, 255}}
	for name, theme := range palettes {
		for i, c := range covers {
			p := plainAccent(t, c)
			id := fmt.Sprintf("%s/%d", name, i)
			samples = append(samples, sample{id, accentColors(p), map[string]string{
				"bg": theme["bg"], "bgSecondary": theme["bgSecondary"], "bgTertiary": theme["bgTertiary"],
				"fg": theme["fg"], "fgSecondary": theme["fgSecondary"]}})
			colors, ok := coveraccent.For(p, coveraccent.Theme{Bg: theme["bg"], BgSecondary: theme["bgSecondary"],
				Fg: theme["fg"], FgSecondary: theme["fgSecondary"]})
			if !ok {
				want[id] = nil
				continue
			}
			want[id] = map[string]string{"fill": colors.Fill, "fill-2": colors.Fill2, "text": colors.Text,
				"tint": colors.Tint, "border": coveraccent.Mix(colors.Fill, theme["bgTertiary"], 0.38)}
		}
	}
	input, err := json.Marshal(samples)
	if err != nil {
		t.Fatal(err)
	}
	const harness = `
const fs = require('fs'), vm = require('vm');
const context = {window: {}, document: {addEventListener() {}, querySelectorAll: () => []}};
vm.runInNewContext(fs.readFileSync('../../assets/js/cover-accent.js', 'utf8'), context);
const api = context.window.TuneTrailAccent, out = {};
for (const s of JSON.parse(fs.readFileSync(0, 'utf8')))
  out[s.Name] = api.colors(api.palette(s.Colors), s.Theme);
process.stdout.write(JSON.stringify(out));`
	command := exec.Command(node, "-e", harness)
	command.Stdin = strings.NewReader(string(input))
	output, err := command.Output()
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]map[string]string
	if err := json.Unmarshal(output, &got); err != nil {
		t.Fatal(err)
	}
	coloured := 0
	for id, expected := range want {
		if expected != nil {
			coloured++
		}
		if fmt.Sprint(got[id]) != fmt.Sprint(expected) {
			t.Errorf("%s: browser %v, Go %v", id, got[id], expected)
		}
	}
	t.Logf("%d themes, %d of %d samples coloured", len(palettes), coloured, len(want))
}
