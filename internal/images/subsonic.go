package images

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/ebrgr/tunetrail/internal/imagefetch"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/settings"
	"github.com/ebrgr/tunetrail/queue"
	"github.com/google/uuid"
)

type SubsonicClient struct {
	url          string
	userAgent    string
	authParams   string
	requestQueue *queue.RequestQueue
}

type SubsonicAlbumResponse struct {
	SubsonicResponse struct {
		Status        string `json:"status"`
		SearchResult3 struct {
			Album []subsonicImageAlbum `json:"album"`
		} `json:"searchResult3"`
	} `json:"subsonic-response"`
}

// subsonicImageAlbum holds the identity fields of a search3 album (ISSUE-288).
// Artists is the OpenSubsonic per-artist list; plain Subsonic servers omit it.
type subsonicImageAlbum struct {
	Name     string `json:"name"`
	CoverArt string `json:"coverArt"`
	Artist   string `json:"artist"`
	Artists  []struct {
		Name string `json:"name"`
	} `json:"artists"`
	MBID string `json:"musicBrainzId"`
}

// creditedTo reports whether the album credit, or one of its listed artists, equals a supplied name.
func (a subsonicImageAlbum) creditedTo(names []string) bool {
	for _, name := range names {
		if name == "" {
			continue
		}
		if strings.EqualFold(a.Artist, name) {
			return true
		}
		for _, artist := range a.Artists {
			if strings.EqualFold(artist.Name, name) {
				return true
			}
		}
	}
	return false
}

type SubsonicArtistResponse struct {
	SubsonicResponse struct {
		Status        string `json:"status"`
		SearchResult3 struct {
			Artist []subsonicImageArtist `json:"artist"`
		} `json:"searchResult3"`
	} `json:"subsonic-response"`
}

// subsonicImageArtist holds the identity fields of a search3 artist (ISSUE-292).
type subsonicImageArtist struct {
	Name           string `json:"name"`
	ArtistImageUrl string `json:"artistImageUrl"`
	MBID           string `json:"musicBrainzId"`
}

// subsonicClient is the client name the Subsonic server records for these requests (ISSUE-111).
const subsonicClient = "tunetrail"

// The pages are wide because common titles ("Ao Vivo") and short artist names push the
// right result past the first ones (ISSUE-288, ISSUE-292).
const (
	subsonicAlbumSearchFmtStr  = "/rest/search3?%s&f=json&query=%s&v=1.13.0&c=" + subsonicClient + "&artistCount=0&songCount=0&albumCount=100"
	subsonicArtistSearchFmtStr = "/rest/search3?%s&f=json&query=%s&v=1.13.0&c=" + subsonicClient + "&artistCount=100&songCount=0&albumCount=0"
	subsonicCoverArtFmtStr     = "/rest/getCoverArt?%s&id=%s&v=1.13.0&c=" + subsonicClient
)

// NewSubsonicClient receives the server address and its credentials from the caller (#112). The
// parameters are normalized because the request formats above add f, v and c themselves (#97).
func NewSubsonicClient(baseURL, params, userAgent string) *SubsonicClient {
	ret := new(SubsonicClient)
	ret.url = baseURL
	ret.userAgent = userAgent
	// Startup already refused malformed parameters, so an error cannot reach this point.
	ret.authParams, _ = settings.SubsonicQuery(params)
	ret.requestQueue = queue.NewRequestQueue(5, 5)
	return ret
}

// Shutdown cancels pending provider requests without closing a live channel.
func (c *SubsonicClient) Shutdown() { c.requestQueue.Shutdown() }

// queue propagates caller and shutdown cancellation through the HTTP request.
func (c *SubsonicClient) queue(ctx context.Context, req *http.Request) ([]byte, error) {
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Accept", "application/json")
	result := <-c.requestQueue.EnqueueContext(ctx, func(jobCtx context.Context, client *http.Client) queue.RequestResult {
		resp, err := client.Do(req.WithContext(jobCtx))
		if err != nil {
			if jobCtx.Err() != nil {
				return queue.RequestResult{Err: jobCtx.Err()}
			}
			return queue.RequestResult{Err: fmt.Errorf("upstream request failed")}
		}
		defer resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return queue.RequestResult{Err: fmt.Errorf("Subsonic returned HTTP %d", resp.StatusCode)}
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, (8<<20)+1))
		if err == nil && len(body) > 8<<20 {
			err = fmt.Errorf("Subsonic response exceeds 8 MiB")
		}
		return queue.RequestResult{Body: body, Err: err}
	})
	return result.Body, result.Err
}

// getEntity reads a Subsonic response and keeps credentials out of request errors.
func (c *SubsonicClient) getEntity(ctx context.Context, endpoint string, result any) error {
	l := logger.FromContext(ctx)
	url := c.url + endpoint
	l.Debug().Msg("Sending request to ImageSrc")
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return fmt.Errorf("Subsonic request could not be created")
	}
	l.Debug().Msg("Adding ImageSrc request to queue")
	body, err := c.queue(ctx, req)
	if err != nil {
		l.Err(err).Msg("Subsonic request failed")
		return fmt.Errorf("getEntity: %w", err)
	}

	err = json.Unmarshal(body, result)
	if err != nil {
		l.Err(err).Msg("Failed to unmarshal Subsonic response")
		return fmt.Errorf("getEntity: %w", err)
	}

	return nil
}

// GetAlbumImage returns the cover of the album that is proven to be the requested one (ISSUE-288):
// either the same MusicBrainz release ID, or the same title credited to one of the supplied
// artists, ignoring case only. Without such a match it returns an error so other sources are tried.
func (c *SubsonicClient) GetAlbumImage(ctx context.Context, mbid *uuid.UUID, artists []string, album string) (string, error) {
	l := logger.FromContext(ctx)
	l.Debug().Msgf("Finding album image for %s from artists %v", album, artists)
	// first try mbid search; callers may pass the nil UUID when the release has no ID
	if mbid != nil && *mbid != uuid.Nil {
		l.Debug().Str("mbid", mbid.String()).Msg("Searching album image by MBID")
		img, err := c.findAlbumCover(ctx, mbid.String(), func(a subsonicImageAlbum) bool {
			return strings.EqualFold(a.MBID, mbid.String())
		})
		if err != nil {
			return "", fmt.Errorf("GetAlbumImage: %w", err)
		}
		if img != "" {
			return img, nil
		}
	}
	// else do title and artist match
	if album != "" {
		l.Debug().Str("title", album).Strs("artists", artists).Msg("Searching album image by title and artist")
		img, err := c.findAlbumCover(ctx, album, func(a subsonicImageAlbum) bool {
			return strings.EqualFold(a.Name, album) && a.creditedTo(artists)
		})
		if err != nil {
			return "", fmt.Errorf("GetAlbumImage: %w", err)
		}
		if img != "" {
			return img, nil
		}
	}
	return "", fmt.Errorf("GetAlbumImage: failed to get album art from subsonic")
}

// findAlbumCover returns the cover URL of the first search result accepted by match, or "".
// Each search decodes into a fresh response so results never leak between requests.
func (c *SubsonicClient) findAlbumCover(ctx context.Context, query string, match func(subsonicImageAlbum) bool) (string, error) {
	resp := new(SubsonicAlbumResponse)
	if err := c.getEntity(ctx, fmt.Sprintf(subsonicAlbumSearchFmtStr, c.authParams, url.QueryEscape(query)), resp); err != nil {
		return "", err
	}
	logger.FromContext(ctx).Debug().Any("subsonic_response", resp).Msg("")
	for _, a := range resp.SubsonicResponse.SearchResult3.Album {
		if a.CoverArt != "" && match(a) {
			return c.url + fmt.Sprintf(subsonicCoverArtFmtStr, c.authParams, url.QueryEscape(a.CoverArt)), nil
		}
	}
	return "", nil
}

// GetArtistImage tries an exact MBID match first, then an exact name match without
// a conflicting ID. Subsonic servers may ignore MBID queries or only support names.
func (c *SubsonicClient) GetArtistImage(ctx context.Context, mbid *uuid.UUID, artist string) (string, error) {
	l := logger.FromContext(ctx)
	var results []subsonicImageArtist
	var err error
	var idQuery string
	if mbid != nil && *mbid != uuid.Nil {
		idQuery = mbid.String()
		l.Debug().Str("mbid", idQuery).Msg("Searching artist image by MBID")
		results, err = c.searchArtists(ctx, idQuery)
		if err == nil {
			img := c.findArtistImage(ctx, results, func(a subsonicImageArtist) bool {
				return strings.EqualFold(a.MBID, idQuery)
			})
			if img != "" {
				return img, nil
			}
		}
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if artist != "" {
		// search3 uses the same parameter for both lookups. Reuse an identical search.
		if artist != idQuery {
			l.Debug().Str("artist", artist).Msg("Searching artist image by name")
			results, err = c.searchArtists(ctx, artist)
		}
		if err == nil {
			img := c.findArtistImage(ctx, results, func(a subsonicImageArtist) bool {
				return strings.EqualFold(a.Name, artist) && !artistMBIDConflicts(mbid, a.MBID)
			})
			if img != "" {
				return img, nil
			}
		}
	}
	if err != nil {
		return "", fmt.Errorf("GetArtistImage: %w", err)
	}
	return "", fmt.Errorf("GetArtistImage: failed to get artist art")
}

// searchArtists reads fresh results for each query and reports failed Subsonic responses.
func (c *SubsonicClient) searchArtists(ctx context.Context, query string) ([]subsonicImageArtist, error) {
	resp := new(SubsonicArtistResponse)
	if err := c.getEntity(ctx, fmt.Sprintf(subsonicArtistSearchFmtStr, c.authParams, url.QueryEscape(query)), resp); err != nil {
		return nil, err
	}
	if resp.SubsonicResponse.Status == "failed" {
		return nil, fmt.Errorf("Subsonic artist search failed")
	}
	return resp.SubsonicResponse.SearchResult3.Artist, nil
}

// findArtistImage checks matching URLs with the client identification. Navidrome can return a URL that serves a 404.
func (c *SubsonicClient) findArtistImage(ctx context.Context, results []subsonicImageArtist, match func(subsonicImageArtist) bool) string {
	l := logger.FromContext(ctx)
	// Some servers put the request credentials in artistImageUrl (#97).
	l.Debug().Int("artists", len(results)).Msg("Checking Subsonic artist search results")
	for _, a := range results {
		if a.ArtistImageUrl == "" || !match(a) {
			continue
		}
		// Identify the client at the image host using only its public User-Agent.
		if err := imagefetch.Validate(ctx, a.ArtistImageUrl, c.userAgent, true); err != nil {
			l.Debug().Msg("Skipping artist image URL that does not serve an image")
			continue
		}
		return a.ArtistImageUrl
	}
	return ""
}
