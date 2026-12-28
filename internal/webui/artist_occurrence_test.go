package webui

import (
	"bytes"
	"testing"

	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/stretchr/testify/require"
)

// TestOccurrenceCreditLinks renders linked and unlinked credits using the shared public partial.
func TestOccurrenceCreditLinks(t *testing.T) {
	tmpl, err := loadTemplates("/web-assets")
	require.NoError(t, err)
	item := Item{Artists: itemLinks("alpha", []models.SimpleArtist{{ID: 1, Name: "One"}, {Name: "<Unknown guest>"}})}
	require.Equal(t, "/alpha/artist/1", item.Artists[0].URL)
	require.Empty(t, item.Artists[1].URL)
	var out bytes.Buffer
	require.NoError(t, tmpl.ExecuteTemplate(&out, "partial/artists", item))
	body := out.String()
	require.Contains(t, body, `href="/alpha/artist/1"`)
	require.Contains(t, body, `</a>, &lt;Unknown guest&gt;`)
	require.NotContains(t, body, `artist/0`)
	require.NotContains(t, body, `href=""`)
	require.NotContains(t, body, `<Unknown guest>`)
}
