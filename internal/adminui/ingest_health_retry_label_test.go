package adminui

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestFailedEnrichmentLabelsPromiseNoRetry guards the labels of counts that include jobs whose
// retries are exhausted (ISSUE-397).
func TestFailedEnrichmentLabelsPromiseNoRetry(t *testing.T) {
	page, err := os.ReadFile("../../assets/templates/admin/ingest-health.html")
	require.NoError(t, err)
	for file, promise := range map[string]string{"en": "retry", "pt-BR": "nova tentativa"} {
		data, err := os.ReadFile("../../langs/" + file + ".json")
		require.NoError(t, err)
		var catalog map[string]any
		require.NoError(t, json.Unmarshal(data, &catalog))
		for _, key := range []string{"admin.enrichment.failed", "admin.health.provider_failures", "admin.health.source_failed"} {
			text, ok := catalog[key].(string)
			require.True(t, ok, key)
			require.NotContains(t, text, promise, key)
			if file == "en" {
				require.Contains(t, string(page), `{{tr "`+key+`" "`+text+`"}}`, "template fallback")
			}
		}
	}
}
