package webui

import (
	"strings"
	"testing"

	"github.com/ebrgr/tunetrail/internal/adminweb"
)

// TestMetadataRankingRoutes checks scoped tables, return links and protected documents.
func TestMetadataRankingRoutes(t *testing.T) {
	s := pageStore(t)
	if err := s.Exec(`INSERT INTO metadata_sources VALUES(101,'manual','test'); INSERT INTO descriptive_metadata(profile_id,occurrence_id,source_id,kind,value,observed_at) VALUES(1,1,101,'genre','Fictional Rock','2026'),(1,1,101,'recording_year','1985','2026')`); err != nil {
		t.Fatal(err)
	}
	h, err := NewHandler(s, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"genres", "decades", "countries"} {
		path := "/alpha/chart/top/" + kind + "?period=all_time&tz=UTC"
		if !IsPage("/alpha/chart/top/"+kind) || adminweb.SafeReturn(path) != path {
			t.Fatal("route or return rejected", path)
		}
		response := pageRequest(h, path)
		if response.Code != 200 {
			t.Fatalf("%s: %d", path, response.Code)
		}
		if !strings.Contains(response.Body.String(), "of 3 listens") {
			t.Fatal("coverage missing", path)
		}
		if err := s.Exec(`UPDATE listening_profiles SET require_login=1 WHERE id=1`); err != nil {
			t.Fatal(err)
		}
		for _, suffix := range []string{"", "&partial=1"} {
			denied := pageRequest(h, path+suffix)
			if denied.Code != 404 || denied.Header().Get("Cache-Control") != "private, no-store" {
				t.Fatal("protected route exposed", path)
			}
		}
		if err := s.Exec(`UPDATE listening_profiles SET require_login=0 WHERE id=1`); err != nil {
			t.Fatal(err)
		}
	}
}
