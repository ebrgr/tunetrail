package images

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"

	"github.com/ebrgr/tunetrail/internal/imagefetch"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/queue"
	"github.com/google/uuid"
)

type LastFMClient struct {
	apiKey       string
	baseUrl      string
	userAgent    string
	requestQueue *queue.RequestQueue
	disabled     atomic.Bool
}

// LastFM JSON structures use "#text" for the value of XML-mapped fields
type lastFMImage struct {
	URL  string `json:"#text"`
	Size string `json:"size"`
}

type lastFMResponse struct {
	Album struct {
		Name  string        `json:"name"`
		Image []lastFMImage `json:"image"`
	} `json:"album"`
	Artist struct {
		Name  string        `json:"name"`
		MBID  string        `json:"mbid"`
		Image []lastFMImage `json:"image"`
	} `json:"artist"`
	Error int `json:"error"`
}

const (
	lastFMApiBaseUrl  = "https://ws.audioscrobbler.com/2.0/"
	lastFMProRequired = 33
)

var errLastFMDisabled = errors.New("Last.fm images disabled until restart")

// NewLastFMClient receives its settings from the caller, so each client can use its own (#112).
func NewLastFMClient(apiKey, userAgent string) *LastFMClient {
	ret := new(LastFMClient)
	ret.apiKey = apiKey
	ret.baseUrl = lastFMApiBaseUrl
	ret.userAgent = userAgent
	ret.requestQueue = queue.NewRequestQueue(5, 5)
	return ret
}

// Shutdown cancels pending provider requests.
func (c *LastFMClient) Shutdown() { c.requestQueue.Shutdown() }

// getEntity sends nothing once Last.fm has refused the key for not being Pro (#116).
// Requests already in flight at that moment finish on their own, so a slow answer never
// holds back the other lookups.
func (c *LastFMClient) getEntity(ctx context.Context, params url.Values) (*lastFMResponse, error) {
	if c.disabled.Load() {
		return nil, errLastFMDisabled
	}
	params.Set("api_key", c.apiKey)
	params.Set("format", "json")

	reqURL, err := url.Parse(c.baseUrl)
	if err != nil {
		return nil, errors.New("Last.fm endpoint is invalid")
	}
	reqURL.RawQuery = params.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL.String(), nil)
	if err != nil {
		return nil, errors.New("Last.fm request could not be created")
	}
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Accept", "application/json")

	var entity lastFMResponse
	result := <-c.requestQueue.EnqueueContext(ctx, func(jobCtx context.Context, client *http.Client) queue.RequestResult {
		// The refusal may have arrived while this request waited in the queue.
		if c.disabled.Load() {
			return queue.RequestResult{Err: errLastFMDisabled}
		}
		resp, err := client.Do(req.WithContext(jobCtx))
		if err != nil {
			if jobCtx.Err() != nil {
				return queue.RequestResult{Err: jobCtx.Err()}
			}
			// net/http errors can include the URL and its API key.
			return queue.RequestResult{Err: errors.New("Last.fm request failed")}
		}
		defer resp.Body.Close()
		const maxBody = 8 << 20
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
		if err != nil {
			return queue.RequestResult{Err: errors.New("Last.fm response could not be read")}
		}
		if len(body) > maxBody {
			return queue.RequestResult{Err: errors.New("Last.fm response exceeds 8 MiB")}
		}

		decodeErr := json.Unmarshal(body, &entity)
		if decodeErr == nil && entity.Error == lastFMProRequired {
			// Several requests in flight can be refused together: only the first one warns.
			if c.disabled.CompareAndSwap(false, true) {
				logger.FromContext(jobCtx).Warn().Msg("The Last.fm API key needs Last.fm Pro. Last.fm images are disabled until the next restart.")
			}
			return queue.RequestResult{Err: errLastFMDisabled}
		}
		if decodeErr == nil && entity.Error != 0 {
			// Left to the caller below: an answer such as "not found" is not a failure to log.
			return queue.RequestResult{}
		}
		if resp.StatusCode >= http.StatusBadRequest {
			return queue.RequestResult{Err: fmt.Errorf("Last.fm returned HTTP %d", resp.StatusCode)}
		}
		if decodeErr != nil {
			return queue.RequestResult{Err: errors.New("Last.fm response is not valid JSON")}
		}
		return queue.RequestResult{}
	})
	if result.Err != nil {
		// The errors above never carry the URL, which holds the API key.
		if !errors.Is(result.Err, errLastFMDisabled) && ctx.Err() == nil {
			logger.FromContext(ctx).Err(result.Err).Msg("Last.fm request failed")
		}
		return nil, result.Err
	}
	if entity.Error != 0 {
		// API error messages can echo request parameters, including the key.
		return nil, fmt.Errorf("Last.fm API error %d", entity.Error)
	}
	return &entity, nil
}

// lastFMPlaceholderHash is the hash of Last.fm's generic "no artist image" placeholder.
// Last.fm stopped serving real artist images years ago and returns this for nearly every artist.
const lastFMPlaceholderHash = "2a96cbd8b46e442fc41c2b86b821562f"

// selectBestImage checks candidates with the same identification as Last.fm API requests.
func (c *LastFMClient) selectBestImage(ctx context.Context, images []lastFMImage) string {
	// Rank preference: mega > extralarge > large > medium > small
	// Since LastFM usually returns them in order of size, we could take the last one,
	// but a map lookup is safer against API changes.

	imgMap := make(map[string]string)
	for _, img := range images {
		if img.URL != "" && !strings.Contains(img.URL, lastFMPlaceholderHash) {
			imgMap[img.Size] = img.URL
		}
	}

	if url, ok := imgMap["mega"]; ok {
		if err := imagefetch.Validate(ctx, overrideImgSize(url), c.userAgent, true); err == nil {
			return overrideImgSize(url)
		} else {
			return url
		}
	}
	if url, ok := imgMap["extralarge"]; ok {
		if err := imagefetch.Validate(ctx, overrideImgSize(url), c.userAgent, true); err == nil {
			return overrideImgSize(url)
		} else {
			return url
		}
	}
	if url, ok := imgMap["large"]; ok {
		if err := imagefetch.Validate(ctx, overrideImgSize(url), c.userAgent, true); err == nil {
			return overrideImgSize(url)
		} else {
			return url
		}
	}
	if url, ok := imgMap["medium"]; ok {
		return url
	}
	if url, ok := imgMap["small"]; ok {
		return url
	}

	return ""
}

// lastfm seems to only return a 300x300 image even for "mega" and "extralarge" images, so I'm cheating
func overrideImgSize(url string) string {
	return strings.Replace(url, "300x300", "600x600", 1)
}

// GetAlbumImage tries the release MBID, then the credited artist and title if Last.fm is still enabled.
func (c *LastFMClient) GetAlbumImage(ctx context.Context, mbid *uuid.UUID, artist, album string) (string, error) {
	l := logger.FromContext(ctx)
	fetch := func(params url.Values) (*lastFMResponse, error) {
		params.Set("method", "album.getInfo")
		return c.getEntity(ctx, params)
	}

	if mbid != nil {
		l.Debug().Str("mbid", mbid.String()).Msg("Searching album image by MBID")
		resp, err := fetch(url.Values{"mbid": {mbid.String()}})
		if errors.Is(err, errLastFMDisabled) {
			return "", err
		}
		if err == nil {
			if best := c.selectBestImage(ctx, resp.Album.Image); best != "" {
				return best, nil
			}
		}
	}

	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	l.Debug().Str("title", album).Str("artist", artist).Msg("Searching album image by title and artist")
	resp, err := fetch(url.Values{"artist": {artist}, "album": {album}, "autocorrect": {"1"}})
	if err != nil {
		return "", fmt.Errorf("GetAlbumImage: %w", err)
	}
	best := c.selectBestImage(ctx, resp.Album.Image)
	if best == "" {
		return "", fmt.Errorf("GetAlbumImage: no suitable image found")
	}
	return best, nil
}

// GetArtistImage tries an exact MBID match first, then an exact name match without
// a conflicting ID. Last.fm autocorrect can redirect name searches to another artist.
func (c *LastFMClient) GetArtistImage(ctx context.Context, mbid *uuid.UUID, artist string) (string, error) {
	l := logger.FromContext(ctx)
	fetch := func(params url.Values) (*lastFMResponse, error) {
		params.Set("method", "artist.getInfo")
		return c.getEntity(ctx, params)
	}

	if mbid != nil && *mbid != uuid.Nil {
		id := mbid.String()
		l.Debug().Str("mbid", id).Msg("Searching artist image by MBID")
		resp, err := fetch(url.Values{"mbid": {id}})
		if errors.Is(err, errLastFMDisabled) {
			// A Pro refusal also rules out searching by name.
			return "", err
		}
		if err == nil && strings.EqualFold(resp.Artist.MBID, id) {
			if img, err := c.validArtistImage(ctx, resp.Artist.Image); err == nil {
				return img, nil
			}
		}
	}

	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	l.Debug().Str("artist", artist).Msg("Searching artist image by name")
	resp, err := fetch(url.Values{"artist": {artist}, "autocorrect": {"1"}})
	if err != nil {
		return "", fmt.Errorf("GetArtistImage: %w", err)
	}
	if !strings.EqualFold(resp.Artist.Name, artist) || artistMBIDConflicts(mbid, resp.Artist.MBID) {
		return "", fmt.Errorf("GetArtistImage: LastFM answered with another artist")
	}
	return c.validArtistImage(ctx, resp.Artist.Image)
}

// validArtistImage checks the selected photo and reports failures without exposing its URL.
func (c *LastFMClient) validArtistImage(ctx context.Context, candidates []lastFMImage) (string, error) {
	best := c.selectBestImage(ctx, candidates)
	if best == "" {
		return "", fmt.Errorf("GetArtistImage: no suitable image found")
	}
	if err := imagefetch.Validate(ctx, best, c.userAgent, true); err != nil {
		return "", fmt.Errorf("GetArtistImage: failed to validate image url")
	}
	return best, nil
}
