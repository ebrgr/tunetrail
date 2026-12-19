// Package lbtraffic shares the official ListenBrainz request budget with the relay.
package lbtraffic

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/ebrgr/tunetrail/internal/retry"
)

var budget struct {
	sync.Mutex
	next time.Time
}

// Official limits credentials to the production API origin, without redirects or userinfo.
func Official(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && strings.EqualFold(u.Hostname(), "api.listenbrainz.org") && (u.Port() == "" || u.Port() == "443") && u.User == nil && u.RawQuery == "" && u.Fragment == ""
}

// Wait reserves at most one request per second and lets cancelled callers leave their slot unused.
func Wait(ctx context.Context, endpoint string) error {
	if !Official(endpoint) {
		return ctx.Err()
	}
	budget.Lock()
	at := maxTime(time.Now(), budget.next)
	budget.next = at.Add(time.Second)
	budget.Unlock()
	timer := time.NewTimer(time.Until(at))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Observe applies upstream reset hints to subsequent relay and reconciliation requests.
func Observe(endpoint string, h http.Header, status int) {
	if !Official(endpoint) {
		return
	}
	if status != 429 && h.Get("X-RateLimit-Remaining") != "0" {
		return
	}
	wait := retry.ServerWait(h, time.Now(), 24*time.Hour)
	if wait == 0 {
		wait = time.Second
	}
	budget.Lock()
	budget.next = maxTime(budget.next, time.Now().Add(wait))
	budget.Unlock()
}

// maxTime keeps a server pause from being shortened by another caller.
func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
