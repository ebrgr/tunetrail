package images

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/queue"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

// TestSubsonicAlbumIdentity runs album cover searches against a fake Subsonic server (ISSUE-288).
func TestSubsonicAlbumIdentity(t *testing.T) {
	type album = map[string]any
	candidate := func(name, artist, cover string) album {
		return album{"name": name, "artist": artist, "coverArt": cover}
	}
	id := uuid.MustParse("11111111-1111-4111-8111-111111111111")
	nilID := uuid.Nil
	wrong := candidate("Pathways", "Other Artist", "wrong")
	right := candidate("PATHWAYS", "MELTT", "right")
	byID := album{"name": "Translated", "artist": "Someone", "coverArt": "right", "musicBrainzId": id.String()}
	multi := album{"name": "Pathways", "artist": "First & Meltt", "coverArt": "right",
		"artists": []album{{"name": "First"}, {"name": "Meltt"}}}
	tests := []struct {
		name      string
		mbid      *uuid.UUID
		artists   []string
		album     string
		responses [][]album // nil omits the album key
		queries   []string
		want      string
	}{
		{"match after a homonym", nil, []string{"Meltt"}, "Pathways", [][]album{{wrong, right}}, []string{"Pathways"}, "right"},
		{"only another artist", nil, []string{"Meltt"}, "Pathways", [][]album{{wrong}}, []string{"Pathways"}, ""},
		{"another title", nil, []string{"Meltt"}, "Pathways", [][]album{{candidate("Pathways II", "Meltt", "x")}}, []string{"Pathways"}, ""},
		{"second supplied artist", nil, []string{"First", "Meltt"}, "Pathways", [][]album{{right}}, []string{"Pathways"}, "right"},
		{"listed artist of a joint credit", nil, []string{"Meltt"}, "Pathways", [][]album{{multi}}, []string{"Pathways"}, "right"},
		{"joint credit without artist list", nil, []string{"Meltt"}, "Pathways", [][]album{{candidate("Pathways", "First & Meltt", "x")}}, []string{"Pathways"}, ""},
		{"various artists not supplied", nil, []string{"Meltt"}, "Pathways", [][]album{{candidate("Pathways", "Various Artists", "x")}}, []string{"Pathways"}, ""},
		{"various artists supplied", nil, []string{"Various Artists"}, "Pathways", [][]album{{candidate("Pathways", "various artists", "right")}}, []string{"Pathways"}, "right"},
		{"empty cover before a valid one", nil, []string{"Meltt"}, "Pathways", [][]album{{candidate("Pathways", "Meltt", ""), right}}, []string{"Pathways"}, "right"},
		{"no artists", nil, nil, "Pathways", [][]album{{right}}, []string{"Pathways"}, ""},
		{"no title", nil, []string{"Meltt"}, "", nil, nil, ""},
		{"MBID match after another result", &id, []string{"Meltt"}, "Pathways", [][]album{{wrong, byID}}, []string{id.String()}, "right"},
		{"MBID mismatch falls back", &id, []string{"Meltt"}, "Pathways", [][]album{{wrong}, {right}}, []string{id.String(), "Pathways"}, "right"},
		{"MBID results do not leak", &id, []string{"Other Artist"}, "Pathways", [][]album{{wrong}, nil}, []string{id.String(), "Pathways"}, ""},
		{"nil UUID is not searched", &nilID, []string{"Meltt"}, "Pathways", [][]album{{right}}, []string{"Pathways"}, "right"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var queries []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				index := len(queries)
				queries = append(queries, r.URL.Query().Get("query"))
				if r.URL.Path != "/rest/search3" || r.URL.Query().Get("albumCount") != "100" || index >= len(tt.responses) {
					t.Errorf("unexpected request: %s", r.URL)
					w.WriteHeader(500)
					return
				}
				result := album{}
				if tt.responses[index] != nil {
					result["album"] = tt.responses[index]
				}
				if err := json.NewEncoder(w).Encode(album{"subsonic-response": album{"status": "ok", "searchResult3": result}}); err != nil {
					t.Errorf("encode: %v", err)
				}
			}))
			defer server.Close()
			client := &SubsonicClient{url: server.URL, authParams: "u=test&p=value", requestQueue: queue.NewRequestQueue(100, 100)}
			defer client.Shutdown()
			log := zerolog.Nop()
			got, err := client.GetAlbumImage(logger.NewContext(&log), tt.mbid, tt.artists, tt.album)
			want := ""
			if tt.want != "" {
				want = server.URL + "/rest/getCoverArt?u=test&p=value&id=" + tt.want + "&v=1.13.0&c=tunetrail"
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

// TestSubsonicMissFallsBackToNextSource checks that an unmatched Subsonic search lets Deezer answer.
func TestSubsonicMissFallsBackToNextSource(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := `{"subsonic-response":{"status":"ok","searchResult3":{"album":[{"name":"Pathways","artist":"Other","coverArt":"wrong"}]}}}`
		if r.URL.Path == "/search/album" {
			body = `{"data":[{"title":"Pathways","artist":{"name":"Meltt"},"cover_xl":"https://right.invalid/cover"}]}`
		}
		w.Write([]byte(body))
	}))
	defer server.Close()
	previous := imgsrc
	defer func() { imgsrc = previous }()
	subsonic := &SubsonicClient{url: server.URL, requestQueue: queue.NewRequestQueue(100, 100)}
	deezer := &DeezerClient{url: server.URL, requestQueue: queue.NewRequestQueue(100, 100)}
	defer subsonic.Shutdown()
	defer deezer.Shutdown()
	imgsrc = ImageSource{subsonicEnabled: true, subsonicC: subsonic, deezerEnabled: true, deezerC: deezer}
	log := zerolog.Nop()
	got, err := GetAlbumImage(logger.NewContext(&log), AlbumImageOpts{Artists: []string{"Meltt"}, Album: "Pathways"})
	if err != nil || got != "https://right.invalid/cover" {
		t.Fatalf("got %q, %v; want the Deezer cover", got, err)
	}
}
