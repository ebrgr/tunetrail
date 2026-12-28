package coveraccent

import (
	"fmt"
	"image"
	"math"
	"sort"
	"strings"

	"github.com/disintegration/imaging"
)

// Sampling and filtering limits of the extraction (ISSUE-366 study, mockup 1).
const (
	sampleSide  = 40
	hueBands    = 24
	minChroma   = 0.03 // greyer pixels carry no hue
	minLight    = 0.30 // darker pixels are usually the background (0.12 let dark backgrounds win)
	maxLight    = 0.95
	minSpacing  = 40.0 // degrees between picked hues
	minWeight   = 2.0  // summed chroma below this is a few stray pixels, not a colour
	clampLowL   = 0.60
	clampHighL  = 0.82
	clampLowC   = 0.08
	clampHighC  = 0.18
	paletteSize = 3
)

// Palette is the three accent colours of a cover, strongest first.
type Palette [paletteSize]OKLCH

// Extract returns the palette of a cover, and false when it has no viable colour
// (grey, black-and-white or nearly empty artwork).
func Extract(img image.Image) (Palette, bool) {
	small := imaging.Resize(img, sampleSide, sampleSide, imaging.Box)
	type band struct{ weight, l, c, h float64 }
	var bands [hueBands]band
	for y := range sampleSide {
		for x := range sampleSide {
			p := small.NRGBAAt(x, y)
			if p.A < 128 {
				continue
			}
			o := fromSRGB(p.R, p.G, p.B)
			if o.C < minChroma || o.L < minLight || o.L > maxLight {
				continue
			}
			b := &bands[min(hueBands-1, int(o.H/(360/hueBands)))]
			b.weight += o.C
			b.l += o.L * o.C
			b.c += o.C * o.C
			b.h += o.H * o.C
		}
	}
	ranked := make([]band, 0, hueBands)
	for _, b := range bands {
		if b.weight > 0 {
			ranked = append(ranked, band{b.weight, b.l / b.weight, b.c / b.weight, b.h / b.weight})
		}
	}
	sort.SliceStable(ranked, func(i, j int) bool { return ranked[i].weight > ranked[j].weight })
	if len(ranked) == 0 || ranked[0].weight < minWeight {
		return Palette{}, false
	}
	picked := []OKLCH{}
	for _, b := range ranked {
		if len(picked) == paletteSize {
			break
		}
		if b.weight < minWeight {
			break
		}
		close := false
		for _, p := range picked {
			d := math.Abs(p.H - b.h)
			close = close || math.Min(d, 360-d) < minSpacing
		}
		if !close {
			picked = append(picked, OKLCH{b.l, b.c, b.h})
		}
	}
	// A one-hue cover gets companions turned 32 degrees around the leading hue.
	for seed := picked[0]; len(picked) < paletteSize; {
		picked = append(picked, OKLCH{seed.L, seed.C, math.Mod(seed.H+32*float64(len(picked)), 360)})
	}
	var out Palette
	for i, p := range picked {
		out[i] = OKLCH{min(clampHighL, max(clampLowL, p.L)), min(clampHighC, max(clampLowC, p.C)), p.H}
	}
	return out, true
}

// noneMarker is stored for covers without a viable colour, so they are not decoded again.
const noneMarker = "none"

// Encode serializes the extraction result for the image cache.
func Encode(p Palette, ok bool) string {
	if !ok {
		return noneMarker
	}
	parts := make([]string, len(p))
	for i, c := range p {
		parts[i] = fmt.Sprintf("%.4f %.4f %.2f", c.L, c.C, c.H)
	}
	return strings.Join(parts, ";")
}

// Decode reads Encode's output; malformed data is an error so the caller can recompute.
func Decode(s string) (Palette, bool, error) {
	s = strings.TrimSpace(s)
	if s == noneMarker {
		return Palette{}, false, nil
	}
	parts := strings.Split(s, ";")
	var p Palette
	if len(parts) != len(p) {
		return Palette{}, false, fmt.Errorf("cover accent: %d colours", len(parts))
	}
	for i, part := range parts {
		var c OKLCH
		if n, err := fmt.Sscanf(part, "%f %f %f", &c.L, &c.C, &c.H); err != nil || n != 3 ||
			c.L < 0 || c.L > 1 || c.C < 0 || c.C > 0.5 || c.H < 0 || c.H >= 360 {
			return Palette{}, false, fmt.Errorf("cover accent: invalid colour %q", part)
		}
		p[i] = c
	}
	return p, true, nil
}
