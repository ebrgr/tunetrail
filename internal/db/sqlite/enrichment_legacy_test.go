package sqlite

import (
	"context"

	"github.com/ebrgr/tunetrail/internal/enrichment"
)

// ResolveNextEnrichment keeps the ISSUE-174 entry point: one provider, no fallback.
func (s *Sqlite) ResolveNextEnrichment(ctx context.Context, provider enrichment.Provider) (bool, error) {
	return s.ResolveNextEnrichmentWithFallback(ctx, provider, nil)
}

// ResolveNextEnrichmentWithFallback keeps the ISSUE-175 entry point: Navidrome first, then
// ListenBrainz. It builds the two-provider registry those callers implied and runs the chain.
func (s *Sqlite) ResolveNextEnrichmentWithFallback(ctx context.Context, provider enrichment.Provider, fallback *enrichment.ListenBrainz) (bool, error) {
	registry := enrichment.NewRegistry()
	descriptor := enrichment.SubsonicDescriptor
	descriptor.Chains = []enrichment.Chain{enrichment.ChainIdentity} // The legacy entry point retains its original contract.
	if err := registry.Register(descriptor, provider); err != nil {
		return false, err
	}
	var listenBrainz enrichment.Provider
	if fallback != nil {
		listenBrainz = enrichment.NewListenBrainzProvider(fallback)
	}
	if err := registry.Register(enrichment.ListenBrainzDescriptor, listenBrainz); err != nil {
		return false, err
	}
	return s.ResolveNextEnrichmentChain(ctx, registry)
}
