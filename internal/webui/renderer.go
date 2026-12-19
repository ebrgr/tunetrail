package webui

import (
	"fmt"
	"html/template"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/ebrgr/tunetrail/internal/webassets"
)

// loadTemplates validates external assets before parsing the public template set.
func loadTemplates(prefix string) (*template.Template, error) {
	asset, err := webassets.AssetFunc(prefix)
	if err != nil {
		return nil, err
	}
	if err := ensureAssets(); err != nil {
		return nil, err
	}
	tmpl, err := template.New("page.html").Funcs(formatFuncs(nil)).Funcs(template.FuncMap{
		"asset":        asset,
		"head":         webassets.HeadFunc,
		"themes":       webassets.ThemeOptions,
		"uiGeneration": uiGeneration,
		"tr":           func(_ string, fallback string) string { return fallback },
		"tr2": func(_ string, fallback, name1 string, value1 any, name2 string, value2 any) string {
			return strings.NewReplacer("{{."+name1+"}}", fmt.Sprint(value1), "{{."+name2+"}}", fmt.Sprint(value2)).Replace(fallback)
		},
		"tr1": func(_ string, fallback string, name string, value any) string {
			return strings.ReplaceAll(fallback, "{{."+name+"}}", fmt.Sprint(value))
		},
		// Shared with the administration set so the single sidebar renders the same (ISSUE-122).
		"avatarIcon":  webassets.AvatarIcon,
		"avatarColor": webassets.AvatarColor,
		"icon":        webassets.Icon,
		"tail": func(items []Media) []Media {
			if len(items) < 2 {
				return nil
			}
			return items[1:]
		},
		"first": func(items []Media) Media {
			if len(items) == 0 {
				return Media{}
			}
			return items[0]
		},
		"initials":     webassets.Initials,
		"rank":         func(i int) string { return fmt.Sprintf("%02d", i+1) },
		"splitPeriods": func() []string { return []string{"day", "week", "month", "year", "all_time"} },
		"ago": func(i int) string {
			minutes := (i + 1) * 5
			if minutes >= 60 {
				hours := minutes / 60
				if hours == 1 {
					return "1 hour ago"
				}
				return fmt.Sprintf("%d hours ago", hours)
			}
			return fmt.Sprintf("%d minutes ago", minutes)
		},
		"history": func(items []Media) []Media {
			out := []Media{}
			if len(items) == 0 {
				return out
			}
			for i := 0; i < 28; i++ {
				out = append(out, items[i%len(items)])
			}
			return out
		},
	}).ParseFS(files, "templates/*.html")
	if err != nil {
		return nil, err
	}
	if err := webassets.ValidateTemplates(tmpl); err != nil {
		return nil, err
	}
	return tmpl, nil
}

// localizedTemplates binds translations to a private clone for each response.
func localizedTemplates(base *template.Template, locale *i18n.View) (*template.Template, error) {
	clone, err := base.Clone()
	if err != nil {
		return nil, err
	}
	clone.Funcs(formatFuncs(locale)).Funcs(template.FuncMap{
		"tr": func(key, fallback string) string {
			if locale == nil {
				return fallback
			}
			value := locale.T(key)
			if value == key {
				return fallback
			}
			return value
		},
		"tr2": func(key, fallback, name1 string, value1 any, name2 string, value2 any) string {
			if locale != nil {
				translated := locale.Format(key, map[string]any{name1: value1, name2: value2}, nil)
				if translated != key {
					return translated
				}
			}
			return strings.NewReplacer("{{."+name1+"}}", fmt.Sprint(value1), "{{."+name2+"}}", fmt.Sprint(value2)).Replace(fallback)
		},
		"tr1": func(key, fallback, name string, value any) string {
			if locale != nil {
				translated := locale.Format(key, map[string]any{name: value}, nil)
				if translated != key {
					return translated
				}
			}
			return strings.ReplaceAll(fallback, "{{."+name+"}}", fmt.Sprint(value))
		},
	})
	return clone, nil
}

// translated keeps UI labels separate from user-supplied names and identifiers.
func translated(locale *i18n.View, key, fallback string) string {
	if locale == nil {
		return fallback
	}
	text := locale.T(key)
	if text == key {
		return fallback
	}
	return text
}

// formatFuncs formats only visible UI content; raw dates and values remain unchanged.
func formatFuncs(locale *i18n.View) template.FuncMap {
	return template.FuncMap{
		"homeIntervalLabel": func(from, to time.Time, unit string) string {
			return homeIntervalLabel(locale, from, to, unit)
		},
		"date":     func(t time.Time) string { return locale.Date(t) },
		"datetime": func(t time.Time) string { return locale.DateTime(t) },
		"weekday":  func(s string) string { return locale.Weekday(s) },
		"number":   func(n any) string { return locale.Number(n) },
		"decimal":  func(n float32) string { return locale.Decimal(float64(n)) },
		"unit": func(key string, n any) string {
			count, _ := strconv.ParseInt(fmt.Sprint(n), 10, 64)
			plural := count
			if count == 0 {
				plural = 2
			}
			if locale != nil {
				if value := locale.Format(key, nil, plural); value != key {
					return value
				}
			}
			name := strings.TrimPrefix(key, "unit.")
			if count == 1 {
				name = strings.TrimSuffix(name, "s")
			}
			return name
		},
		"quantity": func(key string, n any) string {
			count, _ := strconv.ParseInt(fmt.Sprint(n), 10, 64)
			if locale != nil {
				if value := locale.Quantity(key, count); value != key {
					return value
				}
			}
			word := map[string]string{"quantity.plays": "play", "quantity.minutes": "minute", "quantity.intervals": "interval", "quantity.results": "result"}[key]
			if count != 1 {
				word += "s"
			}
			return fmt.Sprintf("%d %s", count, word)
		},
	}
}

// prepareActions gives templates a URL only when the session can perform the action.
func (p *LivePage) prepareActions() {
	if !p.ManageListening() || p.Profile == nil {
		return
	}
	for i := range p.Listens {
		row := &p.Listens[i]
		row.FavoriteURL = fmt.Sprintf("/%s/favorite/%d", p.Profile.Slug, row.Item.ID)
		row.ReturnURL = p.CurrentURL
		row.ManageURL = fmt.Sprintf("/%s/manage/track/%d/listen?listen_at=%d&tz=%s&history_return=%s",
			p.Profile.Slug, row.Item.ID, row.Unix, url.QueryEscape(p.Timezone), url.QueryEscape(p.CurrentURL))
		if row.EventID != "" {
			row.ManageURL += "&event_id=" + url.QueryEscape(row.EventID)
		}
	}
	if p.Media == nil {
		return
	}
	base := fmt.Sprintf("/%s/manage/%s/%d/", p.Profile.Slug, p.Media.Kind, p.Media.ID)
	// Only heard entities expose descriptive editing, including when root visits another profile.
	if p.Media.Count > 0 {
		p.Media.MetadataEditURL = base + "descriptive"
	}
	if p.Media.Kind == "track" {
		p.MediaActions = append(p.MediaActions, mediaAction{base + "add-listen", "media.action.add_listen", "Add listen", "Plus", false})
	}
	if !p.access.ManageCatalog {
		return
	}
	p.MediaActions = append(p.MediaActions, mediaAction{base + "edit", "media.action.edit", "Edit item", "Pencil", false})
	if p.Media.Kind != "track" {
		p.MediaActions = append(p.MediaActions, mediaAction{base + "image", "media.action.image", "Replace image", "Image", true})
	}
	p.MediaActions = append(p.MediaActions,
		mediaAction{base + "merge", "media.action.merge", "Merge items", "Merge", false},
		mediaAction{base + "delete", "media.action.delete", "Delete item", "Trash2", false})
}
