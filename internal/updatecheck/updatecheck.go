// Package updatecheck finds out whether a TuneTrail release newer than the running one exists (#141).
package updatecheck

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/settings"
	"github.com/ebrgr/tunetrail/internal/version"
)

const (
	latestURL = "https://api.github.com/repos/ebrgr/tunetrail/releases/latest"
	timeout   = 10 * time.Second
	interval  = 24 * time.Hour
	// A server may start before its network; a failed check does not wait a whole day.
	retryInterval = time.Hour
	maxBody       = 1 << 20
)

// Release is a published version newer than the running one.
type Release struct {
	Version string // without the "v" of the tag
	URL     string // its page on GitHub
}

// available is only in memory: a restart asks again, so nothing needs the database.
var available atomic.Pointer[Release]

// Available returns the newer release, or nil. It never waits for the network.
func Available() *Release { return available.Load() }

// Run checks at startup and then once a day until ctx ends. A failure keeps the previous answer.
func Run(ctx context.Context) {
	run(ctx, &http.Client{Timeout: timeout}, latestURL)
}

// run takes the client and address so tests never reach GitHub.
func run(ctx context.Context, client *http.Client, url string) {
	for {
		wait := interval
		release, err := check(ctx, client, url, version.Current)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			wait = retryInterval
			logger.FromContext(ctx).Debug().Err(err).Msg("Update check failed")
		} else {
			available.Store(release)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// check asks for the latest release, which excludes drafts and pre-releases, and returns it only when
// it is newer than current. The request carries the version and nothing about accounts or listening.
func check(ctx context.Context, client *http.Client, url, current string) (*Release, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "TuneTrail/"+current)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected status %d", resp.StatusCode)
	}
	var latest struct {
		Tag string `json:"tag_name"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(&latest); err != nil {
		return nil, err
	}
	if !tagPattern.MatchString(latest.Tag) {
		return nil, fmt.Errorf("unexpected release tag %q", latest.Tag)
	}
	name := strings.TrimPrefix(latest.Tag, "v")
	if !newer(name, current) {
		return nil, nil
	}
	// The address comes from the validated tag, never from the response.
	return &Release{Version: name, URL: settings.ProjectURL + "/releases/tag/" + latest.Tag}, nil
}

var tagPattern = regexp.MustCompile(`^v?[0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6}$`)

// newer compares each part as a number, so 0.10.0 follows 0.9.0. A missing or invalid part counts as zero.
func newer(candidate, current string) bool {
	a, b := parts(candidate), parts(current)
	for i := range a {
		if a[i] != b[i] {
			return a[i] > b[i]
		}
	}
	return false
}

func parts(v string) (out [3]int) {
	for i, part := range strings.SplitN(v, ".", len(out)) {
		out[i], _ = strconv.Atoi(part)
	}
	return out
}
