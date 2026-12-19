package webui

import (
	"strings"

	"github.com/ebrgr/tunetrail/internal/webassets"
	"golang.org/x/text/language"
)

// countryFlagURL returns only an existing versioned local 4x3 URL for a recognized two-letter country code.
func countryFlagURL(code string) string {
	code = strings.TrimSpace(code)
	if len(code) != 2 {
		return ""
	}
	region, err := language.ParseRegion(code)
	if err != nil || !region.IsCountry() {
		return ""
	}
	name := "flag-icons/4x3/" + strings.ToLower(region.String()) + ".svg"
	snapshot, err := webassets.Current()
	if err != nil {
		// NewHandler validates the snapshot; standalone callers can safely omit optional decoration.
		return ""
	}
	url, err := snapshot.AssetURL("/web-assets", name)
	if err != nil {
		return ""
	}
	return url
}
