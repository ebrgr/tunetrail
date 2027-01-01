package engine

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/ebrgr/tunetrail/internal/enrichment"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
)

// TestMusicBrainzEnrichmentDoesNotBlockListenRoutes holds the provider while serving listens.
func TestMusicBrainzEnrichmentDoesNotBlockListenRoutes(t *testing.T) {
	started := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		<-r.Context().Done()
	}))
	defer server.Close()
	client := mbz.NewMusicBrainzClient(mbz.ClientOpts{URL: server.URL, UserAgent: "test", RateLimit: 1})
	defer client.Shutdown()
	app := newProfileTestAppWith(t, client)
	registry := enrichment.NewRegistry()
	provider, err := enrichment.NewMusicBrainz(server.URL, "test", client)
	require.NoError(t, err)
	require.NoError(t, registry.Register(enrichment.MusicBrainzDescriptor, provider))
	require.NoError(t, app.store.ConfigureEnrichmentProviders(t.Context(), registry))

	const submit = "/apis/listenbrainz/1/submit-listens"
	response := app.request(http.MethodPost, submit, listenBody("import", "First", 1700000000), "second-key", false)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	resolveFixtureHistory(t, app)

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := app.store.ResolveNextEnrichmentChain(ctx, registry)
		done <- err
	}()
	defer func() {
		cancel()
		require.ErrorIs(t, <-done, context.Canceled)
	}()
	select {
	case <-started:
	case err := <-done:
		done <- err
		t.Fatal("enrichment returned before reaching MusicBrainz", err)
	case <-time.After(5 * time.Second):
		t.Fatal("enrichment did not reach MusicBrainz")
	}
	response = app.request(http.MethodPost, submit, listenBody("import", "Second", 1700000001), "second-key", false)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	response = app.request(http.MethodGet, "/second/listens", "", "", false)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), "First")
	select {
	case err := <-done:
		done <- err
		t.Fatal("enrichment finished before the listen routes responded", err)
	default:
	}
}

// budgetStub satisfies enrichment.Budget without making network requests.
type budgetStub struct{}

func (budgetStub) Do(ctx context.Context, job func(context.Context, *http.Client) ([]byte, error)) ([]byte, error) {
	return job(ctx, http.DefaultClient)
}

// TestMusicBrainzProviderRejectsInvalidURLAndNeverLogsIt covers the ISSUE-226 warning: an invalid
// endpoint disables the source, the warning is clear, and neither the warning nor the instance
// ever echoes the configured URL (which may embed a credential).
func TestMusicBrainzProviderRejectsInvalidURLAndNeverLogsIt(t *testing.T) {
	registry := enrichment.NewRegistry()
	registry.SetBudget(enrichment.BudgetMusicBrainz, budgetStub{})
	var buf bytes.Buffer
	log := zerolog.New(&buf)
	ctx := logger.NewContext(&log)

	credential := "senha-ficticia"
	endpoint := "https://usuario:" + credential + "@mirror.example.com/mbz"
	require.Nil(t, musicBrainzProvider(ctx, endpoint, registry), "an invalid URL leaves the source unavailable")
	require.Contains(t, buf.String(), "unavailable", "the warning must be clear about the source state")
	require.Contains(t, buf.String(), "http or https")
	require.NotContains(t, buf.String(), credential, "the warning must never print the credential")
	require.NotContains(t, buf.String(), endpoint, "the warning must never print the endpoint")

	buf.Reset()
	provider := musicBrainzProvider(ctx, "https://musicbrainz.org", registry)
	require.NotNil(t, provider)
	require.Empty(t, buf.String(), "a valid endpoint logs no warning")
	require.NotContains(t, provider.Instance(), "musicbrainz.org")
	require.NotContains(t, provider.Instance(), credential)
}

// TestEnrichmentRegistryKnowsEverySource keeps unconfigured sources listed as unavailable, so the
// stored registry always shows what could be turned on (ISSUE-214).
func TestEnrichmentRegistryKnowsEverySource(t *testing.T) {
	registry := enrichmentRegistry(t.Context(), &mbz.MbzErrorCaller{})
	var ids []string
	for _, d := range registry.Descriptors() {
		ids = append(ids, d.ID)
	}
	require.Equal(t, []string{enrichment.SubsonicDescriptor.ID, enrichment.MusicBrainzDescriptor.ID, enrichment.ListenBrainzDescriptor.ID}, ids)
	require.True(t, registry.Available(enrichment.ListenBrainzDescriptor.ID), "each receipt still needs an approved relay")
	if !cfg.SubsonicEnabled() {
		require.False(t, registry.Available(enrichment.SubsonicDescriptor.ID))
	}
}

// TestEnrichmentRegistrySharesTheMusicBrainzQueue registers the real client's queue as the budget
// and nothing when MusicBrainz is disabled.
func TestEnrichmentRegistrySharesTheMusicBrainzQueue(t *testing.T) {
	_, ok := enrichmentRegistry(t.Context(), &mbz.MbzErrorCaller{}).Budget(enrichment.BudgetMusicBrainz)
	require.False(t, ok, "a disabled MusicBrainz has no budget to share")
	require.False(t, enrichmentRegistry(t.Context(), &mbz.MbzErrorCaller{}).Available(enrichment.MusicBrainzDescriptor.ID))

	client := mbz.NewMusicBrainzClient(mbz.ClientOpts{RateLimit: 1})
	defer client.Shutdown()
	enabled := enrichmentRegistry(t.Context(), client)
	require.True(t, enabled.Available(enrichment.MusicBrainzDescriptor.ID))
	budget, ok := enabled.Budget(enrichment.BudgetMusicBrainz)
	require.True(t, ok)
	limited, ok := budget.(*enrichmentLimit)
	require.True(t, ok, "the per-minute ceiling wraps the shared budget")
	require.Same(t, client, limited.budget, "all requests still use the same MusicBrainz queue")
}

// concurrentHistoryFixture holds the historical source while the foreground worker continues.
type concurrentHistoryFixture struct {
	history chan struct{}
	live    chan struct{}
}

func (f *concurrentHistoryFixture) ConfigureEnrichmentProviders(context.Context, *enrichment.Registry) error {
	return nil
}
func (f *concurrentHistoryFixture) ResolveNextEnrichmentChain(ctx context.Context, _ *enrichment.Registry) (bool, error) {
	select {
	case <-ctx.Done():
		return false, ctx.Err()
	case <-f.history:
	}
	select {
	case f.live <- struct{}{}:
	default:
	}
	return false, nil
}
func (f *concurrentHistoryFixture) StepHistoricalEnrichment(ctx context.Context, _ *enrichment.Registry) (bool, error) {
	close(f.history)
	<-ctx.Done()
	return false, ctx.Err()
}

// The fixture blocks in its first step and never schedules another look.
func (*concurrentHistoryFixture) HistoricalEnrichmentChanged(context.Context) bool { return true }
func (*concurrentHistoryFixture) NextHistoricalEnrichmentWork(context.Context, time.Time) (time.Time, error) {
	return time.Time{}, nil
}
func (*concurrentHistoryFixture) EnrichmentWake(bool) <-chan struct{} { return nil }
func (*concurrentHistoryFixture) NextEnrichmentWork(context.Context, time.Time) (time.Time, error) {
	return time.Time{}, nil
}

// TestHistoricalWorkerNeverSerializesNewListens proves network waits stay outside the live worker.
func TestHistoricalWorkerNeverSerializesNewListens(t *testing.T) {
	f := &concurrentHistoryFixture{history: make(chan struct{}), live: make(chan struct{}, 1)}
	ctx, cancel := context.WithCancel(t.Context())
	done := startEnrichment(ctx, f, &mbz.MbzErrorCaller{})
	select {
	case <-f.live:
	case <-time.After(time.Second):
		cancel()
		<-done
		t.Fatal("new listens waited for the historical source")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("enrichment workers failed to stop")
	}
}
