package catalog

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestFeaturedLookupBound verifies whole-credit priority and the substring limit.
func TestFeaturedLookupBound(t *testing.T) {
	const band = "Florence and the Machine"
	const long = "A, B, C, D, E, F, G, H, " + band
	for _, tc := range []struct {
		credit, known string
		want          []string
		probes        int
	}{
		{"Brandy, " + band, "Brandy, " + band, []string{"Host", "Brandy, " + band}, 3},
		{"Brandy, " + band, band, []string{"Host", "Brandy", band}, 3},
		{"A, B, C, D, E, F, G, H", "", strings.Fields("Host A B C D E F G H"), 28},
		{long, long, []string{"Host", long}, 1},
		{long, band, append(strings.Fields("Host A B C D E F G H"), "Florence", "the Machine"), 1},
	} {
		t.Run(tc.credit+" has "+tc.known, func(t *testing.T) {
			calls := 0
			got, err := parseArtistsWithCatalog("Host", "Song (feat. "+tc.credit+")", nil, func(names []string) (map[string]bool, error) {
				calls++
				require.Len(t, names, tc.probes)
				known := make(map[string]bool)
				for _, name := range names {
					if name == tc.known {
						known[name] = true
					}
				}
				return known, nil
			})
			require.NoError(t, err)
			require.Equal(t, 1, calls)
			require.Equal(t, tc.want, got)
		})
	}
}
