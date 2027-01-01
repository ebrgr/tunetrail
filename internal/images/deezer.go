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

	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/utils"
	"github.com/ebrgr/tunetrail/queue"
)

type DeezerClient struct {
	url          string
	userAgent    string
	requestQueue *queue.RequestQueue
}

type DeezerAlbumResponse struct {
	Data []DeezerAlbum `json:"data"`
}
type DeezerAlbum struct {
	Title    string       `json:"title"`
	Artist   DeezerArtist `json:"artist"`
	CoverXL  string       `json:"cover_xl"`
	CoverSm  string       `json:"cover_small"`
	CoverMd  string       `json:"cover_medium"`
	CoverBig string       `json:"cover_big"`
}
type DeezerArtistResponse struct {
	Data []DeezerArtist `json:"data"`
}
type DeezerArtist struct {
	Name       string `json:"name"`
	PictureXL  string `json:"picture_xl"`
	PictureSm  string `json:"picture_small"`
	PictureMd  string `json:"picture_medium"`
	PictureBig string `json:"picture_big"`
}

const (
	deezerBaseUrl       = "https://api.deezer.com"
	albumImageEndpoint  = "/search/album?q=%s"
	artistImageEndpoint = "/search/artist?q=%s"
)

// NewDeezerClient receives the User-Agent from the caller (#112).
func NewDeezerClient(userAgent string) *DeezerClient {
	ret := new(DeezerClient)
	ret.url = deezerBaseUrl
	ret.userAgent = userAgent
	ret.requestQueue = queue.NewRequestQueue(5, 5)
	return ret
}

func (c *DeezerClient) Shutdown() {
	c.requestQueue.Shutdown()
}

// queue propagates caller and shutdown cancellation through the HTTP request.
func (c *DeezerClient) queue(ctx context.Context, req *http.Request) ([]byte, error) {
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
			return queue.RequestResult{Err: fmt.Errorf("Deezer returned HTTP %d", resp.StatusCode)}
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, (8<<20)+1))
		if err == nil && len(body) > 8<<20 {
			err = fmt.Errorf("Deezer response exceeds 8 MiB")
		}
		return queue.RequestResult{Body: body, Err: err}
	})
	return result.Body, result.Err
}

// getEntity uses the client base URL so provider requests can target a local API.
func (c *DeezerClient) getEntity(ctx context.Context, endpoint string, result any) error {
	l := logger.FromContext(ctx)
	url := c.url + endpoint
	l.Debug().Msg("Sending request to ImageSrc")
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return fmt.Errorf("getEntity: %w", err)
	}
	l.Debug().Msg("Adding ImageSrc request to queue")
	body, err := c.queue(ctx, req)
	if err != nil {
		l.Err(err).Msg("Deezer request failed")
		return fmt.Errorf("getEntity: %w", err)
	}

	err = json.Unmarshal(body, result)
	if err != nil {
		l.Err(err).Msg("Failed to unmarshal Deezer response")
		return fmt.Errorf("getEntity: %w", err)
	}

	return nil
}

// isDeezerArtistPlaceholder reports whether the URL is Deezer's generic silhouette, served for
// artists without a photo: the image hash is empty, or is the MD5 of an empty string, which is
// where the empty form redirects (ISSUE-292).
func isDeezerArtistPlaceholder(img string) bool {
	return strings.Contains(img, "/images/artist//") ||
		strings.Contains(img, "/images/artist/d41d8cd98f00b204e9800998ecf8427e/")
}

// GetArtistImages returns the photo of a result named exactly like one of the aliases, ignoring
// case only. An alias without such a result, or with only the placeholder, moves on to the next
// one (ISSUE-292). Request failures still stop the search.
func (c *DeezerClient) GetArtistImages(ctx context.Context, aliases []string) (string, error) {
	l := logger.FromContext(ctx)

	aliasesUniq := utils.UniqueIgnoringCase(aliases)
	aliasesAscii := utils.RemoveNonAscii(aliasesUniq)

	// Deezer very often uses romanized names for foreign artists, so check those first,
	// then the rest
	for _, a := range append(aliasesAscii, utils.RemoveInBoth(aliasesUniq, aliasesAscii)...) {
		// A fresh response per query keeps results from leaking between aliases.
		var resp DeezerArtistResponse
		if err := c.getEntity(ctx, fmt.Sprintf(artistImageEndpoint, url.QueryEscape(a)), &resp); err != nil {
			return "", fmt.Errorf("GetArtistImages: %w", err)
		}
		for _, v := range resp.Data {
			if strings.EqualFold(v.Name, a) && v.PictureXL != "" && !isDeezerArtistPlaceholder(v.PictureXL) {
				l.Debug().Msgf("Found artist images for %s: %v", a, v.PictureXL)
				return v.PictureXL, nil
			}
		}
	}
	return "", errors.New("GetArtistImages: artist image not found")
}

// GetAlbumImages requires both title and a supplied artist to match, ignoring case only.
func (c *DeezerClient) GetAlbumImages(ctx context.Context, artists []string, album string) (string, error) {
	l := logger.FromContext(ctx)
	queries := make([]string, 0, len(artists)+1)
	for _, artist := range artists {
		queries = append(queries, artist+" "+album)
	}
	queries = append(queries, album)

	// The title-only fallback must obey the same identity check as the combined queries.
	for _, query := range queries {
		var resp DeezerAlbumResponse
		if err := c.getEntity(ctx, fmt.Sprintf(albumImageEndpoint, url.QueryEscape(query)), &resp); err != nil {
			return "", fmt.Errorf("GetAlbumImages: %w", err)
		}
		for _, candidate := range resp.Data {
			if album == "" || !strings.EqualFold(candidate.Title, album) || candidate.Artist.Name == "" || candidate.CoverXL == "" {
				continue
			}
			for _, artist := range artists {
				if strings.EqualFold(candidate.Artist.Name, artist) {
					l.Debug().Msgf("Found album images for %s: %v", album, candidate.CoverXL)
					return candidate.CoverXL, nil
				}
			}
		}
	}
	return "", errors.New("GetAlbumImages: album image not found")
}
