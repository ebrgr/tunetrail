package webui

import (
	"net/http"

	"github.com/ebrgr/tunetrail/internal/version"
	"github.com/ebrgr/tunetrail/internal/webassets"
)

// Assets serves versioned representations of the immutable generation.
func Assets() http.Handler {
	static, news := webassets.Handler("", true), webassets.NewsHandler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Release notes share the public mount but are loaded only on demand, without profile access.
		if r.URL.Path == "/release-notes.json" {
			news.ServeHTTP(w, r)
			return
		}
		static.ServeHTTP(w, r)
	})
}

// PublicAssets preserves fixed legacy URLs without assigning them an immutable lifetime.
func PublicAssets() http.Handler { return webassets.Handler("public/", false) }

// LegacyAssets serves the fixed favicon alias with mandatory revalidation.
func LegacyAssets() http.Handler { return webassets.Handler("", false) }

// uiGeneration includes code and snapshot identity, without invalidating independent asset URLs.
func uiGeneration() (string, error) {
	s, err := webassets.Current()
	if err != nil {
		return "", err
	}
	return version.Current + "-" + s.Hash, nil
}
