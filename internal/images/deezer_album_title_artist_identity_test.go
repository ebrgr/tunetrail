package images

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/queue"
	"github.com/rs/zerolog"
)

// TestDeezerAlbumIdentity exercises searches against a fake API without downloading covers.
func TestDeezerAlbumIdentity(t *testing.T) {
	candidate := func(title, artist, cover string) DeezerAlbum {
		return DeezerAlbum{Title: title, Artist: DeezerArtist{Name: artist}, CoverXL: cover}
	}
	wrong := candidate("Pathways", "Other Artist", "https://wrong.invalid/cover")
	right := candidate("PATHWAYS", "MELTT", "https://right.invalid/cover")
	tests := []struct {
		name      string
		artists   []string
		album     string
		responses [][]DeezerAlbum
		queries   []string
		want      string
	}{
		{"Meltt combined search", []string{"Meltt"}, "Pathways", [][]DeezerAlbum{{wrong, right}}, []string{"Meltt Pathways"}, right.CoverXL},
		{"Meltt title fallback", []string{"Meltt"}, "Pathways", [][]DeezerAlbum{{wrong}, {wrong, right}}, []string{"Meltt Pathways", "Pathways"}, right.CoverXL},
		{"wrong artist in both searches", []string{"Meltt"}, "Pathways", [][]DeezerAlbum{{wrong}, {wrong}}, []string{"Meltt Pathways", "Pathways"}, ""},
		{"wrong title", []string{"Meltt"}, "Pathways", [][]DeezerAlbum{{candidate("Other", "Meltt", right.CoverXL)}, {}}, []string{"Meltt Pathways", "Pathways"}, ""},
		{"second credited artist", []string{"First", "Meltt"}, "Pathways", [][]DeezerAlbum{{}, {right}}, []string{"First Pathways", "Meltt Pathways"}, right.CoverXL},
		{"various artists not credited", []string{"Meltt"}, "Pathways", [][]DeezerAlbum{{candidate("Pathways", "Various Artists", right.CoverXL)}, {}}, []string{"Meltt Pathways", "Pathways"}, ""},
		{"various artists credited", []string{"Various Artists"}, "Pathways", [][]DeezerAlbum{{candidate("Pathways", "various artists", right.CoverXL)}}, []string{"Various Artists Pathways"}, right.CoverXL},
		{"accent difference", []string{"Meltt"}, "Pathways", [][]DeezerAlbum{{candidate("Pathways", "Méltt", right.CoverXL)}, {}}, []string{"Meltt Pathways", "Pathways"}, ""},
		{"punctuation difference", []string{"Meltt"}, "Pathways", [][]DeezerAlbum{{candidate("Pathways!", "Meltt", right.CoverXL)}, {}}, []string{"Meltt Pathways", "Pathways"}, ""},
		{"missing artist", []string{"Meltt"}, "Pathways", [][]DeezerAlbum{{candidate("Pathways", "", right.CoverXL)}, {}}, []string{"Meltt Pathways", "Pathways"}, ""},
		{"no requested artists", nil, "Pathways", [][]DeezerAlbum{{right}}, []string{"Pathways"}, ""},
		{"missing cover before valid result", []string{"Meltt"}, "Pathways", [][]DeezerAlbum{{candidate("Pathways", "Meltt", ""), right}}, []string{"Meltt Pathways"}, right.CoverXL},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var queries []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/search/album" {
					t.Errorf("unexpected path: %s", r.URL.Path)
				}
				index := len(queries)
				queries = append(queries, r.URL.Query().Get("q"))
				if index >= len(tt.responses) {
					t.Errorf("unexpected request: %s", r.URL)
					w.WriteHeader(500)
					return
				}
				if err := json.NewEncoder(w).Encode(DeezerAlbumResponse{Data: tt.responses[index]}); err != nil {
					t.Errorf("encode: %v", err)
				}
			}))
			defer server.Close()
			client := &DeezerClient{url: server.URL, requestQueue: queue.NewRequestQueue(100, 100)}
			defer client.Shutdown()
			log := zerolog.Nop()
			got, err := client.GetAlbumImages(logger.NewContext(&log), tt.artists, tt.album)
			if got != tt.want || (err != nil) != (tt.want == "") {
				t.Fatalf("got %q, %v; want %q", got, err, tt.want)
			}
			if !reflect.DeepEqual(queries, tt.queries) {
				t.Errorf("queries = %q; want %q", queries, tt.queries)
			}
		})
	}
}
