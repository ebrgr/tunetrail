package webassets

import (
	"bytes"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/ebrgr/tunetrail"
	"github.com/ebrgr/tunetrail/internal/version"
)

type newsResponse struct {
	current string
	data    []byte
}

var publishedNews = sync.OnceValue(func() newsResponse {
	news := releaseNews(tunetrail.Changelog, version.Current)
	// The fixed string/bool/slice structure contains no unsupported JSON values.
	data, _ := json.Marshal(news)
	return newsResponse{current: news.Current, data: data}
})

// NewsHandler exposes only public release material, parsed and encoded once on first demand.
func NewsHandler() http.Handler { return newsHandler(publishedNews) }

// newsHandler keys shared caching by explicit version and UI language, never cookies or profiles.
func newsHandler(load func() newsResponse) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		query := r.URL.Query()
		lang := query.Get("lang")
		if len(query) != 2 || len(query["v"]) != 1 || len(query["lang"]) != 1 || (lang != "en" && lang != "pt-BR") {
			http.NotFound(w, r)
			return
		}
		news := load()
		if query.Get("v") != news.current {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Content-Language", lang)
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		w.Header().Set("ETag", `"`+digest(append([]byte(news.current+"\x00"+lang+"\x00"), news.data...))+`"`)
		http.ServeContent(assetResponse{w}, r, "", time.Time{}, bytes.NewReader(news.data))
	})
}
