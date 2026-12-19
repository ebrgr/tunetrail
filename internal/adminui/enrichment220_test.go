package adminui

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/adminweb"
	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/google/uuid"
)

type savedSettings220 struct {
	settingsOperations
	state cfg.SettingsSnapshot
	saved *bool
}

func (s savedSettings220) Read(context.Context) (cfg.SettingsSnapshot, error) { return s.state, nil }
func (s savedSettings220) Save(context.Context, string, map[string]string) (cfg.SettingsSnapshot, error) {
	*s.saved = true
	return s.state, nil
}

type failedSync220 struct{ Store }

func (s failedSync220) SyncEnrichmentProviderSettings(context.Context, []cfg.EnrichmentProviderSetting) error {
	return errors.New("fixture failure")
}

// fixture220 supplies the active tab form with one composite source-order control.
func fixture220(endpoint string) (cfg.SettingsSnapshot, *adminweb.PreparedForm) {
	snap := cfg.SettingsSnapshot{Revision: strings.Repeat("a", 64), Saved: map[string]string{}, Effective: map[string]string{}, Active: map[string]string{}, Origins: map[string]cfg.Origin{}, SavedOrigins: map[string]cfg.Origin{}}
	v := url.Values{"revision": {snap.Revision}, "tab": {"enrichment"}}
	for _, spec := range settingsFields {
		value := ""
		if spec.Kind == "bool" {
			value = "true"
		}
		if spec.Kind == "number" {
			value = "1"
		}
		snap.Saved[spec.Name] = value
		snap.Effective[spec.Name] = value
		if spec.Group == "enrichment" {
			if !isSourcePriority(spec.Name) {
				v.Set(spec.Name, value)
			}
		}
	}
	snap.Saved[cfg.MUSICBRAINZ_URL_ENV] = endpoint
	snap.Effective[cfg.MUSICBRAINZ_URL_ENV] = endpoint
	v.Set("source_order", "navidrome,musicbrainz,listenbrainz")
	return snap, &adminweb.PreparedForm{Values: v, Files: map[string]adminweb.Upload{}}
}

// TestEnrichmentConnectionUsesConfiguredEndpoint rejects request-supplied endpoints by construction.
func TestEnrichmentConnectionUsesConfiguredEndpoint(t *testing.T) {
	hits := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++; w.WriteHeader(http.StatusOK) }))
	defer server.Close()
	store, err := sqlite.NewInMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close(context.Background())
	snap, form := fixture220(server.URL)
	saved := false
	h, err := New(store, Options{Settings: savedSettings220{state: snap, saved: &saved}, DisableRateLimit: true})
	if err != nil {
		t.Fatal(err)
	}
	id := admin.Identity{User: &models.User{ID: 1, Role: models.UserRoleAdmin}, SessionID: uuid.New()}
	w := httptest.NewRecorder()
	h.settingsAction(w, httptest.NewRequest("POST", "/admin/settings/enrichment/test/musicbrainz", nil), id, form, "settings/enrichment/test/musicbrainz")
	if w.Code != 200 || hits != 1 || saved {
		t.Fatalf("status=%d hits=%d saved=%t", w.Code, hits, saved)
	}
	if !strings.Contains(w.Body.String(), `value="navidrome,musicbrainz,listenbrainz" selected`) {
		t.Fatal("the submitted draft must be preserved")
	}
}

// TestEnrichmentSyncFailureReportsSavedFile makes the failure order visible to the administrator.
func TestEnrichmentSyncFailureReportsSavedFile(t *testing.T) {
	store, err := sqlite.NewInMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close(context.Background())
	snap, form := fixture220("http://127.0.0.1:1234")
	saved := false
	h, err := New(failedSync220{store}, Options{Settings: savedSettings220{state: snap, saved: &saved}, DisableRateLimit: true})
	if err != nil {
		t.Fatal(err)
	}
	id := admin.Identity{User: &models.User{ID: 1, Role: models.UserRoleAdmin}, SessionID: uuid.New()}
	w := httptest.NewRecorder()
	h.settingsAction(w, httptest.NewRequest("POST", "/admin/settings/save", nil), id, form, "settings/save")
	if w.Code != 500 || !saved || !strings.Contains(w.Body.String(), "Configuration was saved") {
		t.Fatalf("status=%d saved=%t", w.Code, saved)
	}
}

// TestEnrichmentCardContainsEachSettingAndConnectionAction checks the configuration-only surface.
func TestEnrichmentCardContainsEachSettingAndConnectionAction(t *testing.T) {
	snap, _ := fixture220("https://fixture.example")
	body := settingsPage(t, snap)
	card := cardOf(t, body, "enrichment")
	for _, spec := range settingsFields {
		if spec.Group != "enrichment" {
			continue
		}
		if !isSourcePriority(spec.Name) && !strings.Contains(card, `name="`+spec.Name+`"`) {
			t.Errorf("missing %s", spec.Name)
		}
		if _, ok := cfg.TOMLKey(spec.Name); !ok {
			t.Errorf("missing TOML key for %s", spec.Name)
		}
	}
	for _, source := range []string{"navidrome", "musicbrainz", "listenbrainz"} {
		if !strings.Contains(card, `formaction="/admin/settings/enrichment/test/`+source+`"`) {
			t.Errorf("missing connection test %s", source)
		}
	}
	if strings.Contains(card, "/admin/health") {
		t.Fatal("monitoring was duplicated in settings")
	}
}

// TestEnrichmentConnectionTargetsStayServerControlled covers Navidrome and ListenBrainz probes.
func TestEnrichmentConnectionTargetsStayServerControlled(t *testing.T) {
	store, err := sqlite.NewInMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close(context.Background())
	snap, form := fixture220("http://127.0.0.1:1234")
	snap.Saved[cfg.SUBSONIC_URL_ENV] = "http://fixture.example"
	snap.Effective[cfg.SUBSONIC_URL_ENV] = "http://fixture.example"
	snap.Saved[cfg.SUBSONIC_PARAMS_ENV] = "u=fixture&t=token&s=salt"
	snap.Effective[cfg.SUBSONIC_PARAMS_ENV] = "u=fixture&t=token&s=salt"
	saved := false
	var target, params string
	h, err := New(store, Options{Settings: savedSettings220{state: snap, saved: &saved}, DisableRateLimit: true,
		SubsonicTest:   func(_ context.Context, base, auth string) error { target, params = base, auth; return nil },
		EnrichmentTest: func(_ context.Context, endpoint string) error { target = endpoint; return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	id := admin.Identity{User: &models.User{ID: 1, Role: models.UserRoleAdmin}, SessionID: uuid.New()}
	for _, tc := range []struct{ source, want string }{{"navidrome", "http://fixture.example"}, {"listenbrainz", "https://api.listenbrainz.org/1/status/get-dump-info"}} {
		w := httptest.NewRecorder()
		target = ""
		h.settingsAction(w, httptest.NewRequest("POST", "/admin/settings/enrichment/test/"+tc.source, nil), id, form, "settings/enrichment/test/"+tc.source)
		if w.Code != 200 || target != tc.want {
			t.Fatalf("%s: status %d target %q", tc.source, w.Code, target)
		}
		if tc.source == "navidrome" && params != "u=fixture&t=token&s=salt" {
			t.Fatal("request supplied credentials were used")
		}
		if !strings.Contains(w.Body.String(), `value="navidrome,musicbrainz,listenbrainz" selected`) {
			t.Fatal("submitted draft was lost")
		}
	}
}
