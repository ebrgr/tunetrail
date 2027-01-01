// Package webui renders public Go pages and the isolated roadmap-1 preview.
// NewPreview serves only fictional data; production Pages receives a read store.
package webui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/ebrgr/tunetrail/internal/version"
	"github.com/ebrgr/tunetrail/internal/webassets"
)

var files = webassets.FS{Prefix: "public"}

type Palette = webassets.Palette

var themeNames = webassets.ThemeNames()

// Palettes are initialized once from the same immutable generation as templates and icons.
var palettes map[string]Palette
var assetInit sync.Once
var assetError error

func ensureAssets() error {
	assetInit.Do(func() {
		data, err := files.ReadFile("palettes.json")
		if err != nil {
			assetError = err
			return
		}
		if err = json.Unmarshal(data, &palettes); err != nil {
			assetError = err
			return
		}
		for _, name := range themeNames {
			if len(palettes[name]) != 14 {
				assetError = fmt.Errorf("invalid or missing palette %s", name)
				return
			}
		}
	})
	return assetError
}

type Profile struct {
	RequireLogin bool   `json:"require_login"`
	ID           int    `json:"id"`
	Slug         string `json:"slug"`
	Name         string `json:"display_name"`
	Icon         string `json:"avatar_icon"`
	Color        string `json:"avatar_color,omitempty"`
	Image        string `json:"avatar_image_id,omitempty"`
}
type Media struct {
	ID, Count            int
	Title, Artist, Image string
}
type Cell struct {
	Label   string
	Count   int
	Opacity string
	Future  bool
	Week    int
}
type ThemeOption struct {
	Name   string
	Colors Palette
}
type Page struct {
	Locale                        *i18n.View
	ForcedTimezone                bool
	AutomaticNews                 bool // Carried to the navigation (#163).
	Live                          bool
	SwitchLinks                   map[string]string
	Profile                       *Profile
	Profiles                      []Profile
	Artists, Albums, Tracks       []Media
	Cells                         []Cell
	Themes                        []ThemeOption
	Period, State, Theme, Version string
	Selection                     bool
}

// Nav adapts public and preview pages to the shared sidebar (ISSUE-122).
func (p Page) Nav() webassets.Nav {
	nav := webassets.Nav{Kind: "preview", Version: p.Version, Period: p.Period, AutomaticNews: p.AutomaticNews}
	if p.Live {
		nav.Kind = "live"
	}
	if p.Profile != nil {
		nav.Profile = &webassets.NavProfile{ID: int64(p.Profile.ID), Name: p.Profile.Name, Slug: p.Profile.Slug, Image: p.Profile.Image, Icon: p.Profile.Icon, Color: p.Profile.Color}
	}
	nav.PeriodLinks = nav.DefaultPeriods()
	return nav
}

// Nav combines profile display data with the authorized session links.
func (p LivePage) Nav() webassets.Nav {
	nav := p.Page.Nav()
	// ISSUE-071: reuse filtered period links on lists and keep the timezone across destinations.
	nav.NavAccess = p.access
	if p.Error == "" {
		nav.Section = p.Section
	}
	nav.Timezone = p.Timezone
	nav.PeriodLinks = nav.DefaultPeriods()
	if len(p.Periods) > 0 {
		nav.PeriodLinks = nil
		for _, link := range p.Periods {
			label := link.Label
			if link.Key == "all_time" {
				label = "All"
			}
			nav.PeriodLinks = append(nav.PeriodLinks, webassets.NavPeriod{URL: link.URL, Label: "period." + link.Key, Fallback: label, Selected: link.Key == p.Period})
		}
	}
	return nav
}

var profiles = []Profile{{ID: 1, Slug: "demo", Name: "Mara Silva", Icon: "headphones"}, {ID: 2, Slug: "luna", Name: "Luna Paz"}, {ID: 3, Slug: "iara", Name: "Iara Costa", Image: "preview-photo"}}

func findProfile(slug string) *Profile {
	for i := range profiles {
		if profiles[i].Slug == slug {
			return &profiles[i]
		}
	}
	return nil
}

func fixtureMedia(kind string) []Media {
	titles := []string{"Estação Azul", "Maré Baixa", "Órbita", "花と光", "Entre Rios"}
	if kind == "album" {
		titles = []string{"Horizonte", "Depois da Chuva", "Satélite", "夜の色", "Caminhos"}
	}
	if kind == "track" {
		titles = []string{"Primeira Luz", "Mar Aberto", "Órbita", "花と光", "Entre Rios", "Um Lugar", "Ao Longe", "Brisa", "Dança Lenta", "Noite Clara"}
	}
	out := make([]Media, len(titles))
	for i, title := range titles {
		out[i] = Media{i + 1, 28 - i*2, title, []string{"Estação Azul", "Maré Baixa", "Órbita", "花と光", "Entre Rios"}[i%5], fmt.Sprintf("/preview-assets/cover/%d.svg", i%5)}
	}
	return out
}

// makePage builds a fictional page; the preview has no settings and keeps the enabled news default.
func makePage(r *http.Request) Page {
	q := r.URL.Query()
	p := Page{Profiles: profiles, Artists: fixtureMedia("artist"), Albums: fixtureMedia("album"), Tracks: fixtureMedia("track"), Period: q.Get("period"), State: q.Get("state"), Theme: q.Get("theme"), Version: version.Current, Selection: r.URL.Path == "/", AutomaticNews: true}
	if _, ok := palettes[p.Theme]; !ok {
		p.Theme = "yuu"
	}
	switch p.Period {
	case "day", "week", "month", "year", "all_time":
	default:
		p.Period = "week"
	}
	if !p.Selection {
		for i := range profiles {
			if r.URL.Path == "/"+profiles[i].Slug {
				p.Profile = &profiles[i]
			}
		}
	}
	if p.Profile != nil && p.Profile.Slug != "demo" {
		p.State = "empty"
	}
	if p.State == "empty" || p.State == "error" {
		p.Artists = nil
		p.Albums = nil
		p.Tracks = nil
	}
	if p.State == "long" {
		for _, list := range [][]Media{p.Artists, p.Albums, p.Tracks} {
			for i := range list {
				list[i].Title = "Uma canção com um título muito longo — São Paulo, 東京 e outras histórias"
			}
		}
	}
	if p.State == "broken" {
		for _, list := range [][]Media{p.Artists, p.Albums, p.Tracks} {
			for i := range list {
				list[i].Image = "/preview-assets/missing.svg"
			}
		}
	}
	for _, name := range themeNames {
		p.Themes = append(p.Themes, ThemeOption{name, palettes[name]})
	}
	loc := time.FixedZone("America/Sao_Paulo", -3*3600)
	now := time.Now().In(loc)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	offset := int(today.Weekday())
	if q.Get("weekstart") == "mon" {
		offset = (offset + 6) % 7
	}
	start := today.AddDate(0, 0, -offset-35*7)
	for i := range 36 * 7 {
		date := start.AddDate(0, 0, i)
		count := activityCount(date)
		if p.State == "empty" {
			count = 0
		}
		opacity := 0.1 + float64(count)/100*0.9
		p.Cells = append(p.Cells, Cell{date.Format("02/01/2006") + fmt.Sprintf(" %d plays", count), count, fmt.Sprintf("%.3f", opacity), date.After(today), i / 7})
	}
	return p
}
func activityCount(t time.Time) int {
	n := t.YearDay()
	if n%5 == 0 {
		return 0
	}
	return (n*17)%100 + 1
}

// NewPreview binds external resources to the preview mount without changing production URLs.
func NewPreview() (http.Handler, error) {
	tmpl, err := loadTemplates("/preview-assets")
	if err != nil {
		return nil, err
	}

	mux := http.NewServeMux()
	bindAssets(mux)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", 405)
			return
		}
		if r.URL.Path != "/" && findProfile(strings.TrimPrefix(r.URL.Path, "/")) == nil {
			http.NotFound(w, r)
			return
		}
		p := makePage(r)
		var b bytes.Buffer
		localized, err := localizedTemplates(tmpl, nil)
		if err == nil {
			err = localized.ExecuteTemplate(&b, "page/preview", p)
		}
		if err != nil {
			http.Error(w, "Unable to render preview", 500)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = b.WriteTo(w)
	})
	return mux, nil
}

// bindAssets keeps generated demonstration imagery separate from the versioned catalog.
func bindAssets(mux *http.ServeMux) {
	mux.HandleFunc("GET /image/preview-photo/128x128.webp", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/webp")
		data, _ := files.ReadFile("static/avatar.webp")
		_, _ = w.Write(data)
	})
	// Static preview resources share the same catalog and final CSS bytes as production.
	mux.Handle("/preview-assets/", http.StripPrefix("/preview-assets", Assets()))

	mux.HandleFunc("GET /preview-assets/cover/{id}", func(w http.ResponseWriter, r *http.Request) {
		n, err := strconv.Atoi(strings.TrimSuffix(r.PathValue("id"), ".svg"))
		if err != nil || n < 0 || n > 4 {
			http.NotFound(w, r)
			return
		}
		pairs := [][2]string{{"#2b5364", "#ecb283"}, {"#652c4e", "#e49b76"}, {"#263c52", "#80c6bd"}, {"#46436c", "#d5b2ca"}, {"#486252", "#b9cb85"}}
		w.Header().Set("Content-Type", "image/svg+xml")
		fmt.Fprintf(w, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 350 350"><defs><linearGradient id="g" x2="1" y2="1"><stop stop-color="%s"/><stop offset="1" stop-color="%s"/></linearGradient></defs><path fill="url(#g)" d="M0 0h350v350H0z"/><circle cx="250" cy="100" r="100" fill="#fff" opacity=".16"/><path d="M0 240Q90 90 200 240T400 210V350H0Z" fill="#102635" opacity=".4"/><path d="M0 280Q150 130 350 280" fill="none" stroke="#fff" stroke-width="2" opacity=".35"/></svg>`, pairs[n][0], pairs[n][1]) //nolint:errcheck // the client is gone; nothing left to answer
	})
}
