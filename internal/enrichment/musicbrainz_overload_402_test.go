package enrichment

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// overload402 serves the queued statuses in order and then valid answers.
func overload402(t *testing.T, statuses *[]int) (*MusicBrainz, *mbCountingBudget, *[]time.Duration) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(*statuses) > 0 {
			status := (*statuses)[0]
			*statuses = (*statuses)[1:]
			if status != 200 {
				w.Header().Set("Retry-After", "2")
				w.WriteHeader(status)
				return
			}
		}
		id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		fmt.Fprintf(w, `{"id":%q,"country":"GB"}`, id)
	}))
	t.Cleanup(server.Close)
	budget := &mbCountingBudget{client: server.Client()}
	p := newMusicBrainz(t, server.URL, "test", budget)
	var waits []time.Duration
	p.wait = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	return p, budget, &waits
}

func artist402(ids ...string) Request {
	request := Request{Chain: ChainMetadata}
	for _, id := range ids {
		request.MetadataTargets = append(request.MetadataTargets, MetadataTarget{Entity: "artist", Name: "A", MBID: id})
	}
	return request
}

// TestMusicBrainzRepeatsRefusedRequest402 repeats a refused request after the server's wait.
func TestMusicBrainzRepeatsRefusedRequest402(t *testing.T) {
	for _, status := range []int{503, 429} {
		statuses := []int{status, status}
		p, budget, waits := overload402(t, &statuses)
		got := p.Lookup(t.Context(), artist402(mbArtistID))
		require.Equal(t, Found, got.Status)
		require.False(t, got.Retryable)
		require.Zero(t, got.BusyUntil)
		require.Equal(t, 3, budget.calls, "every repetition uses the budget")
		require.Equal(t, []time.Duration{2 * time.Second, 2 * time.Second}, *waits)
	}
}

// TestMusicBrainzPauseGrowsAndResets402 pauses only from the second refused call on.
func TestMusicBrainzPauseGrowsAndResets402(t *testing.T) {
	var statuses []int
	p, _, _ := overload402(t, &statuses)
	refused := func() Result {
		statuses = []int{503, 503, 503}
		got := p.Lookup(t.Context(), artist402(mbArtistID))
		require.Equal(t, Failed, got.Status)
		require.Equal(t, "http_503", got.Failure)
		return got
	}
	require.Zero(t, refused().BusyUntil, "an isolated refusal spends its attempt")
	for _, pause := range []time.Duration{5, 10, 20, 40, 80, 160, 300, 300} {
		require.InDelta(t, pause, time.Until(refused().BusyUntil).Seconds(), 1)
	}
	statuses = nil
	require.Equal(t, Found, p.Lookup(t.Context(), artist402(mbArtistID)).Status)
	require.Zero(t, refused().BusyUntil, "an answer ends the streak")
}

// TestMusicBrainzMixedFailureIsNotBusy402 keeps spending attempts when another cause also failed.
func TestMusicBrainzMixedFailureIsNotBusy402(t *testing.T) {
	statuses := []int{500, 503, 503, 503, 503, 503, 503}
	p, _, _ := overload402(t, &statuses)
	got := p.Lookup(t.Context(), artist402(mbArtistID, recordingA, recordingB))
	require.True(t, got.Retryable)
	require.Zero(t, got.BusyUntil)
}

// TestMusicBrainzMergedEntity402 follows one redirect within the budget and rejects any other.
func TestMusicBrainzMergedEntity402(t *testing.T) {
	const merged = "11111111-2222-4333-8444-555555555555"
	for name, tc := range map[string]struct {
		location string
		found    bool
		calls    int
	}{
		"merged":           {"/ws/2/artist/" + merged + "?fmt=json", true, 2},
		"other type":       {"/ws/2/release/" + merged, false, 1},
		"other server":     {"https://example.org/ws/2/artist/" + merged, false, 1},
		"same address":     {"/ws/2/artist/" + mbArtistID, false, 1},
		"missing":          {"", false, 1},
		"another redirect": {"/ws/2/artist/" + recordingA, false, 2},
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, merged) {
					require.Equal(t, "genres+tags", r.URL.Query().Get("inc"))
					fmt.Fprintf(w, `{"id":%q,"country":"GB"}`, merged)
					return
				}
				w.Header().Set("Location", tc.location)
				w.WriteHeader(http.StatusMovedPermanently)
			}))
			defer server.Close()
			budget := &mbCountingBudget{client: server.Client()}
			got := newMusicBrainz(t, server.URL, "test", budget).Lookup(t.Context(), artist402(mbArtistID))
			require.Equal(t, tc.calls, budget.calls)
			require.Equal(t, tc.found, got.Status == Found)
			if !tc.found {
				require.Equal(t, "http_301", got.Failure)
			} else {
				require.Equal(t, mbArtistID, got.MetadataOutcomes[0].Target.MBID, "the answer stays under the requested ID")
			}
		})
	}
}
