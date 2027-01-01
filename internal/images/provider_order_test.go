package images

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"

	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/queue"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

type coverArchiveTransport struct {
	base    http.RoundTripper
	archive *url.URL
}

// RoundTrip routes only the archive's requests to the local fixture.
func (tr coverArchiveTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host == "coverartarchive.org" {
		r = r.Clone(r.Context())
		r.URL.Scheme, r.URL.Host = tr.archive.Scheme, tr.archive.Host
	}
	return tr.base.RoundTrip(r)
}

// TestAlbumProviderOrder fixes the current order, including both archive IDs and skipped lookups.
func TestAlbumProviderOrder(t *testing.T) {
	const userAgent = "TuneTrail/test ( https://github.com/ebrgr/tunetrail )"
	release, group, zero := uuid.New(), uuid.New(), uuid.Nil
	releasePath := "/release/" + release.String() + "/front"
	groupPath := "/release-group/" + group.String() + "/front"
	deezerCover := "https://fixture.invalid/cover"
	for _, tt := range []struct {
		name       string
		ids        bool
		artists    []string
		archiveHit string
		want       string
		calls      []string
	}{
		{"release wins", true, []string{"Alice"}, releasePath, caaBaseUrl + releasePath, []string{"/rest/search3", releasePath}},
		{"group wins after release miss", true, []string{"Alice"}, groupPath, caaBaseUrl + groupPath, []string{"/rest/search3", releasePath, groupPath}},
		{"archive and Last.fm fail", true, []string{"Alice"}, "", deezerCover, []string{"/rest/search3", releasePath, groupPath, "/lastfm", "/lastfm", "/search/album"}},
		{"zero and missing IDs", false, []string{"Alice"}, "", deezerCover, []string{"/rest/search3", "/lastfm", "/lastfm", "/search/album"}},
		{"no credited artist", false, nil, "", "", []string{"/rest/search3", "/search/album"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			calls := make(chan string, 10)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls <- r.URL.Path
				switch r.URL.Path {
				case tt.archiveHit:
					if r.UserAgent() != userAgent {
						w.WriteHeader(http.StatusForbidden)
						return
					}
					if r.Method != http.MethodHead {
						t.Errorf("archive method = %s", r.Method)
					}
				case "/rest/search3", "/lastfm":
					w.WriteHeader(http.StatusBadGateway)
				case "/search/album":
					_, _ = w.Write([]byte(`{"data":[{"title":"Record","artist":{"name":"Alice"},"cover_xl":"https://fixture.invalid/cover"}]}`))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			archive, err := url.Parse(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			base := http.DefaultTransport
			http.DefaultTransport = coverArchiveTransport{base, archive}
			defer func() { http.DefaultTransport = base }()
			subsonic := &SubsonicClient{url: server.URL, requestQueue: queue.NewRequestQueue(100, 100)}
			deezer := &DeezerClient{url: server.URL, requestQueue: queue.NewRequestQueue(100, 100)}
			lastfm := &LastFMClient{baseUrl: server.URL + "/lastfm", requestQueue: queue.NewRequestQueue(100, 100)}
			registry := NewConfiguredRegistry(ImageSourceOpts{EnableCAA: true, UserAgent: userAgent})
			registerSubsonic(registry, subsonic)
			registerDeezer(registry, deezer)
			registerLastFM(registry, lastfm)
			defer registry.Shutdown()
			opts := AlbumImageOpts{Artists: tt.artists, Album: "Record", ReleaseMbzID: &zero}
			if tt.ids {
				opts.ReleaseMbzID, opts.ReleaseGroupMbzID = &release, &group
			}
			log := zerolog.Nop()
			got, err := registry.GetAlbumImage(logger.NewContext(&log), opts)
			if got != tt.want || (err != nil) != (tt.want == "") {
				t.Fatalf("image = %q, %v; want %q", got, err, tt.want)
			}
			close(calls)
			var paths []string
			for path := range calls {
				paths = append(paths, path)
			}
			if !slices.Equal(paths, tt.calls) {
				t.Errorf("calls = %v; want %v", paths, tt.calls)
			}
		})
	}
}
