package webui

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/i18n"
)

// TestListeningClockShowsValues checks the SVG, table and busiest hour on the home page.
func TestListeningClockShowsValues(t *testing.T) {
	store := pageStore(t)
	h, err := NewHandler(store, Options{})
	if err != nil {
		t.Fatal(err)
	}
	response := pageRequest(h, "/alpha?period=all_time&tz=UTC")
	body := response.Body.String()
	if response.Code != 200 || strings.Count(body, "<line x1=") != 24 || !strings.Contains(body, "Hourly values") || !strings.Contains(body, "Busiest hour") {
		t.Fatalf("missing listening clock: status %d", response.Code)
	}
}

// fixedHours212 makes the tooltip rendering test independent of the wall clock.
type fixedHours212 struct{ ReadStore }

// GetListeningFingerprint fixes the shared clock aggregate without depending on the current hour.
func (s fixedHours212) GetListeningFingerprint(context.Context, db.Timeframe, bool) (db.ListeningFingerprint, error) {
	var counts [24]int64
	counts[22] = 14
	return db.ListeningFingerprint{Hours: counts}, nil
}

// TestHourTooltips212 covers localized focus targets, axis labels and the retained table.
func TestHourTooltips212(t *testing.T) {
	store := pageStore(t)
	catalog, err := i18n.Load("../../langs")
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewHandler(fixedHours212{store}, Options{Languages: catalog, EnrichmentEnabled: func(context.Context) (bool, error) { return false, nil }})
	if err != nil {
		t.Fatal(err)
	}
	for lang, tip := range map[string]string{"en": "22h · 14 plays", "pt-BR": "22h · 14 reproduções"} {
		r := httptest.NewRequest("GET", "/alpha?period=all_time&tz=UTC", nil)
		r.AddCookie(&http.Cookie{Name: "tunetrail_language", Value: lang})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		body := w.Body.String()
		for _, label := range []string{">0h</text>", ">12h</text>", ">6h</text>", ">18h</text>", `data-tip="` + tip + `"`, `aria-label="` + tip + `"`} {
			if !strings.Contains(body, label) {
				t.Fatal("missing", label)
			}
		}
		for hour := 0; hour < 24; hour++ {
			if !strings.Contains(body, fmt.Sprintf(`data-tip="%dh ·`, hour)) {
				t.Fatal("missing hour", hour)
			}
		}
		if strings.Count(body, `class="activity-slot hour-slot" tabindex="0"`) != 24 || !strings.Contains(body, "22:00</td>") {
			t.Fatal("keyboard targets or table missing")
		}
	}
}
