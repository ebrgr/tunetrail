package coveraccent

import (
	"encoding/json"
	"image"
	"image/color"
	"math"
	"os"
	"path/filepath"
	"testing"
)

// shape paints one flat shape of a fictional 100x100 cover (the covers of mockup 1).
type shape struct {
	kind    string // rect, circle or poly
	v       []float64
	r, g, b uint8
}

func paint(shapes []shape) image.Image {
	img := image.NewNRGBA(image.Rect(0, 0, 200, 200))
	for y := range 200 {
		for x := range 200 {
			fx, fy := float64(x)/2+0.25, float64(y)/2+0.25
			for _, s := range shapes {
				if inside(s, fx, fy) {
					img.SetNRGBA(x, y, color.NRGBA{s.r, s.g, s.b, 255})
				}
			}
		}
	}
	return img
}

func inside(s shape, x, y float64) bool {
	v := s.v
	switch s.kind {
	case "rect":
		return x >= v[0] && x < v[0]+v[2] && y >= v[1] && y < v[1]+v[3]
	case "circle":
		return math.Hypot(x-v[0], y-v[1]) <= v[2]
	}
	in := false
	for i, j := 0, len(v)/2-1; i < len(v)/2; j, i = i, i+1 {
		xi, yi, xj, yj := v[2*i], v[2*i+1], v[2*j], v[2*j+1]
		if (yi > y) != (yj > y) && x < (xj-xi)*(y-yi)/(yj-yi)+xi {
			in = !in
		}
	}
	return in
}

var covers = map[string][]shape{
	"tide": {{"rect", []float64{0, 0, 100, 100}, 0x0f, 0x2a, 0x3a}, {"circle", []float64{50, 62, 34}, 0x1f, 0xa5, 0xa0},
		{"circle", []float64{50, 62, 17}, 0x0f, 0x2a, 0x3a}, {"rect", []float64{0, 80, 100, 20}, 0x1b, 0x6f, 0x8a}, {"circle", []float64{76, 22, 9}, 0xf2, 0xc1, 0x4e}},
	"neon": {{"rect", []float64{0, 0, 100, 100}, 0x1a, 0x0b, 0x2e}, {"poly", []float64{50, 12, 88, 82, 12, 82}, 0xd6, 0x33, 0x8f},
		{"poly", []float64{50, 36, 70, 72, 30, 72}, 0x1a, 0x0b, 0x2e}, {"circle", []float64{20, 22, 8}, 0x7a, 0x4d, 0xff}},
	"rust": {{"rect", []float64{0, 0, 100, 100}, 0xc8, 0x56, 0x1f}, {"rect", []float64{10, 10, 80, 80}, 0x8f, 0x34, 0x10},
		{"rect", []float64{10, 62, 80, 10}, 0xf0, 0xb2, 0x7a}, {"circle", []float64{50, 38, 20}, 0x2b, 0x14, 0x08}},
	"grey": {{"rect", []float64{0, 0, 100, 100}, 0xb9, 0xb7, 0xb3}, {"rect", []float64{22, 22, 56, 56}, 0x8d, 0x8b, 0x88}, {"circle", []float64{50, 50, 14}, 0xd3, 0xd1, 0xcd}},
}

func hueDistance(a, b float64) float64 { d := math.Abs(a - b); return math.Min(d, 360-d) }

// TestExtract366 checks the leading hue of each fictional cover and the neutral fallback.
func TestExtract366(t *testing.T) {
	for name, want := range map[string]float64{"tide": 190, "neon": 351, "rust": 41} {
		p, ok := Extract(paint(covers[name]))
		if !ok {
			t.Fatalf("%s: no colour", name)
		}
		if d := hueDistance(p[0].H, want); d > 12 {
			t.Errorf("%s: leading hue %.1f, want about %.0f", name, p[0].H, want)
		}
		for i, c := range p {
			if c.L < clampLowL || c.L > clampHighL || c.C < clampLowC || c.C > clampHighC {
				t.Errorf("%s colour %d out of the clamp: %+v", name, i, c)
			}
		}
	}
	if _, ok := Extract(paint(covers["grey"])); ok {
		t.Fatal("a grey cover must have no accent")
	}
	// The dark background of "neon" must not beat the magenta artwork (L < 0.30 cut).
	if p, _ := Extract(paint(covers["neon"])); hueDistance(p[0].H, 300) < 25 {
		t.Fatalf("the dark background won: %+v", p[0])
	}
}

func TestEncodeDecode366(t *testing.T) {
	p, _ := Extract(paint(covers["rust"]))
	got, ok, err := Decode(Encode(p, true))
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	for i := range p {
		if math.Abs(got[i].H-p[i].H) > 0.01 || math.Abs(got[i].L-p[i].L) > 0.0001 {
			t.Fatalf("round trip %d: %+v != %+v", i, got[i], p[i])
		}
	}
	if _, ok, err := Decode(Encode(Palette{}, false)); ok || err != nil {
		t.Fatal("none marker", ok, err)
	}
	for _, bad := range []string{"", "1 2", "0.5 0.1 400;0.5 0.1 1;0.5 0.1 1", "x;y;z"} {
		if _, _, err := Decode(bad); err == nil {
			t.Errorf("%q decoded", bad)
		}
	}
}

// TestContrastEveryTheme366 solves the three covers for every shipped theme: whenever a
// theme gets an accent, all the contrast floors hold, including theme text on the tint.
func TestContrastEveryTheme366(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "assets", "themes", "palettes.json"))
	if err != nil {
		t.Fatal(err)
	}
	var themes map[string]map[string]string
	if err := json.Unmarshal(data, &themes); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"tide", "neon", "rust"} {
		p, _ := Extract(paint(covers[name]))
		for theme, tok := range themes {
			c, ok := For(p, Theme{tok["bg"], tok["bgSecondary"], tok["fg"], tok["fgSecondary"]})
			if !ok {
				if theme == "pearl" || theme == "yuu" {
					t.Errorf("%s/%s: no accent", name, theme)
				}
				continue
			}
			check := func(what, a, b string, floor float64) {
				if r := Contrast(a, b); r < floor {
					t.Errorf("%s/%s %s: %.2f < %.1f", name, theme, what, r, floor)
				}
			}
			for _, f := range []string{c.Fill, c.Fill2, c.Fill3} {
				check("fill", f, tok["bg"], FillContrast)
			}
			check("text on tint", c.Text, c.Tint, TextContrast)
			check("label on bg", c.Label, tok["bg"], TextContrast)
			if (theme == "pearl" || theme == "yuu") && c.Tint == tok["bgSecondary"] {
				t.Errorf("%s/%s: tint dropped", name, theme)
			}
			check("fg on tint", tok["fg"], c.Tint, TextContrast)
			check("fg-secondary on tint", tok["fgSecondary"], c.Tint, TextContrast)
			check("logo glyph", c.On, c.Fill, 3)
		}
	}
}
