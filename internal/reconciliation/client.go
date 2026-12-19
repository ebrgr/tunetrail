package reconciliation

import (
	"archive/zip"
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/lbtraffic"
	"github.com/ebrgr/tunetrail/internal/listenbrainz"
	"github.com/ebrgr/tunetrail/internal/relay"
	"github.com/ebrgr/tunetrail/internal/version"
)

var officialTransport = relay.PublicHTTPSTransport()

const APIBase = "https://api.listenbrainz.org/1"
const MaxItems = 100000
const MaxArchiveBytes = 256 << 20

var ErrRemote = errors.New("ListenBrainz request unavailable")
var ErrNotFound = errors.New("ListenBrainz export no longer exists")
var ErrFormat = errors.New("ListenBrainz export format is unsupported or invalid")
var ErrLimit = errors.New("ListenBrainz export exceeds the supported limits")

// Client always uses Authorization headers and rejects credential-bearing redirects.
// Base and HTTP are injection seams for synthetic HTTP servers, never request parameters.
type Client struct {
	Base string
	HTTP *http.Client
}
type Export struct {
	ID             int64   `json:"export_id"`
	Status         string  `json:"status"`
	Created        string  `json:"created"`
	AvailableUntil *string `json:"available_until"`
	StartTime      *int64  `json:"start_time"`
	EndTime        *int64  `json:"end_time"`
	Type           string  `json:"type"`
	Progress       string  `json:"progress"`
	Filename       *string `json:"filename"`
}

// request bounds each attempt and returns only fixed public errors, never upstream text or URLs.
func (c Client) request(ctx context.Context, method, path, token string) (*http.Response, error) {
	base := c.Base
	if base == "" {
		base = APIBase
	}
	endpoint := base + path
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	if err := lbtraffic.Wait(ctx, endpoint); err != nil {
		cancel()
		return nil, ErrRemote
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, nil)
	if err != nil {
		cancel()
		return nil, ErrRemote
	}
	req.Header.Set("Authorization", "Token "+token)
	req.Header.Set("User-Agent", "TuneTrail/"+version.Current+" (https://github.com/ebrgr/tunetrail)")
	req.Header.Set("Accept", "application/json")
	client := http.Client{}
	if c.Base == "" {
		client.Transport = officialTransport
	}
	if c.HTTP != nil {
		client = *c.HTTP
	}
	client.Timeout = 30 * time.Second
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		cancel()
		return nil, ErrRemote
	}
	lbtraffic.Observe(endpoint, resp.Header, resp.StatusCode)
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		cancel()
		if resp.StatusCode == http.StatusNotFound {
			return nil, ErrNotFound
		}
		return nil, ErrRemote
	}
	resp.Body = &cancelBody{ReadCloser: resp.Body, cancel: cancel}
	return resp, nil
}

type cancelBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

// Close also releases the request deadline after the response has been consumed.
func (b *cancelBody) Close() error { defer b.cancel(); return b.ReadCloser.Close() }

// json reads small control replies separately from the streamed ZIP download.
func (c Client) json(ctx context.Context, method, path, token string, v any) error {
	resp, err := c.request(ctx, method, path, token)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20+1))
	if err != nil || len(data) > 1<<20 {
		return ErrRemote
	}
	if json.Unmarshal(data, v) != nil {
		return ErrRemote
	}
	return nil
}

// Account derives ownership from the configured credential, not a user-supplied username.
func (c Client) Account(ctx context.Context, token string) (string, error) {
	var result struct {
		Valid bool   `json:"valid"`
		Name  string `json:"user_name"`
	}
	if err := c.json(ctx, "GET", "/validate-token", token, &result); err != nil {
		return "", err
	}
	if !result.Valid || result.Name == "" || len(result.Name) > 200 {
		return "", ErrRemote
	}
	return result.Name, nil
}

// Begin reuses a pending or fresh complete full export before creating another remote job.
// A timed-out creation is recovered by listing again on the next explicit update.
func (c Client) Begin(ctx context.Context, token string, now time.Time) (Export, error) {
	return c.begin(ctx, token, now, 0)
}

// begin skips the export explicitly abandoned by this local job.
func (c Client) begin(ctx context.Context, token string, now time.Time, avoid int64) (Export, error) {
	var exports []Export
	if err := c.json(ctx, "GET", "/export/list", token, &exports); err != nil {
		return Export{}, err
	}
	for _, e := range exports {
		if e.ID <= 0 || e.ID == avoid || e.StartTime != nil || e.EndTime != nil {
			continue
		}
		if e.Status == "waiting" || e.Status == "in_progress" {
			return e, nil
		}
		created, err := time.Parse(time.RFC3339, e.Created)
		if err == nil && e.Status == "completed" && e.AvailableUntil != nil && now.Sub(created) < 15*time.Minute {
			until, err := time.Parse(time.RFC3339, *e.AvailableUntil)
			if err == nil && until.After(now) {
				return e, nil
			}
		}
	}
	return c.Create(ctx, token)
}

// Create never reuses a cached or recent export, including on explicit retries after an unknown response.
func (c Client) Create(ctx context.Context, token string) (Export, error) {
	var e Export
	err := c.json(ctx, "POST", "/export/", token, &e)
	if err == nil && e.ID <= 0 {
		err = ErrRemote
	}
	return e, err
}

// Status polls the same export ID without generating remote work on a GET page load.
func (c Client) Status(ctx context.Context, token string, id int64) (Export, error) {
	if id <= 0 {
		return Export{}, ErrRemote
	}
	var e Export
	err := c.json(ctx, "GET", "/export/"+strconv.FormatInt(id, 10), token, &e)
	if err == nil && e.ID != id {
		err = ErrRemote
	}
	return e, err
}

// Download streams to a private temporary file and discards all non-listening account data.
func (c Client) Download(ctx context.Context, token string, id int64, dir string) ([]ingest.Item, error) {
	resp, err := c.request(ctx, "GET", "/export/"+strconv.FormatInt(id, 10)+"/download", token)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if strings.Split(resp.Header.Get("Content-Type"), ";")[0] != "application/zip" {
		return nil, ErrFormat
	}
	if err := privateDir(dir); err != nil {
		return nil, err
	}
	file, err := os.CreateTemp(dir, ".download-")
	if err != nil {
		return nil, err
	}
	defer os.Remove(file.Name()) // Downloads are never the durable checkpoint.
	defer file.Close()
	n, err := io.Copy(file, io.LimitReader(resp.Body, MaxArchiveBytes+1))
	if err != nil {
		return nil, ErrRemote
	}
	if n > MaxArchiveBytes {
		return nil, ErrLimit
	}
	return ReadArchive(ctx, file, n)
}

// ReadArchive enforces expanded, member, line and item limits without extracting paths.
func ReadArchive(ctx context.Context, file io.ReaderAt, size int64) ([]ingest.Item, error) {
	z, err := zip.NewReader(file, size)
	if err != nil {
		return nil, ErrFormat
	}
	if len(z.File) > 1000 {
		return nil, ErrLimit
	}
	var declared uint64
	for _, m := range z.File {
		if m.UncompressedSize64 > MaxArchiveBytes || declared > MaxArchiveBytes-m.UncompressedSize64 {
			return nil, ErrLimit
		}
		declared += m.UncompressedSize64
	}
	budget := int64(MaxArchiveBytes)
	var items []ingest.Item
	for _, m := range z.File {
		if !strings.HasPrefix(m.Name, "listens/") || !strings.HasSuffix(m.Name, ".jsonl") {
			continue
		}
		rc, err := m.Open()
		if err != nil {
			return nil, ErrFormat
		}
		scanner := bufio.NewScanner(io.LimitReader(rc, budget+1))
		scanner.Buffer(make([]byte, 4096), 1<<20)
		for scanner.Scan() {
			if err := ctx.Err(); err != nil {
				rc.Close()
				return nil, err
			}
			budget -= int64(len(scanner.Bytes()) + 1)
			if budget < 0 || len(items) >= MaxItems {
				rc.Close()
				return nil, ErrLimit
			}
			var p listenbrainz.LbzSubmitListenPayload
			if json.Unmarshal(scanner.Bytes(), &p) != nil {
				rc.Close()
				return nil, ErrFormat
			}
			snap := ingest.ListenBrainzSnapshot(p.TrackMeta)
			snap.OriginalTime = p.OriginalListenedAt
			snap.SkipCacheImage = true
			snap.OwnerImport = true
			snap.Reconciliation = true
			item := ingest.Item{Ordinal: len(items), Snapshot: snap, ListenedAt: time.Unix(int64(p.ListenedAt), 0).UTC()}
			data, _ := item.Encode()
			if len(data) > ingest.MaxItemBytes {
				rc.Close()
				return nil, ErrLimit
			}
			items = append(items, item)
		}
		scanErr := scanner.Err()
		closeErr := rc.Close()
		if errors.Is(scanErr, bufio.ErrTooLong) {
			return nil, ErrLimit
		}
		if scanErr != nil || closeErr != nil {
			return nil, fmt.Errorf("%w: unreadable archive member", ErrFormat)
		}
	}
	return items, nil
}
