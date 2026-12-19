package engine

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/ebrgr/tunetrail/internal/enrichment"
	enrichtypes "github.com/ebrgr/tunetrail/internal/enrichment/types"
	"github.com/ebrgr/tunetrail/internal/ingest"
)

// enrichmentLimit applies a separate request budget without changing the shared service budget.
type enrichmentLimit struct {
	budget   enrichment.Budget
	interval time.Duration
	mu       sync.Mutex
	next     time.Time
}

// Do reserves a request slot before entering the shared MusicBrainz queue.
func (l *enrichmentLimit) Do(ctx context.Context, job func(context.Context, *http.Client) ([]byte, error)) ([]byte, error) {
	ingest.ObserveWait(ctx, true)
	defer ingest.ObserveWait(ctx, false)
	for {
		l.mu.Lock()
		wait := time.Until(l.next)
		if wait <= 0 {
			l.next = time.Now().Add(l.interval)
			l.mu.Unlock()
			ingest.ObserveWait(ctx, false)
			return l.budget.Do(ctx, job)
		}
		l.mu.Unlock()
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}

}

// enrichmentTimeout limits one lookup without affecting other consumers of a service.
type enrichmentTimeout struct {
	enrichment.Provider
	timeout time.Duration
}

// Lookup bounds the work performed by the wrapped source.
func (p enrichmentTimeout) Lookup(ctx context.Context, request enrichment.Request) enrichment.Result {
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	return p.Provider.Lookup(ctx, request)
}

// SupportsMetadataSearch forwards the optional MetadataSearcher capability of the wrapped source.
// Embedding only the Provider interface hides it, which dropped MusicBrainz from the metadata
// edit search list while the unwrapped Navidrome source stayed visible.
func (p enrichmentTimeout) SupportsMetadataSearch(entity string) bool {
	searcher, ok := p.Provider.(enrichtypes.MetadataSearcher)
	return ok && searcher.SupportsMetadataSearch(entity)
}

// SearchMetadata runs the wrapped source's text search within the same timeout as Lookup.
func (p enrichmentTimeout) SearchMetadata(ctx context.Context, request enrichment.Request, text string) enrichment.Result {
	searcher, ok := p.Provider.(enrichtypes.MetadataSearcher)
	if !ok {
		return enrichment.Result{Status: enrichment.Absent}
	}
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	return searcher.SearchMetadata(ctx, request, text)
}

// enrichmentNumber reads a validated startup option with a conservative fallback for tests.
func enrichmentNumber(values map[string]string, key string, fallback int) int {
	n, err := strconv.Atoi(values["TUNETRAIL_ENRICHMENT_"+key])
	if err != nil || n < 1 {
		return fallback
	}
	return n
}

// musicBrainzEnrichmentBudget adds a separate limit only when explicitly configured.
func musicBrainzEnrichmentBudget(values map[string]string, budget enrichment.Budget) enrichment.Budget {
	n, _ := strconv.Atoi(values["TUNETRAIL_ENRICHMENT_MUSICBRAINZ_RATE"])
	interval := time.Duration(0)
	if n > 0 {
		interval = time.Second / time.Duration(n)
	}
	interval = enrichmentInterval(values, "MUSICBRAINZ", interval)
	if interval == 0 {
		return budget
	}
	return &enrichmentLimit{budget: budget, interval: interval}
}

// enrichmentInterval combines the per-second service rate with a paced per-minute ceiling.
func enrichmentInterval(values map[string]string, provider string, interval time.Duration) time.Duration {
	n, err := strconv.Atoi(values["TUNETRAIL_ENRICHMENT_"+provider+"_PER_MINUTE"])
	if err == nil && n > 0 && time.Minute/time.Duration(n) > interval {
		return time.Minute / time.Duration(n)
	}
	return interval
}
