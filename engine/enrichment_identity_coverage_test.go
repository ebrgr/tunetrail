package engine

import (
	"context"
	"testing"

	"github.com/ebrgr/tunetrail/internal/enrichment"
	"github.com/ebrgr/tunetrail/internal/mbz"
)

// TestIdentityProviderCoverage makes a newly registered identity source require its own simulated case.
func TestIdentityProviderCoverage(t *testing.T) {
	cases := map[string]bool{"navidrome-subsonic": true, "musicbrainz": true, "listenbrainz": true}
	registry := enrichmentRegistry(context.Background(), &mbz.MbzErrorCaller{})
	for _, descriptor := range registry.Descriptors() {
		if descriptor.In(enrichment.ChainIdentity) && !cases[descriptor.ID] {
			t.Errorf("identity provider %q needs a case in TestIdentityAbsenceProviders", descriptor.ID)
		}
	}
}
