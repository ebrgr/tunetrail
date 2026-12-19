package types

import (
	"context"

	"github.com/ebrgr/tunetrail/internal/ingest"
)

const (
	SubsonicSource     = "navidrome-subsonic"
	MusicBrainzSource  = "musicbrainz-search"
	ListenBrainzBase   = "https://api.listenbrainz.org/1"
	ListenBrainzSource = "listenbrainz-lookup"
)

// IdentityCarriesMetadata marks Subsonic's combined lookup; other providers must not implement it.
type IdentityCarriesMetadata interface{ IdentityCarriesMetadata() }

// ListenBrainzRequest carries local evidence and the individual fields still eligible.
type ListenBrainzRequest struct {
	ProfileID  int32
	Generation int64
	Snapshot   ingest.Snapshot
	Recording  bool
	Artists    []string
	// BypassCache skips the in-memory mapper answer for a user-requested reconsult.
	BypassCache bool
}

// MetadataSearcher offers explicit text search without changing catalog identity.
// Results are suggestions: the owner must save reviewed descriptive fields.
type MetadataSearcher interface {
	SearchMetadata(context.Context, Request, string) Result
	SupportsMetadataSearch(string) bool
}
