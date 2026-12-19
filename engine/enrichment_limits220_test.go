package engine

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/enrichment"
	enrichtypes "github.com/ebrgr/tunetrail/internal/enrichment/types"
	"github.com/stretchr/testify/require"
)

type budget220 struct{ calls int }

func (b *budget220) Do(ctx context.Context, job func(context.Context, *http.Client) ([]byte, error)) ([]byte, error) {
	b.calls++
	return job(ctx, http.DefaultClient)
}

type slowProvider220 struct{}

func (slowProvider220) Instance() string { return "fixture" }
func (slowProvider220) Lookup(ctx context.Context, _ enrichment.Request) enrichment.Result {
	<-ctx.Done()
	return enrichment.Result{Status: enrichment.Failed}
}

// TestEnrichmentLimitAndTimeout bounds enrichment without changing the shared budget.
func TestEnrichmentLimitAndTimeout(t *testing.T) {
	b := &budget220{}
	limiter := &enrichmentLimit{budget: b, interval: time.Second}
	job := func(context.Context, *http.Client) ([]byte, error) { return []byte("ok"), nil }
	_, err := limiter.Do(t.Context(), job)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	_, err = limiter.Do(ctx, job)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Equal(t, 1, b.calls)
	provider := enrichmentTimeout{Provider: slowProvider220{}, timeout: 20 * time.Millisecond}
	started := time.Now()
	result := provider.Lookup(t.Context(), enrichment.Request{})
	require.Equal(t, enrichment.Failed, result.Status)
	require.Less(t, time.Since(started), time.Second)
}

// TestMusicBrainzEnrichmentUsesSharedBudgetUnlessExplicitlyLimited preserves mirror throughput.
func TestMusicBrainzEnrichmentUsesSharedBudgetUnlessExplicitlyLimited(t *testing.T) {
	shared := &budget220{}
	for _, values := range []map[string]string{nil, {"TUNETRAIL_ENRICHMENT_MUSICBRAINZ_RATE": "0"}} {
		require.Same(t, shared, musicBrainzEnrichmentBudget(values, shared))
	}
	limited := musicBrainzEnrichmentBudget(map[string]string{"TUNETRAIL_ENRICHMENT_MUSICBRAINZ_RATE": "4"}, shared)
	wrapper, ok := limited.(*enrichmentLimit)
	require.True(t, ok)
	require.Same(t, shared, wrapper.budget)
	require.Equal(t, time.Second/4, wrapper.interval)
}

// TestEnrichmentTimeoutKeepsMetadataSearch guards the wrapped MusicBrainz source against losing
// its optional search capability, which hid it from the metadata edit search list.
func TestEnrichmentTimeoutKeepsMetadataSearch(t *testing.T) {
	mb, err := enrichment.NewMusicBrainz("https://musicbrainz.example/ws/2", "TuneTrail-test", &budget220{})
	require.NoError(t, err)
	var provider enrichment.Provider = enrichmentTimeout{Provider: mb, timeout: time.Second}
	searcher, ok := provider.(enrichtypes.MetadataSearcher)
	require.True(t, ok)
	require.True(t, searcher.SupportsMetadataSearch("recording"))
	require.True(t, searcher.SupportsMetadataSearch("artist"))
	// A source without the capability stays unsupported instead of panicking.
	plain := enrichmentTimeout{Provider: slowProvider220{}, timeout: time.Second}
	require.False(t, plain.SupportsMetadataSearch("recording"))
	require.Equal(t, enrichment.Absent, plain.SearchMetadata(t.Context(), enrichment.Request{}, "x").Status)
}
