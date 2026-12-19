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
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/google/uuid"
	"golang.org/x/net/html"
)

type correctionStore220 struct {
	settingsOperations
	snap     cfg.SettingsSnapshot
	updates  map[string]string
	revision string
}

func (s *correctionStore220) Read(context.Context) (cfg.SettingsSnapshot, error) { return s.snap, nil }
func (s *correctionStore220) Save(_ context.Context, rev string, updates map[string]string) (cfg.SettingsSnapshot, error) {
	s.revision = rev
	s.updates = updates
	return s.snap, nil
}

type successfulSync220 struct{ Store }

func (successfulSync220) SyncEnrichmentProviderSettings(context.Context, []cfg.EnrichmentProviderSetting) error {
	return nil
}

// renderedSettings220 extracts browser-submittable fields and the first submitter from the rendered form.
func renderedSettings220(t *testing.T, body string) (url.Values, string, map[string][]string) {
	t.Helper()
	root, err := html.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	values := url.Values{}
	first := ""
	blocks := map[string][]string{}
	inForm := false
	var walk func(*html.Node, string)
	walk = func(n *html.Node, block string) {
		attrs := map[string]string{}
		for _, a := range n.Attr {
			attrs[a.Key] = a.Val
		}
		if n.Type == html.ElementNode && n.Data == "form" && strings.Contains(attrs["class"], "server-settings-form") {
			inForm = true
			defer func() { inForm = false }()
		}
		if inForm && n.Type == html.ElementNode {
			if n.Data == "fieldset" && attrs["data-source"] != "" {
				block = attrs["data-source"]
			}
			if n.Data == "button" && attrs["type"] == "submit" {
				if first == "" {
					first = attrs["formaction"]
					if first == "" {
						first = "/admin/settings/save"
					}
				}
				if block != "" {
					blocks[block] = append(blocks[block], "button:"+attrs["formaction"])
				}
			}
			if n.Data == "input" || n.Data == "select" {
				name := attrs["name"]
				_, disabled := attrs["disabled"]
				_, checked := attrs["checked"]
				if name != "" && !disabled && (attrs["type"] != "checkbox" || checked) {
					value := attrs["value"]
					if n.Data == "select" {
						for opt := n.FirstChild; opt != nil; opt = opt.NextSibling {
							if opt.Type != html.ElementNode || opt.Data != "option" {
								continue
							}
							var v string
							selected := false
							for _, a := range opt.Attr {
								if a.Key == "value" {
									v = a.Val
								}
								if a.Key == "selected" {
									selected = true
								}
							}
							if selected {
								value = v
								break
							}
						}
					}
					values.Set(name, value)
					if block != "" {
						blocks[block] = append(blocks[block], name)
					}
				}
			}
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			walk(child, block)
		}
	}
	walk(root, "")
	return values, first, blocks
}

// TestConnectionResultCanBeSavedWithoutChangingCredentials exercises the browser's next submission.
func TestConnectionResultCanBeSavedWithoutChangingCredentials(t *testing.T) {
	db, err := sqlite.NewInMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(context.Background())
	snap, form := fixture220("http://127.0.0.1:1234")
	const credential = "u=fixture&t=token&s=salt"
	snap.Saved[cfg.SUBSONIC_URL_ENV] = "http://fixture.example"
	snap.Effective[cfg.SUBSONIC_URL_ENV] = "http://fixture.example"
	snap.Saved[cfg.SUBSONIC_PARAMS_ENV] = credential
	snap.Effective[cfg.SUBSONIC_PARAMS_ENV] = credential
	store := &correctionStore220{snap: snap}
	h, err := New(successfulSync220{db}, Options{Settings: store, DisableRateLimit: true, SubsonicTest: func(context.Context, string, string) error { return nil }, EnrichmentTest: func(context.Context, string) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	id := admin.Identity{User: &models.User{ID: 1, Role: models.UserRoleAdmin}, SessionID: uuid.New()}
	for _, source := range []string{"navidrome", "musicbrainz", "listenbrainz"} {
		t.Run(source, func(t *testing.T) {
			w := httptest.NewRecorder()
			path := "/admin/settings/enrichment/test/" + source
			h.settingsAction(w, httptest.NewRequest("POST", path, nil), id, form, strings.TrimPrefix(path, "/admin/"))
			if w.Code != 200 {
				t.Fatalf("test status %d", w.Code)
			}
			submitted, _, _ := renderedSettings220(t, w.Body.String())
			if submitted.Get(cfg.SUBSONIC_PARAMS_ENV) != "" {
				t.Fatal("other tab credentials must not be submitted")
			}
			submitted.Del("csrf_token")
			submitted.Del("submission_token")
			next := httptest.NewRecorder()
			h.settingsAction(next, httptest.NewRequest("POST", "/admin/settings/save", nil), id, &adminweb.PreparedForm{Values: submitted, Files: map[string]adminweb.Upload{}}, "settings/save")
			if next.Code != 303 {
				t.Fatalf("save status %d", next.Code)
			}
			if _, changed := store.updates[cfg.SUBSONIC_PARAMS_ENV]; changed {
				t.Fatal("unchanged credential was rewritten")
			}
		})
	}
}

// TestConnectionResultPreservesAllDraftFieldsAndRevision keeps stale-form conflict protection and the composite order.
func TestConnectionResultPreservesAllDraftFieldsAndRevision(t *testing.T) {
	db, err := sqlite.NewInMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(context.Background())
	snap, form := fixture220("http://127.0.0.1:1234")
	form.Values.Set("revision", strings.Repeat("b", 64))
	form.Values.Set("source_order", "musicbrainz,listenbrainz,navidrome")
	saved := false
	h, err := New(db, Options{Settings: savedSettings220{state: snap, saved: &saved}, DisableRateLimit: true, EnrichmentTest: func(context.Context, string) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	id := admin.Identity{User: &models.User{ID: 1, Role: models.UserRoleAdmin}, SessionID: uuid.New()}
	w := httptest.NewRecorder()
	h.settingsAction(w, httptest.NewRequest("POST", "/admin/settings/enrichment/test/musicbrainz", nil), id, form, "settings/enrichment/test/musicbrainz")
	values, _, _ := renderedSettings220(t, w.Body.String())
	if values.Get("source_order") != form.Values.Get("source_order") {
		t.Fatal("source order draft was lost")
	}
	if values.Get("revision") != form.Values.Get("revision") {
		t.Error("draft revision was not preserved")
	}
	for _, spec := range settingsFields {
		if spec.Group == "enrichment" && !isSourcePriority(spec.Name) && values.Get(spec.Name) != form.Values.Get(spec.Name) {
			t.Errorf("draft %s was not preserved", spec.Name)
		}
	}
}

// TestSettingsImplicitSubmitSaves verifies native Enter uses Save before all test buttons.
func TestSettingsImplicitSubmitSaves(t *testing.T) {
	snap, _ := fixture220("http://127.0.0.1:1234")
	body := settingsPage(t, snap)
	_, first, _ := renderedSettings220(t, body)
	if first != "/admin/settings/save" {
		t.Fatalf("implicit submission goes to %q", first)
	}
	for _, source := range []string{"navidrome", "musicbrainz", "listenbrainz"} {
		if !strings.Contains(body, `formaction="/admin/settings/enrichment/test/`+source+`"`) {
			t.Fatalf("missing %s button", source)
		}
	}
	if !strings.Contains(settingsPageTab(t, "subsonic", snap), `formaction="/admin/settings/subsonic/test"`) {
		t.Fatal("missing Subsonic test button")
	}
}

// TestEnrichmentFieldsAreGroupedBySource checks containment independently of viewport size.
func TestEnrichmentFieldsAreGroupedBySource(t *testing.T) {
	snap, _ := fixture220("http://127.0.0.1:1234")
	body := settingsPage(t, snap)
	_, _, blocks := renderedSettings220(t, body)
	for _, source := range []string{"navidrome", "musicbrainz", "listenbrainz"} {
		items := blocks[source]
		if len(items) != 5 {
			t.Fatalf("%s has %d controls", source, len(items))
		}
		for _, key := range []string{"ENABLED", "RATE", "PER_MINUTE", "TIMEOUT"} {
			want := "TUNETRAIL_ENRICHMENT_" + strings.ToUpper(source) + "_" + key
			found := false
			for _, item := range items {
				found = found || item == want
			}
			if !found {
				t.Errorf("%s missing %s", source, want)
			}
		}
		if items[len(items)-1] != "button:/admin/settings/enrichment/test/"+source {
			t.Errorf("%s test button outside block", source)
		}
	}
}
