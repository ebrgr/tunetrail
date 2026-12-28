package card

import (
	"errors"
	"image/color"
	"math"
	"strings"
)

// Extra carries the geometry of the ISSUE-367 cards, already computed and localized by
// the server (internal/extras), so this package only draws. Positions are fractions.
type Extra struct {
	Ticks  []string   // x axis labels, one per bucket (empty strings are skipped)
	Bands  []Band     // genres: stacked layers
	Legend []Item     // genres and countries: Name, Count (share or plays); Label is unused
	Rows   []PhaseRow // phases: one row per artist
	Tiles  []Tile     // countries: every square of the grid
	Cols   int        // countries: grid size
	RowsN  int        // countries: grid size
	Note   string     // one closing line (longest phase, unmapped countries...)
}

// Band is one layer of the flow: per bucket, its upper and lower edge in 0..1.
type Band struct {
	Color        int // index into the series colours
	Upper, Lower []float64
}

// PhaseRow is one artist and its runs, each [from, to) as fractions of the period.
type PhaseRow struct {
	Name   string
	Blocks [][2]float64
	Shares []float64 // strength of each block, 0..1, drawn as opacity
}

// Tile is one grid square; Level 0 is an empty country, 0 < Level <= 1 a played one.
type Tile struct {
	Col, Row int
	Level    float64
}

var errNoExtra = errors.New("card: extra data required")

// SeriesColor returns the colour of series i: the theme primary for the largest one,
// then hue steps around it at the same lightness, so every theme keeps its own tone.
func SeriesColor(p Palette, i int) color.RGBA {
	base := parseHex(p.Primary)
	if i == 0 {
		return base
	}
	h, s, l := hsl(base)
	s = max(s, 0.35)
	return fromHSL(math.Mod(h+float64(i)*0.137+1, 1), s, l)
}

func hsl(c color.RGBA) (h, s, l float64) {
	r, g, b := float64(c.R)/255, float64(c.G)/255, float64(c.B)/255
	hi, lo := max(r, g, b), min(r, g, b)
	l = (hi + lo) / 2
	if hi == lo {
		return 0, 0, l
	}
	d := hi - lo
	s = d / (1 - math.Abs(2*l-1))
	switch hi {
	case r:
		h = math.Mod((g-b)/d+6, 6)
	case g:
		h = (b-r)/d + 2
	default:
		h = (r-g)/d + 4
	}
	return h / 6, s, l
}

func fromHSL(h, s, l float64) color.RGBA {
	c := (1 - math.Abs(2*l-1)) * s
	x := c * (1 - math.Abs(math.Mod(h*6, 2)-1))
	m := l - c/2
	var r, g, b float64
	switch int(h*6) % 6 {
	case 0:
		r, g = c, x
	case 1:
		r, g = x, c
	case 2:
		g, b = c, x
	case 3:
		g, b = x, c
	case 4:
		r, b = x, c
	default:
		r, b = c, x
	}
	to := func(v float64) uint8 { return uint8(math.Round(math.Max(0, math.Min(1, v+m)) * 255)) }
	return color.RGBA{to(r), to(g), to(b), 255}
}

// mix blends a over b by t (0 keeps b).
func mix(a, b color.RGBA, t float64) color.RGBA {
	f := func(x, y uint8) uint8 { return uint8(math.Round(float64(y) + (float64(x)-float64(y))*t)) }
	return color.RGBA{f(a.R, b.R), f(a.G, b.G), f(a.B, b.B), 255}
}

// ticks draws the x axis labels under a plot of width w starting at x.
func (c *canvas) ticks(labels []string, x, y, w int) {
	if len(labels) == 0 {
		return
	}
	s := c.style(fontBody, 26, 0, c.p.FgSecondary)
	step := float64(w) / float64(len(labels))
	for i, label := range labels {
		if label == "" {
			continue
		}
		cx := x + int(step*(float64(i)+0.5))
		c.line(label, s, cx-c.measure(label, s)/2, y, 36)
	}
}

// legend draws coloured swatches with a name and a right-aligned figure, in two columns.
func (c *canvas) legend(items []Item, colour func(int) color.RGBA, y, rowHeight int) int {
	name, count := c.style(fontBody, 32, 0, c.p.Fg), c.style(fontBody, 30, 0, c.p.FgSecondary)
	cell := (column - 48) / 2
	for i, item := range items {
		x := margin + (i%2)*(cell+48)
		ry := y + (i/2)*rowHeight
		fill(c.img, x, ry+10, 28, 28, colour(i), func(p path) { p.roundRect(0, 0, 28, 28, 8) })
		w := c.measure(item.Count, count)
		c.line(c.ellipsis(item.Name, name, cell-48-w-16), name, x+44, ry, 48)
		c.line(item.Count, count, x+cell-w, ry+2, 46)
	}
	return y + (len(items)+1)/2*rowHeight
}

func (c *canvas) noteLine(text string, y int) {
	if text == "" {
		return
	}
	s := c.style(fontBody, 30, 0, c.p.FgSecondary)
	for i, line := range c.wrap(text, s, column, 2) {
		c.line(line, s, margin, y+i*42, 42)
	}
}

// genres draws the streamgraph: smooth bands between evenly spaced bucket centres.
func (c *canvas) genres(spec Spec) error {
	e := spec.Extra
	if e == nil || len(e.Bands) == 0 {
		return errNoExtra
	}
	y := c.header(spec, titleSize(spec.Format, 92, 120), 8) + 40
	// Feed keeps room for a legend of up to eight families above the footer.
	plotH, rowH := 360, 52
	if spec.Format == Stories {
		plotH, rowH = 760, 68
	}
	n := len(e.Bands[0].Upper)
	step := float64(column) / float64(n)
	px := func(j int) float64 { return step * (float64(j) + 0.5) }
	for _, b := range e.Bands {
		col := SeriesColor(c.p, b.Color)
		fill(c.img, margin, y, column, plotH, col, func(p path) {
			edge := func(vals []float64, forward bool) {
				for k := range n {
					j := k
					if !forward {
						j = n - 1 - k
					}
					xx, yy := px(j), vals[j]*float64(plotH)
					if k == 0 {
						if forward {
							p.move(0, yy)
							p.line(xx, yy)
						} else {
							p.line(float64(column), yy)
							p.line(xx, yy)
						}
						continue
					}
					prev := j - 1
					if !forward {
						prev = j + 1
					}
					ox, oy := px(prev), vals[prev]*float64(plotH)
					mx := (ox + xx) / 2
					p.cube(mx, oy, mx, yy, xx, yy)
				}
			}
			edge(b.Upper, true)
			// The upper edge runs flat to the right border before the lower one returns.
			p.line(float64(column), b.Upper[n-1]*float64(plotH))
			edge(b.Lower, false)
			p.line(0, b.Lower[0]*float64(plotH))
			p.r.ClosePath()
		})
	}
	y += plotH + 12
	c.ticks(e.Ticks, margin, y, column)
	y += 56
	y = c.legend(e.Legend, func(i int) color.RGBA { return SeriesColor(c.p, i) }, y, rowH)
	c.noteLine(e.Note, y+16)
	return nil
}

// phases draws one row per artist: the name, then its runs as rounded blocks on a track.
func (c *canvas) phases(spec Spec) error {
	e := spec.Extra
	if e == nil || len(e.Rows) == 0 {
		return errNoExtra
	}
	y := c.header(spec, titleSize(spec.Format, 92, 120), 8) + 48
	limit, rowH := 7, 92
	if spec.Format == Stories {
		limit, rowH = 11, 104
	}
	rows := e.Rows
	if len(rows) > limit {
		rows = rows[:limit]
	}
	name := c.style(fontBody, 30, 0, c.p.Fg)
	primary, track := parseHex(c.p.Primary), parseHex(c.p.BgTertiary)
	for i, row := range rows {
		ry := y + i*rowH
		c.line(c.ellipsis(row.Name, name, column), name, margin, ry, 40)
		fill(c.img, margin, ry+46, column, 28, track, func(p path) { p.roundRect(0, 0, float64(column), 28, 14) })
		for k, b := range row.Blocks {
			x0, x1 := b[0]*float64(column), b[1]*float64(column)
			share := 1.0
			if k < len(row.Shares) {
				share = row.Shares[k]
			}
			col := mix(primary, track, 0.55+0.45*share)
			fill(c.img, margin, ry+46, column, 28, col, func(p path) { p.roundRect(x0, 0, math.Max(x1-x0, 28), 28, 14) })
		}
	}
	y += len(rows)*rowH + 8
	c.ticks(e.Ticks, margin, y, column)
	c.noteLine(e.Note, y+64)
	return nil
}

// countries draws the tile map, then the leading countries.
func (c *canvas) countries(spec Spec) error {
	e := spec.Extra
	if e == nil || len(e.Tiles) == 0 || e.Cols == 0 || e.RowsN == 0 {
		return errNoExtra
	}
	y := c.header(spec, titleSize(spec.Format, 92, 120), 8) + 56
	gap := 6
	size := (column - (e.Cols-1)*gap) / e.Cols
	primary, empty := parseHex(c.p.Primary), parseHex(c.p.BgTertiary)
	left := margin + (column-(e.Cols*size+(e.Cols-1)*gap))/2
	for _, t := range e.Tiles {
		col := empty
		if t.Level > 0 {
			col = mix(primary, empty, t.Level)
		}
		fill(c.img, left+t.Col*(size+gap), y+t.Row*(size+gap), size, size, col, func(p path) {
			p.roundRect(0, 0, float64(size), float64(size), float64(size)/5)
		})
	}
	y += e.RowsN*(size+gap) + 48
	rowH := 60
	if spec.Format == Stories {
		rowH = 76
	}
	legend := e.Legend
	if len(legend) > 6 {
		legend = legend[:6]
	}
	y = c.legend(legend, func(int) color.RGBA { return primary }, y, rowH)
	c.noteLine(strings.TrimSpace(e.Note), y+16)
	return nil
}
