package catalog

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/images"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type artistPhotoTransport func(*http.Request) (*http.Response, error)

// RoundTrip sends provider and photo requests to the local fixture.
func (f artistPhotoTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

// TestNamesakeArtistPhotos checks the saved photo through each catalog entry point.
func TestNamesakeArtistPhotos(t *testing.T) {
	const sharedName = "Fictional Namesake"
	first, second := uuid.New(), uuid.New()
	for _, provider := range []string{"Navidrome", "Last.fm"} {
		t.Run(provider, func(t *testing.T) {
			for _, flow := range []string{"page", "startup", "creation", "mapped creation", "name-only creation"} {
				t.Run(flow, func(t *testing.T) {
					ctx := t.Context()
					store, _, _ := fictionalCatalog(t, 0)
					var mu sync.Mutex
					var queries []string
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if strings.HasPrefix(r.URL.Path, "/photo/") {
							w.Header().Set("Content-Type", "image/jpeg")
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
						mu.Lock()
						queries = append(queries, query)
						mu.Unlock()

						// A name search cannot distinguish these artists and always returns the first.
						id := first
						if query == second.String() {
							id = second
						}
						source := "http://" + r.Host + "/photo/" + id.String()
						type fields = map[string]any
						body := fields{"artist": fields{"name": sharedName, "mbid": id.String(),
							"image": []fields{{"size": "medium", "#text": source}}}}
						if provider == "Navidrome" {
							artist := fields{"name": sharedName, "musicBrainzId": id.String(), "artistImageUrl": source}
							body = fields{"subsonic-response": fields{"status": "ok", "searchResult3": fields{"artist": []fields{artist}}}}
						}
						if err := json.NewEncoder(w).Encode(body); err != nil {
							t.Errorf("encode fake artist: %v", err)
						}
					}))
					t.Cleanup(server.Close)
					useArtistPhotoServer(t, server, provider)

					checkPhoto := func(artistID int32, mbid uuid.UUID) {
						t.Helper()
						record, err := store.ImageRecord(ctx, "artist", artistID)
						require.NoError(t, err)
						require.NotEmpty(t, record.Image)
						require.Equal(t, server.URL+"/photo/"+mbid.String(), record.Source)
					}

					switch flow {
					case "creation":
						credits := &mbz.MbzMockCaller{Artists: map[uuid.UUID]*mbz.MusicBrainzArtist{
							first: {Name: sharedName}, second: {Name: sharedName},
						}}
						var ids []int32
						for _, mbid := range []uuid.UUID{first, second} {
							artists, err := AssociateArtists(ctx, store, AssociateArtistsOpts{
								ArtistMbzIDs: []uuid.UUID{mbid}, ArtistNames: []string{sharedName}, Mbzc: credits, SkipCacheImage: true,
							})
							require.NoError(t, err)
							require.Len(t, artists, 1)
							checkPhoto(artists[0].ID, mbid)
							ids = append(ids, artists[0].ID)
						}
						require.NotEqual(t, ids[0], ids[1])
					case "mapped creation":
						// The mapping supplies the ID while MusicBrainz is unavailable.
						opts := AssociateArtistsOpts{
							ArtistMbidMap: []ArtistMbidMap{{Artist: sharedName, Mbid: second}},
							Mbzc:          &mbz.MbzErrorCaller{}, SkipCacheImage: true, LocalOnly: true,
						}
						_, err := AssociateArtists(ctx, store, opts)
						require.ErrorIs(t, err, errNeedsLookup)
						opts.LocalOnly = false
						artists, err := AssociateArtists(ctx, store, opts)
						require.NoError(t, err)
						require.Len(t, artists, 1)
						require.Equal(t, &second, artists[0].MbzID)
						checkPhoto(artists[0].ID, second)
					case "name-only creation":
						artists, err := AssociateArtists(ctx, store, AssociateArtistsOpts{
							ArtistMbzIDs: []uuid.UUID{second}, ArtistNames: []string{sharedName},
							Mbzc: &mbz.MbzErrorCaller{}, SkipCacheImage: true,
						})
						require.NoError(t, err)
						require.Len(t, artists, 1)
						require.Nil(t, artists[0].MbzID)
						checkPhoto(artists[0].ID, first)
					default:
						one, err := store.SaveArtist(ctx, db.SaveArtistOpts{Name: sharedName, MusicBrainzID: first})
						require.NoError(t, err)
						two, err := store.SaveArtist(ctx, db.SaveArtistOpts{Name: sharedName, MusicBrainzID: second})
						require.NoError(t, err)
						if flow == "page" {
							fetcher := NewImageFetcher(store, nil)
							fetcher.Start(ctx)
							t.Cleanup(func() { <-fetcher.Shutdown() })
							fetcher.Request("artist", one.ID)
							fetcher.Request("artist", two.ID)
							require.Eventually(t, func() bool {
								fetcher.mu.Lock()
								defer fetcher.mu.Unlock()
								return len(fetcher.pending) == 0
							}, 5*time.Second, 10*time.Millisecond)
							// A page read with both photos already stored skips the providers.
							fetcher.run(ctx, imageRequest{kind: "artist", id: one.ID})
							fetcher.run(ctx, imageRequest{kind: "artist", id: two.ID})
						} else {
							require.NoError(t, FetchMissingArtistImages(ctx, store))
							require.NoError(t, FetchMissingArtistImages(ctx, store))
						}
						checkPhoto(one.ID, first)
						checkPhoto(two.ID, second)
					}

					wantQueries := []string{first.String(), second.String()}
					switch flow {
					case "mapped creation":
						wantQueries = []string{second.String()}
					case "name-only creation":
						wantQueries = []string{sharedName}
					}
					mu.Lock()
					gotQueries := append([]string(nil), queries...)
					mu.Unlock()
					require.ElementsMatch(t, wantQueries, gotQueries)
				})
			}
		})
	}
}

// useArtistPhotoServer replaces provider endpoints for the duration of the catalog flow.
func useArtistPhotoServer(t *testing.T, server *httptest.Server, provider string) {
	t.Helper()
	target, err := url.Parse(server.URL)
	require.NoError(t, err)
	transport := http.DefaultTransport
	http.DefaultTransport = artistPhotoTransport(func(r *http.Request) (*http.Response, error) {
		req := r.Clone(r.Context())
		req.URL.Scheme, req.URL.Host = target.Scheme, target.Host
		req.Host = target.Host
		return transport.RoundTrip(req)
	})
	oldLookup := lookupArtistImage
	t.Cleanup(func() {
		http.DefaultTransport = transport
		lookupArtistImage = oldLookup
	})

	var fetch func(context.Context, *uuid.UUID, string) (string, error)
	if provider == "Navidrome" {
		client := images.NewSubsonicClient()
		t.Cleanup(client.Shutdown)
		fetch = client.GetArtistImage
	} else {
		client := images.NewLastFMClient()
		t.Cleanup(client.Shutdown)
		fetch = client.GetArtistImage
	}
	lookupArtistImage = func(ctx context.Context, opts images.ArtistImageOpts) (string, error) {
		return fetch(ctx, opts.MBID, opts.Aliases[0])
	}
}
