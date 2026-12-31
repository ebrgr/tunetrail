package images

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/queue"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

type obj = map[string]any

// serveImage answers the HEAD validation of image URLs: "/img/missing" is a 404 (ISSUE-292).
func serveImage(w http.ResponseWriter, r *http.Request) bool {
	if !strings.HasPrefix(r.URL.Path, "/img/") {
		return false
	}
	if r.URL.Path == "/img/missing" {
		w.WriteHeader(http.StatusNotFound)
		return true
	}
	w.Header().Set("Content-Type", "image/jpeg")
	return true
}

// TestSubsonicArtistIdentity runs artist photo searches against a fake Subsonic server (ISSUE-292).
func TestSubsonicArtistIdentity(t *testing.T) {
	id := uuid.MustParse("11111111-1111-4111-8111-111111111111")
	nilID := uuid.Nil
	tests := []struct {
		name      string
		mbid      *uuid.UUID
		artist    string
		responses [][][3]string // name, image path, MBID
		queries   []string
		want      string
	}{
		{"exact name after a partial one", nil, "Alice", [][][3]string{{{"Alice Skye", "wrong"}, {"ALICE", "right"}}}, []string{"Alice"}, "right"},
		{"only other names", nil, "Alice", [][][3]string{{{"Alice Skye", "wrong"}}}, []string{"Alice"}, ""},
		{"accent difference", nil, "Thalia", [][][3]string{{{"Thalía", "wrong"}}}, []string{"Thalia"}, ""},
		{"missing name", nil, "Alice", [][][3]string{{{"", "wrong"}}}, []string{"Alice"}, ""},
		{"no results", nil, "Alice", [][][3]string{nil}, []string{"Alice"}, ""},
		{"empty requested name", nil, "", nil, nil, ""},
		{"exact name without URL", nil, "Alice", [][][3]string{{{"Alice", ""}, {"Alice Skye", "wrong"}}}, []string{"Alice"}, ""},
		{"URL that is a 404", nil, "Alice", [][][3]string{{{"Alice", "missing"}}}, []string{"Alice"}, ""},
		{"404 before a valid homonym", nil, "Alice", [][][3]string{{{"Alice", "missing"}, {"alice", "right"}}}, []string{"Alice"}, "right"},
		{"MBID match", &id, "Alice", [][][3]string{{{"Alice Skye", "wrong"}, {"Translated", "right", id.String()}}}, []string{id.String()}, "right"},
		{"MBID mismatch falls back to name", &id, "Alice", [][][3]string{{{"Alice Skye", "wrong"}}, {{"Alice", "right"}}}, []string{id.String(), "Alice"}, "right"},
		{"MBID and name both miss", &id, "Alice", [][][3]string{{{"Alice Skye", "wrong"}}, nil}, []string{id.String(), "Alice"}, ""},
		{"identical ID and name queries", &id, id.String(), [][][3]string{{{id.String(), "right"}}}, []string{id.String()}, "right"},
		{"nil UUID is not searched", &nilID, "Alice", [][][3]string{{{"Alice", "right"}}}, []string{"Alice"}, "right"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var queries []string
			var server *httptest.Server
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if serveImage(w, r) {
					return
				}
				index := len(queries)
				queries = append(queries, r.URL.Query().Get("query"))
				if r.URL.Path != "/rest/search3" || r.URL.Query().Get("artistCount") != "100" || index >= len(tt.responses) {
					t.Errorf("unexpected request: %s", r.URL)
					w.WriteHeader(500)
					return
				}
				result := obj{}
				if tt.responses[index] != nil {
					var artists []obj
					for _, a := range tt.responses[index] {
						artist := obj{"name": a[0], "musicBrainzId": a[2]}
						if a[1] != "" {
							artist["artistImageUrl"] = server.URL + "/img/" + a[1]
						}
						artists = append(artists, artist)
					}
					result["artist"] = artists
				}
				if err := json.NewEncoder(w).Encode(obj{"subsonic-response": obj{"status": "ok", "searchResult3": result}}); err != nil {
					t.Errorf("encode: %v", err)
				}
			}))
			defer server.Close()
			client := &SubsonicClient{url: server.URL, authParams: "u=test&p=value", requestQueue: queue.NewRequestQueue(100, 100)}
			defer client.Shutdown()
			log := zerolog.Nop()
			got, err := client.GetArtistImage(logger.NewContext(&log), tt.mbid, tt.artist)
			want := ""
			if tt.want != "" {
				want = server.URL + "/img/" + tt.want
			}
			if got != want || (err != nil) != (tt.want == "") {
				t.Fatalf("got %q, %v; want %q", got, err, want)
			}
			if !reflect.DeepEqual(queries, tt.queries) {
				t.Errorf("queries = %q; want %q", queries, tt.queries)
			}
		})
	}
}

// TestDeezerArtistAliasesAndPlaceholder checks that Deezer keeps trying names and never returns
// its silhouette (ISSUE-292).
func TestDeezerArtistAliasesAndPlaceholder(t *testing.T) {
	const (
		right    = "https://cdn.invalid/images/artist/abc123/1000x1000.jpg"
		empty    = "https://cdn.invalid/images/artist//1000x1000-000000-80-0-0.jpg"
		emptyMD5 = "https://cdn.invalid/images/artist/d41d8cd98f00b204e9800998ecf8427e/1000x1000-000000-80-0-0.jpg"
	)
	artist := func(name, picture string) DeezerArtist { return DeezerArtist{Name: name, PictureXL: picture} }
	tests := []struct {
		name    string
		aliases []string
		results map[string][]DeezerArtist
		queries []string
		want    string
	}{
		{"empty first search", []string{"First", "Second"}, map[string][]DeezerArtist{"Second": {artist("second", right)}}, []string{"First", "Second"}, right},
		{"empty ASCII search reaches the other names", []string{"Åsa", "Asa"}, map[string][]DeezerArtist{"Åsa": {artist("Åsa", right)}}, []string{"Asa", "Åsa"}, right},
		{"empty non-ASCII search", []string{"Åsa", "Öde"}, map[string][]DeezerArtist{"Öde": {artist("Öde", right)}}, []string{"Åsa", "Öde"}, right},
		{"only another name", []string{"Alice"}, map[string][]DeezerArtist{"Alice": {artist("Alice Skye", right)}}, []string{"Alice"}, ""},
		{"empty-hash placeholder", []string{"Alice", "Other"}, map[string][]DeezerArtist{"Alice": {artist("Alice", empty)}}, []string{"Alice", "Other"}, ""},
		{"redirected placeholder", []string{"Alice"}, map[string][]DeezerArtist{"Alice": {artist("Alice", emptyMD5)}}, []string{"Alice"}, ""},
		{"no picture field", []string{"Alice"}, map[string][]DeezerArtist{"Alice": {artist("Alice", "")}}, []string{"Alice"}, ""},
		{"placeholder before a photo", []string{"Alice"}, map[string][]DeezerArtist{"Alice": {artist("Alice", empty), artist("alice", right)}}, []string{"Alice"}, right},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var queries []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query().Get("q")
				queries = append(queries, q)
				if err := json.NewEncoder(w).Encode(DeezerArtistResponse{Data: tt.results[q]}); err != nil {
					t.Errorf("encode: %v", err)
				}
			}))
			defer server.Close()
			client := &DeezerClient{url: server.URL, requestQueue: queue.NewRequestQueue(100, 100)}
			defer client.Shutdown()
			log := zerolog.Nop()
			got, err := client.GetArtistImages(logger.NewContext(&log), tt.aliases)
			if got != tt.want || (err != nil) != (tt.want == "") {
				t.Fatalf("got %q, %v; want %q", got, err, tt.want)
			}
			if !reflect.DeepEqual(queries, tt.queries) {
				t.Errorf("queries = %q; want %q", queries, tt.queries)
			}
		})
	}
}

// TestLastFMArtistIdentity checks the returned name and the star placeholder (ISSUE-292).
func TestLastFMArtistIdentity(t *testing.T) {
	tests := []struct{ name, returned, picture, want string }{
		{"same name in another case", "ALICE", "photo", "photo"},
		{"autocorrected to another artist", "Alice Skye", "photo", ""},
		{"no name returned", "", "photo", ""},
		{"star placeholder", "Alice", lastFMPlaceholderHash, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var server *httptest.Server
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if serveImage(w, r) {
					return
				}
				images := []obj{{"size": "medium", "#text": server.URL + "/img/" + tt.picture}}
				if err := json.NewEncoder(w).Encode(obj{"artist": obj{"name": tt.returned, "image": images}}); err != nil {
					t.Errorf("encode: %v", err)
				}
			}))
			defer server.Close()
			client := &LastFMClient{baseUrl: server.URL + "/2.0/", requestQueue: queue.NewRequestQueue(100, 100)}
			defer client.Shutdown()
			log := zerolog.Nop()
			got, err := client.GetArtistImage(logger.NewContext(&log), nil, "Alice")
			want := ""
			if tt.want != "" {
				want = server.URL + "/img/" + tt.want
			}
			if got != want || (err != nil) != (tt.want == "") {
				t.Fatalf("got %q, %v; want %q", got, err, want)
			}
		})
	}
}

// TestArtistImageFallsThroughSources checks the whole chain: a Subsonic partial match and a Deezer
// silhouette are both skipped, and nothing is returned when Last.fm has another artist (ISSUE-292).
func TestArtistImageFallsThroughSources(t *testing.T) {
	for _, lastFMName := range []string{"Alice", "Alice Skye"} {
		t.Run(lastFMName, func(t *testing.T) {
			var server *httptest.Server
			var asked []string
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if serveImage(w, r) {
					return
				}
				asked = append(asked, r.URL.Path)
				var body any
				switch r.URL.Path {
				case "/rest/search3":
					body = obj{"subsonic-response": obj{"searchResult3": obj{"artist": []obj{{"name": "Alice Skye", "artistImageUrl": server.URL + "/img/wrong"}}}}}
				case "/search/artist":
					body = DeezerArtistResponse{Data: []DeezerArtist{{Name: "Alice", PictureXL: server.URL + "/images/artist//x.jpg"}}}
				default:
					body = obj{"artist": obj{"name": lastFMName, "image": []obj{{"size": "medium", "#text": server.URL + "/img/lastfm"}}}}
				}
				if err := json.NewEncoder(w).Encode(body); err != nil {
					t.Errorf("encode: %v", err)
				}
			}))
			defer server.Close()
			previous := imgsrc
			defer func() { imgsrc = previous }()
			subsonic := &SubsonicClient{url: server.URL, requestQueue: queue.NewRequestQueue(100, 100)}
			deezer := &DeezerClient{url: server.URL, requestQueue: queue.NewRequestQueue(100, 100)}
			lastfm := &LastFMClient{baseUrl: server.URL + "/2.0/", requestQueue: queue.NewRequestQueue(100, 100)}
			defer subsonic.Shutdown()
			defer deezer.Shutdown()
			defer lastfm.Shutdown()
			imgsrc = ImageSource{subsonicEnabled: true, subsonicC: subsonic, deezerEnabled: true, deezerC: deezer, lastfmEnabled: true, lastfmC: lastfm}
			log := zerolog.Nop()
			got, err := GetArtistImage(logger.NewContext(&log), ArtistImageOpts{Aliases: []string{"Alice"}})
			want := ""
			if lastFMName == "Alice" {
				want = server.URL + "/img/lastfm"
			}
			if err != nil || got != want {
				t.Fatalf("got %q, %v; want %q", got, err, want)
			}
			if wantAsked := []string{"/rest/search3", "/search/artist", "/2.0/"}; !reflect.DeepEqual(asked, wantAsked) {
				t.Errorf("asked = %q; want %q", asked, wantAsked)
			}
		})
	}
}

// TestArtistMBIDFallback exercises providers that return namesakes, omit IDs, or fail.
func TestArtistMBIDFallback(t *testing.T) {
	id, other, zero := uuid.New(), uuid.New(), uuid.Nil
	type answer struct {
		id, photo string
		status    int
		apiError  bool
	}
	for _, provider := range []string{"Navidrome", "Last.fm"} {
		t.Run(provider, func(t *testing.T) {
			for _, tt := range []struct {
				name      string
				id        *uuid.UUID
				byID      answer
				byName    answer
				wantPhoto string
				wantCalls []string
			}{
				{"exact ID takes priority", &id, answer{id: strings.ToUpper(id.String()), photo: "right"}, answer{id: other.String(), photo: "wrong"}, "right", []string{id.String()}},
				{"missing ID", nil, answer{}, answer{photo: "right"}, "right", []string{"Alice"}},
				{"zero ID", &zero, answer{}, answer{photo: "right"}, "right", []string{"Alice"}},
				{"not found", &id, answer{}, answer{photo: "right"}, "right", []string{id.String(), "Alice"}},
				{"HTTP failure", &id, answer{status: http.StatusBadGateway}, answer{photo: "right"}, "right", []string{id.String(), "Alice"}},
				{"API failure", &id, answer{apiError: true}, answer{photo: "right"}, "right", []string{id.String(), "Alice"}},
				{"ID lookup ignored", &id, answer{photo: "unverified"}, answer{id: zero.String(), photo: "right"}, "right", []string{id.String(), "Alice"}},
				{"other ID then exact ID by name", &id, answer{id: other.String(), photo: "wrong"}, answer{id: id.String(), photo: "right"}, "right", []string{id.String(), "Alice"}},
				{"other ID in both answers", &id, answer{id: other.String(), photo: "wrong"}, answer{id: other.String(), photo: "wrong"}, "", []string{id.String(), "Alice"}},
				{"photo unavailable by ID", &id, answer{id: id.String(), photo: "missing"}, answer{photo: "right"}, "right", []string{id.String(), "Alice"}},
				{"API errors echoing key", &id, answer{apiError: true}, answer{apiError: true}, "", []string{id.String(), "Alice"}},
			} {
				t.Run(tt.name, func(t *testing.T) {
					const secret = "fictional-key-104"
					var calls []string
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if serveImage(w, r) {
							if r.URL.Path != "/img/missing" && r.URL.Path != "/img/"+tt.wantPhoto {
								t.Error("attempted to validate a photo without a matching identity")
							}
							return
						}
						params := r.URL.Query()
						query := params.Get("query")
						if provider == "Last.fm" {
							query = params.Get("mbid")
							if query == "" {
								query = params.Get("artist")
							}
						}
						calls = append(calls, query)
						a := tt.byName
						if query != "Alice" {
							a = tt.byID
						}
						if a.status != 0 {
							w.WriteHeader(a.status)
							return
						}
						var body obj
						photo := "http://" + r.Host + "/img/" + a.photo
						if provider == "Navidrome" {
							result := obj{"status": "ok"}
							if a.apiError {
								result = obj{"status": "failed", "error": obj{"code": 70, "message": secret}}
							} else if a.photo != "" {
								result["searchResult3"] = obj{"artist": []obj{{"name": "Alice", "musicBrainzId": a.id, "artistImageUrl": photo}}}
							}
							body = obj{"subsonic-response": result}
						} else {
							body = obj{}
							if a.apiError {
								body = obj{"error": 6, "message": secret}
							} else if a.photo != "" {
								body["artist"] = obj{"name": "Alice", "mbid": a.id, "image": []obj{{"size": "medium", "#text": photo}}}
							}
						}
						if err := json.NewEncoder(w).Encode(body); err != nil {
							t.Errorf("encode: %v", err)
						}
					}))
					defer server.Close()

					var logs strings.Builder
					log := zerolog.New(&logs)
					ctx := logger.NewContext(&log)
					requests := queue.NewRequestQueue(100, 100)
					defer requests.Shutdown()
					var got string
					var err error
					if provider == "Navidrome" {
						c := &SubsonicClient{url: server.URL, authParams: "apiKey=" + secret, requestQueue: requests}
						got, err = c.GetArtistImage(ctx, tt.id, "Alice")
					} else {
						c := &LastFMClient{baseUrl: server.URL, apiKey: secret, requestQueue: requests}
						got, err = c.GetArtistImage(ctx, tt.id, "Alice")
					}
					want := ""
					if tt.wantPhoto != "" {
						want = server.URL + "/img/" + tt.wantPhoto
					}
					if strings.Contains(logs.String(), secret) || err != nil && strings.Contains(err.Error(), secret) {
						t.Fatal("provider exposed a credential")
					}
					if got != want || (err != nil) != (want == "") {
						t.Fatalf("got %q, %v; want %q", got, err, want)
					}
					if !reflect.DeepEqual(calls, tt.wantCalls) {
						t.Errorf("queries = %q; want %q", calls, tt.wantCalls)
					}
				})
			}
		})
	}
}

// TestLastFMAlbumFailureLogs identifies Last.fm on both lines without echoing API errors.
func TestLastFMAlbumFailureLogs(t *testing.T) {
	const secret = "fictional-album-key-104"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewEncoder(w).Encode(obj{"error": 6, "message": r.URL.Query().Get("api_key")}); err != nil {
			t.Errorf("encode: %v", err)
		}
	}))
	defer server.Close()
	client := &LastFMClient{baseUrl: server.URL, apiKey: secret, requestQueue: queue.NewRequestQueue(100, 100)}
	defer client.Shutdown()
	previous := imgsrc
	defer func() { imgsrc = previous }()
	imgsrc = ImageSource{lastfmEnabled: true, lastfmC: client}

	var logs strings.Builder
	log := zerolog.New(&logs)
	_, err := GetAlbumImage(logger.NewContext(&log), AlbumImageOpts{Artists: []string{"Alice"}, Album: "Fixture"})
	if err != nil {
		t.Fatal(err)
	}
	if output := logs.String(); strings.Count(output, "Last.fm") != 2 ||
		strings.Contains(output, "Subsonic") || strings.Contains(output, secret) {
		t.Fatal("album lookup logs should name Last.fm and omit the API key")
	}
}
