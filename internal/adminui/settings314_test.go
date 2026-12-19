package adminui

import (
	"context"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/adminweb"
	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/google/uuid"
)

// TestLegacyTimeSubmission314 saves an old form without touching any other General setting.
func TestLegacyTimeSubmission314(t *testing.T) {
	snap, _ := fixture220("https://fixture.example")
	store, err := sqlite.NewInMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close(context.Background())
	rec := &correctionStore220{snap: snap}
	h, err := New(struct{ Store }{store}, Options{Settings: rec, DisableRateLimit: true})
	if err != nil {
		t.Fatal(err)
	}
	id := admin.Identity{User: &models.User{ID: 1, Role: models.UserRoleAdmin}, SessionID: uuid.New()}
	form := &adminweb.PreparedForm{Values: url.Values{"tab": {"time"}, "revision": {snap.Revision}, cfg.FORCE_TZ: {"UTC"}}}
	w := httptest.NewRecorder()
	h.settingsAction(w, httptest.NewRequest("POST", "/admin/settings/save", nil), id, form, "settings/save")
	if w.Code != 303 || len(rec.updates) != 1 || rec.updates[cfg.FORCE_TZ] != "UTC" || w.Header().Get("Location") != "/admin/settings/general" {
		t.Fatalf("legacy time form: %d %v", w.Code, rec.updates)
	}
}

// TestSourceOrder314 exercises validation and isolation through the real save handler.
func TestSourceOrder314(t *testing.T) {
	for _, tc := range []struct {
		name, order, override string
		duplicate, missing    bool
		status, updates       int
	}{
		{name: "unchanged ties", order: "listenbrainz,musicbrainz,navidrome", status: 303},
		{name: "reordered", order: "navidrome,musicbrainz,listenbrainz", status: 303, updates: 2},
		{name: "duplicate source", order: "navidrome,navidrome,listenbrainz", status: 400},
		{name: "absent source", order: "navidrome,musicbrainz", status: 400},
		{name: "unknown source", order: "other,musicbrainz,listenbrainz", status: 400},
		{name: "missing control", missing: true, status: 400},
		{name: "duplicate control", order: "navidrome,musicbrainz,listenbrainz", duplicate: true, status: 400},
		{name: "locked omitted", override: "musicbrainz", missing: true, status: 303},
		{name: "locked forged", override: "musicbrainz", order: "navidrome,musicbrainz,listenbrainz", status: 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snap, form := fixture220("https://fixture.example")
			for _, src := range sourceNames {
				snap.Saved[sourcePriorityKey(src)] = "200"
				snap.Effective[sourcePriorityKey(src)] = "200"
			}
			if tc.override != "" {
				snap.Origins[sourcePriorityKey(tc.override)] = cfg.OriginFile
			}
			form.Values.Set("source_order", tc.order)
			if tc.missing {
				form.Values.Del("source_order")
			}
			if tc.duplicate {
				form.Values.Add("source_order", tc.order)
			}
			store, err := sqlite.NewInMemory()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { store.Close(context.Background()) })
			rec := &correctionStore220{snap: snap}
			h, err := New(struct{ Store }{store}, Options{Settings: rec, DisableRateLimit: true})
			if err != nil {
				t.Fatal(err)
			}
			id := admin.Identity{User: &models.User{ID: 1, Role: models.UserRoleAdmin}, SessionID: uuid.New()}
			w := httptest.NewRecorder()
			h.settingsAction(w, httptest.NewRequest("POST", "/admin/settings/save", nil), id, form, "settings/save")
			if w.Code != tc.status {
				t.Fatalf("status %d: %s", w.Code, w.Body.String())
			}
			if tc.status == 400 && rec.updates != nil {
				t.Fatal("invalid order wrote settings")
			}
			if tc.status == 303 && len(rec.updates) != tc.updates {
				t.Fatalf("updates: %v", rec.updates)
			}
			for key := range rec.updates {
				if !isSourcePriority(key) {
					t.Fatalf("unrelated key written: %s", key)
				}
			}
		})
	}
}

// TestSettingsPresentation314 keeps document navigation and native disclosures accessible without scripts.
func TestSettingsPresentation314(t *testing.T) {
	snap, _ := fixture220("https://fixture.example")
	catalog, err := i18n.Load("../../langs")
	if err != nil {
		t.Fatal(err)
	}
	for _, lang := range []string{"en", "pt-BR"} {
		body := settingsPageTabLang(t, "general", snap, catalog, lang)
		if !strings.Contains(body, "logging.structured") || !strings.Contains(body, `id="settings-time"`) {
			t.Fatal("General lost a setting group")
		}
		if lang == "pt-BR" && !strings.Contains(body, "Log estruturado") {
			t.Fatal("missing translation")
		}
		last := -1
		for _, section := range adminweb.ServerSettingsSections {
			pos := strings.Index(body, `href="/admin/settings/`+section.ID+`"`)
			if pos <= last {
				t.Fatal("navigation order")
			}
			last = pos
		}
		body = settingsPageTabLang(t, "enrichment", snap, catalog, lang)
		if strings.Count(body, `name="source_order"`) != 1 || strings.Contains(body, `name="TUNETRAIL_ENRICHMENT_NAVIDROME_PRIORITY"`) {
			t.Fatal("order must have one control")
		}
		if !strings.Contains(body, `<details class="settings-limits">`) || strings.Contains(body, `<details open`) {
			t.Fatal("limits must start collapsed")
		}
	}
	snap.Origins[sourcePriorityKey("navidrome")] = cfg.OriginEnvironment
	snap.Sources = map[string]string{sourcePriorityKey("navidrome"): "TUNETRAIL_ENRICHMENT_NAVIDROME_PRIORITY"}
	body := settingsPageTab(t, "enrichment", snap)
	if !strings.Contains(body, `aria-describedby="source-order-help" disabled`) || !strings.Contains(body, "entire order is locked") {
		t.Fatal("missing composite lock")
	}
}
