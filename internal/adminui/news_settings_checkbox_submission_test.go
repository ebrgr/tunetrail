package adminui

import (
	"context"
	"net/http/httptest"
	"net/url"
	"regexp"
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

// newsSettingsSnapshot supplies only the two general controls, with explicit startup state.
func newsSettingsSnapshot() cfg.SettingsSnapshot {
	return cfg.SettingsSnapshot{Revision: strings.Repeat("a", 64), Saved: map[string]string{cfg.LOG_LEVEL_ENV: "info", cfg.SHOW_NEWS_ENV: "true", cfg.CHECK_UPDATES_ENV: "true", cfg.FORCE_TZ: "", cfg.ENABLE_STRUCTURED_LOGGING_ENV: "false"}, Effective: map[string]string{cfg.LOG_LEVEL_ENV: "info", cfg.SHOW_NEWS_ENV: "true", cfg.CHECK_UPDATES_ENV: "true", cfg.FORCE_TZ: "", cfg.ENABLE_STRUCTURED_LOGGING_ENV: "false"}, Active: map[string]string{cfg.LOG_LEVEL_ENV: "info", cfg.SHOW_NEWS_ENV: "true", cfg.CHECK_UPDATES_ENV: "true", cfg.FORCE_TZ: "", cfg.ENABLE_STRUCTURED_LOGGING_ENV: "false"}, Origins: map[string]cfg.Origin{}, SavedOrigins: map[string]cfg.Origin{}, Sources: map[string]string{}}
}

// TestNewsSettingsCheckboxLocalizationAndLock verifies the native control and ordinary field metadata.
func TestNewsSettingsCheckboxLocalizationAndLock(t *testing.T) {
	catalog, err := i18n.Load("../../langs")
	if err != nil {
		t.Fatal(err)
	}
	checkbox := regexp.MustCompile(`(?s)<input type="checkbox" id="setting-TUNETRAIL_SHOW_NEWS".*?>`)
	for _, lang := range []string{"en", "pt-BR"} {
		state := newsSettingsSnapshot()
		body := settingsPageTabLang(t, "general", state, catalog, lang)
		input := checkbox.FindString(body)
		if !strings.Contains(input, "checked") || strings.Contains(input, "disabled") || !strings.Contains(body, "interface.show_news") {
			t.Fatal("default checkbox/key missing")
		}
		if lang == "pt-BR" && (!strings.Contains(body, "Abrir novidades automaticamente") || !strings.Contains(body, "reiniciar o servidor")) {
			t.Fatal("Portuguese text missing")
		}
		state.Origins[cfg.SHOW_NEWS_ENV] = cfg.OriginEnvironment
		state.Effective[cfg.SHOW_NEWS_ENV] = "false"
		state.Sources[cfg.SHOW_NEWS_ENV] = cfg.SHOW_NEWS_ENV
		body = settingsPageTabLang(t, "general", state, catalog, lang)
		input = checkbox.FindString(body)
		if !strings.Contains(input, "disabled") || strings.Contains(input, "checked") || !strings.Contains(body, `<code>TUNETRAIL_SHOW_NEWS</code>`) {
			t.Fatal("override not visibly locked")
		}
	}
}

type newsSettingsRecorder struct {
	settingsOperations
	state   cfg.SettingsSnapshot
	updates map[string]string
}

func (s *newsSettingsRecorder) Read(context.Context) (cfg.SettingsSnapshot, error) {
	return s.state, nil
}

// Save records the filtered update, exercising native checkbox submission through the real action.
func (s *newsSettingsRecorder) Save(_ context.Context, _ string, updates map[string]string) (cfg.SettingsSnapshot, error) {
	s.updates = updates
	return s.state, nil
}

// TestNewsSettingsUncheckedAndUnchanged covers no-script forms without hidden duplicate values.
func TestNewsSettingsUncheckedAndUnchanged(t *testing.T) {
	for _, checked := range []bool{true, false} {
		store, err := sqlite.NewInMemory()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { store.Close(context.Background()) })
		recorder := &newsSettingsRecorder{state: newsSettingsSnapshot()}
		// Keep this form test independent of optional enrichment mirror hooks.
		h, err := New(struct{ Store }{store}, Options{Settings: recorder, DisableRateLimit: true})
		if err != nil {
			t.Fatal(err)
		}
		identity := admin.Identity{User: &models.User{ID: 1, Username: "admin", Role: models.UserRoleAdmin}, SessionID: uuid.New()}
		values := url.Values{"revision": {recorder.state.Revision}, "tab": {"general"}, cfg.LOG_LEVEL_ENV: {"info"}, cfg.FORCE_TZ: {""}, cfg.CHECK_UPDATES_ENV: {"true"}}
		if checked {
			values.Set(cfg.SHOW_NEWS_ENV, "true")
		}
		form := &adminweb.PreparedForm{Values: values, Files: map[string]adminweb.Upload{}}
		w := httptest.NewRecorder()
		h.settingsAction(w, httptest.NewRequest("POST", "/admin/settings/save", nil), identity, form, "settings/save")
		if w.Code != 303 {
			t.Fatalf("submission: %d %s", w.Code, w.Body.String())
		}
		if checked && len(recorder.updates) != 0 {
			t.Fatalf("unchanged default was written: %v", recorder.updates)
		}
		if !checked && (len(recorder.updates) != 1 || recorder.updates[cfg.SHOW_NEWS_ENV] != "false") {
			t.Fatalf("unchecked checkbox not saved as false: %v", recorder.updates)
		}
	}
}
