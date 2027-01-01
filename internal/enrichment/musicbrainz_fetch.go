package enrichment

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ebrgr/tunetrail/internal/retry"
)

// ISSUE-402: MusicBrainz refuses a share of the requests with 503 when it is overloaded and asks
// to try again a second later, so one refusal says little about the lookup itself.
const (
	// mbBusyTries bounds the requests spent on one call that keeps being refused.
	mbBusyTries = 3
	// mbBusyWaitLimit caps the server hint honored inside a call, which has a finite deadline.
	mbBusyWaitLimit = 5 * time.Second
	// The pause between retries of the queue doubles from the first value up to the second.
	mbPauseStart = 5 * time.Second
	mbPauseLimit = 5 * time.Minute
	// Leave five seconds of the default 20-second lookup budget for queueing and other work.
	mbEnrichmentHTTPTimeout = 15 * time.Second
	// A request that MusicBrainz held this long before a deadline counts as a service timeout.
	mbSlowRequest = 5 * time.Second
)

type mbEnrichmentKey struct{}

// errResponseTooLarge marks an answer over the size limit, which asking again would not change.
var errResponseTooLarge = errors.New("MusicBrainz response too large")

// busyError is an HTTP refusal or a timed-out request to MusicBrainz.
type busyError struct {
	cause error
	wait  time.Duration
	until time.Time
}

func (e busyError) Error() string { return e.cause.Error() }
func (e busyError) Unwrap() error { return e.cause }

// redirectError carries the destination of a redirect that the HTTP client did not follow.
type redirectError struct {
	status   statusError
	location string
}

func (e redirectError) Error() string { return e.status.Error() }
func (e redirectError) Unwrap() error { return e.status }

// fetch reads one bounded response. Every request, including repetitions and the followed
// redirect, goes through the shared budget. A 404 returns notFound when it is set. The second result
// is the path that answered, which differs from path only after a redirect.
func (m *MusicBrainz) fetch(ctx context.Context, path string, query url.Values, notFound error) ([]byte, string, error) {
	redirected := false
	for try := 1; ; try++ {
		body, err := m.request(ctx, path, query, notFound)
		var moved redirectError
		if errors.As(err, &moved) && !redirected {
			if next, ok := m.mergedPath(path, moved.location); ok {
				path, redirected = next, true
				try--
				continue
			}
		}
		var busy busyError
		if !errors.As(err, &busy) {
			if err == nil || (notFound != nil && errors.Is(err, notFound)) {
				m.recordAnswer()
			}
			return body, path, err
		}
		timedOut := errors.Is(busy, context.DeadlineExceeded)
		if timedOut || try >= mbBusyTries {
			// A timeout already held a request slot long enough. Defer the retry to the worker.
			busy.until = m.recordBusy(busy.wait, timedOut)
			return nil, path, busy
		}
		if waitErr := m.wait(ctx, min(max(busy.wait, time.Second), mbBusyWaitLimit)); waitErr != nil {
			return nil, path, waitErr
		}
	}
}

// request sends one request and maps its status without retaining any provider text.
func (m *MusicBrainz) request(ctx context.Context, path string, query url.Values, notFound error) ([]byte, error) {
	var sent atomic.Int64 // When the request left the queue, in Unix nanoseconds; zero while it waits.
	body, err := m.budget.Do(ctx, func(ctx context.Context, client *http.Client) ([]byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.endpoint+path+"?"+query.Encode(), nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", m.userAgent)
		req.Header.Set("Accept", "application/json")
		// A redirect is a new request and must not bypass the shared budget.
		boundedClient := *client
		boundedClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		if ctx.Value(mbEnrichmentKey{}) != nil {
			boundedClient.Timeout = mbEnrichmentHTTPTimeout
		}
		sent.Store(time.Now().UnixNano())
		resp, err := boundedClient.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		switch status := resp.StatusCode; {
		case status == http.StatusNotFound && notFound != nil:
			return nil, notFound
		case status == http.StatusServiceUnavailable || status == http.StatusTooManyRequests:
			return nil, busyError{cause: statusError(status), wait: retry.ServerWait(resp.Header, time.Now(), mbPauseLimit)}
		case status == http.StatusMovedPermanently || status == http.StatusFound || status == http.StatusTemporaryRedirect || status == http.StatusPermanentRedirect:
			return nil, redirectError{statusError(status), resp.Header.Get("Location")}
		case status < 200 || status >= 300:
			return nil, statusError(status)
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, (8<<20)+1))
		if err != nil {
			return nil, err
		}
		if len(body) > 8<<20 {
			return nil, errResponseTooLarge
		}
		return body, nil
	})
	// The limit of the whole lookup can end before the limit of one request: it is configurable and
	// earlier requests use part of it. Time spent in the queue and a shutdown are not the service's delay.
	var timeout net.Error
	if ctx.Value(mbEnrichmentKey{}) != nil && errors.As(err, &timeout) && timeout.Timeout() &&
		sent.Load() != 0 && time.Since(time.Unix(0, sent.Load())) >= mbSlowRequest {
		err = busyError{cause: context.DeadlineExceeded}
	}
	return body, err
}

var mbEntityPath = regexp.MustCompile(`^/ws/2/(recording|release|release-group|artist)/([0-9a-fA-F-]{36})$`)

// mergedPath accepts a redirect only to another entity of the same type on the configured server,
// which is how MusicBrainz answers for an identifier merged into another one.
func (m *MusicBrainz) mergedPath(path, location string) (string, bool) {
	from := mbEntityPath.FindStringSubmatch(path)
	base, err := url.Parse(m.endpoint + path)
	if from == nil || err != nil {
		return "", false
	}
	target, err := base.Parse(location)
	if err != nil || target.Scheme != base.Scheme || target.Host != base.Host || target.User != nil {
		return "", false
	}
	next, ok := strings.CutPrefix(target.Path, strings.TrimSuffix(base.Path, path))
	to := mbEntityPath.FindStringSubmatch(next)
	return next, ok && to != nil && to[1] == from[1] && validUUID(to[2]) && !strings.EqualFold(to[2], from[2])
}

// recordAnswer ends a streak of refusals: the server is answering again.
func (m *MusicBrainz) recordAnswer() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.busyStreak = 0
}

// recordBusy uses the same pause for timeouts and refusals. A timeout starts it immediately,
// while an isolated refusal still spends an attempt.
func (m *MusicBrainz) recordBusy(hint time.Duration, timedOut bool) time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.busyStreak++
	if m.busyStreak < 2 && !timedOut {
		return time.Time{}
	}
	pause := min(mbPauseStart<<min(max(m.busyStreak-2, 0), 10), mbPauseLimit)
	return time.Now().Add(max(pause, min(hint, mbPauseLimit)))
}

// overloadedUntil keeps the pause assigned to this error even if a concurrent request succeeds.
func overloadedUntil(err error) time.Time {
	busy, _ := errors.AsType[busyError](err)
	return busy.until
}

// sleepContext waits for d or until ctx ends.
func sleepContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
