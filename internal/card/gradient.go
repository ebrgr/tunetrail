package card

import (
	"image"
	"image/color"
	"math"
	"strconv"
)

// Background reproduces in Go the CSS gradient of the approved mockup (ISSUE-098)
// using only theme tokens. It paints the theme background and its three glows. Sizes are in canvas
// pixels: 1080x1350 (feed) or 1080x1920 (stories).
func Background(p Palette, w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	bg, primary, glowTop, glowRight := parseHex(p.Bg), parseHex(p.Primary), parseHex(p.PrimaryDim), parseHex(p.AccentDim)
	// CSS linear-gradient(160deg): direction and length of the gradient line.
	sin, cos := math.Sincos(160 * math.Pi / 180)
	dx, dy := sin, -cos
	length := math.Abs(float64(w)*dx) + math.Abs(float64(h)*dy)
	for y := range h {
		for x := range w {
			px, py := float64(x)+0.5, float64(y)+0.5
			c := [3]float64{float64(bg.R), float64(bg.G), float64(bg.B)}
			// Painted bottom to top, in the reverse order of the CSS list.
			t := ((px-float64(w)/2)*dx+(py-float64(h)/2)*dy)/length + 0.5
			blend(&c, primary, 0.07*fade(t, 0.42))
			blend(&c, glowRight, 0.16*fade(math.Hypot((px-1.04*float64(w))/760, (py-0.12*float64(h))/420), 0.70))
			blend(&c, glowTop, 0.22*fade(math.Hypot((px-0.12*float64(w))/900, (py+0.06*float64(h))/520), 0.70))
			img.SetRGBA(x, y, color.RGBA{uint8(c[0] + 0.5), uint8(c[1] + 0.5), uint8(c[2] + 0.5), 255})
		}
	}
	return img
}

// fade goes linearly from 1 at the start of the gradient to 0 at stop and beyond.
func fade(t, stop float64) float64 {
	return math.Max(0, math.Min(1, 1-t/stop))
}

// blend composes a color over the pixel with the given opacity.
func blend(dst *[3]float64, c color.RGBA, a float64) {
	for i, v := range [3]uint8{c.R, c.G, c.B} {
		dst[i] += (float64(v) - dst[i]) * a
	}
}

// parseHex reads "#rrggbb"; theme tokens are validated when the catalog loads.
func parseHex(s string) color.RGBA {
	if len(s) != 7 {
		return color.RGBA{A: 255}
	}
	n, _ := strconv.ParseUint(s[1:], 16, 32)
	return color.RGBA{uint8(n >> 16), uint8(n >> 8), uint8(n), 255} //nolint:gosec // each byte of the color is taken on purpose
}
