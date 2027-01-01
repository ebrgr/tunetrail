// package mbz provides functions for interacting with the musicbrainz api
package mbz

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/queue"
	"github.com/google/uuid"
)

type MusicBrainzArea struct {
	Name           string   `json:"name"`
	Iso3166_1Codes []string `json:"iso-3166-1-codes"`
}

type MusicBrainzClient struct {
	url          string
	userAgent    string
	requestQueue *queue.RequestQueue
}

type MusicBrainzCaller interface {
	GetArtistPrimaryAliases(ctx context.Context, id uuid.UUID) ([]string, error)
	GetReleaseTitles(ctx context.Context, RGID uuid.UUID) ([]string, error)
	GetTrack(ctx context.Context, id uuid.UUID) (*MusicBrainzTrack, error)
	GetReleaseGroup(ctx context.Context, id uuid.UUID) (*MusicBrainzReleaseGroup, error)
	GetRelease(ctx context.Context, id uuid.UUID) (*MusicBrainzRelease, error)
	Shutdown()
}

// ClientOpts holds the settings of a MusicBrainz client. RateLimit is in requests per second.
type ClientOpts struct {
	URL       string
	UserAgent string
	RateLimit int
}

// NewMusicBrainzClient receives its settings from the caller, so each client can use its own (#112).
func NewMusicBrainzClient(opts ClientOpts) *MusicBrainzClient {
	ret := new(MusicBrainzClient)
	ret.url = opts.URL
	ret.userAgent = opts.UserAgent
	ret.requestQueue = queue.NewRequestQueue(opts.RateLimit, opts.RateLimit)
	return ret
}

func (c *MusicBrainzClient) Shutdown() {
	c.requestQueue.Shutdown()
}

func (c *MusicBrainzClient) getEntity(ctx context.Context, fmtStr string, id uuid.UUID, result any) error {
	l := logger.FromContext(ctx)
	url := fmt.Sprintf(fmtStr, c.url, id.String())
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		l.Err(err).Msg("Failed to build MusicBrainz request")
		return fmt.Errorf("getEntity: %w", err)
	}
	l.Debug().Msg("Adding MusicBrainz request to queue")
	body, err := c.queue(ctx, req)
	if err != nil {
		l.Err(err).Msg("MusicBrainz request failed")
		return fmt.Errorf("getEntity: %w", err)
	}

	err = json.Unmarshal(body, result)
	if err != nil {
		// The error line keeps the URL and the bounded size only: the response
		// body may carry song and artist titles, so it is logged at debug level.
		l.Err(err).Str("url", url).Int("body_bytes", len(body)).Msg("Failed to unmarshal MusicBrainz response body")
		l.Debug().Str("body", string(body)).Msg("MusicBrainz response body that failed to unmarshal")
		return fmt.Errorf("getEntity: %w", err)
	}

	return nil
}

// Do runs one request under the MusicBrainz rate. The receipt resolver and every enrichment
// provider go through this one queue, so together they never exceed the single request budget
// the service allows (ISSUE-214). It satisfies enrichment.Budget structurally.
func (c *MusicBrainzClient) Do(ctx context.Context, job func(context.Context, *http.Client) ([]byte, error)) ([]byte, error) {
	result := <-c.requestQueue.EnqueueContext(ctx, func(jobCtx context.Context, client *http.Client) queue.RequestResult {
		body, err := job(jobCtx, client)
		return queue.RequestResult{Body: body, Err: err}
	})
	return result.Body, result.Err
}

// queue propagates caller and shutdown cancellation through the HTTP request.
func (c *MusicBrainzClient) queue(ctx context.Context, req *http.Request) ([]byte, error) {
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Accept", "application/json")
	return c.Do(ctx, func(jobCtx context.Context, client *http.Client) ([]byte, error) {
		resp, err := client.Do(req.WithContext(jobCtx))
		if err != nil {
			if jobCtx.Err() != nil {
				return nil, jobCtx.Err()
			}
			return nil, fmt.Errorf("upstream request failed")
		}
		defer resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, fmt.Errorf("MusicBrainz returned HTTP %d", resp.StatusCode)
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, (8<<20)+1))
		if err == nil && len(body) > 8<<20 {
			err = fmt.Errorf("MusicBrainz response exceeds 8 MiB")
		}
		return body, err
	})
}
