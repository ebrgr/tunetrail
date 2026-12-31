package webassets

import "testing"

// TestUpdateHiddenFromVisitors guards the audience; the available release itself is tested in updatecheck.
func TestUpdateHiddenFromVisitors(t *testing.T) {
	if (Nav{}).Update() != nil {
		t.Fatal("a visitor received the update notice")
	}
}
