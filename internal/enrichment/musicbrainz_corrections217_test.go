package enrichment

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestRecordingDirectDate217 keeps an available date without a second request.
func TestRecordingDirectDate217(t *testing.T) {
	for _, tc := range []struct {
		name, date          string
		status              int
		found, empty, retry bool
	}{
		{"date", "1999-05-01", 200, true, false, false},
		{"empty", "", 200, false, true, false},
		{"temporary failure", "", 500, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				require.Equal(t, "/ws/2/recording/"+recordingA, r.URL.Path)
				w.WriteHeader(tc.status)
				fmt.Fprintf(w, `{"id":%q,"first-release-date":%q}`, recordingA, tc.date)
			}))
			defer server.Close()
			provider := newMusicBrainz(t, server.URL, "test", &mbCountingBudget{client: server.Client()})
			got := provider.Lookup(t.Context(), Request{Chain: ChainMetadata, MetadataTargets: []MetadataTarget{{Entity: "recording", MBID: recordingA}}})
			require.Equal(t, 1, calls)
			require.Equal(t, tc.retry, got.Retryable)
			if tc.found {
				require.Len(t, got.Declarations, 1)
				require.Equal(t, tc.date, got.Declarations[0].Value)
				require.Len(t, got.MetadataOutcomes, 1)
				require.False(t, got.MetadataOutcomes[0].Empty)
			}
			if tc.empty {
				require.Len(t, got.MetadataOutcomes, 1)
				require.True(t, got.MetadataOutcomes[0].Empty)
			}
		})
	}
}
