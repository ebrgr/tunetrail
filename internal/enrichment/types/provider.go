// Package types defines scoped external metadata declarations.
package types

import (
	"context"
	"time"

	"github.com/ebrgr/tunetrail/internal/ingest"
)

// Status describes a completed lookup independently of the ingest state.
type Status string

const (
	Found     Status = "found"
	Absent    Status = "absent"
	Ambiguous Status = "ambiguous"
	Disabled  Status = "disabled"
	Failed    Status = "failed"
)

// Declaration records a provider's claim, not independently verified identity.
type Declaration struct {
	Entity     string
	Name       string
	Field      string
	Value      string
	Source     string
	ObservedAt time.Time
}

// MetadataTarget identifies one catalog entity and its known MusicBrainz identifier.
type MetadataTarget struct {
	Entity string
	Name   string
	MBID   string
	// GroupMBID fences a release's group date when the group is independently known.
	GroupMBID string
}

// MetadataOutcome records a definitive per-entity answer, including an empty answer.
type MetadataOutcome struct {
	Target MetadataTarget
	Empty  bool
}

// Request is scoped to the owner and provider instance for caching and storage.
// The fields after Snapshot are filled by the chain runner (ISSUE-214); they are excluded from
// JSON so providers that hash the request for their cache keep the same keys.
type Request struct {
	ProfileID int32
	Snapshot  ingest.Snapshot
	// Chain names the question being asked.
	Chain Chain `json:"-"`
	// MetadataPresent is scoped to this occurrence, profile, source and instance.
	MetadataPresent bool `json:"-"`
	// MetadataTargets are the entities still needing a lookup from this source.
	MetadataTargets []MetadataTarget `json:"-"`
	// Credential and Generation bind a token-bound provider to the approved credential of the
	// profile that owns the receipt. The credential is never logged or stored.
	Credential string `json:"-"`
	Generation int64  `json:"-"`
	// Recording and Artists list the fields a token-bound provider must still resolve, computed
	// from local evidence before the call.
	Recording bool     `json:"-"`
	Artists   []string `json:"-"`
	// BypassCache skips a provider's in-memory answer so a user-requested reconsult reaches the
	// external source; the fresh answer still replaces the cached one for the other listens.
	BypassCache bool `json:"-"`
	// ReleaseMBID is the album ID a lookup may rely on (#85): the shared catalog's, else the one the
	// listen carried, else the single ID declared for this profile. Empty when none is known.
	ReleaseMBID string `json:"-"`
	// ByAlbum asks a provider to resolve the album first and to answer for the track from it, so
	// the tracks of an album share the requests (#85). It is set for historical work only: a new
	// listen arrives alone, and an album search for it would cost more than it saves.
	ByAlbum bool `json:"-"`
	// TrackDurationMS is the length the catalog has for the track, for a listen that reported none
	// (#85). It can be the time played, which is shorter than the track, so it only rules out a
	// shorter recording or tells apart recordings with the same title. Zero when unknown.
	TrackDurationMS int64 `json:"-"`
	// Prior holds the MusicBrainz IDs that other sources already stored for this listen's
	// recording and artists (Entity, Name, Field, Value and Source only). A provider reads it to
	// leave alone the fields that are already resolved: the chain stops per field, not per receipt.
	// A provider returns Absent without network use when nothing it provides is still open.
	Prior []Declaration `json:"-"`
}

// Result carries field-level claims; this provider returns only missing identifiers.
type Result struct {
	// Reason is a bounded diagnostic code, never provider text or credentials.
	Reason string
	// Failure is a bounded code saying why a lookup failed. It is only logged: unlike Reason, it
	// never reaches the health page (ISSUE-397).
	Failure string
	// BusyUntil is set when an overloaded service caused every failure of the lookup, and says when
	// to try again. Such a pass does not spend an attempt of the receipt (ISSUE-402).
	BusyUntil    time.Time
	Status       Status
	Declarations []Declaration
	// AmbiguousAnswer records ambiguity even when a partial response also has useful declarations.
	AmbiguousAnswer bool
	// Retryable marks a partial response that should be attempted on a later listen.
	Retryable bool
	// MetadataOutcomes covers only entities that received conclusive responses.
	MetadataOutcomes []MetadataOutcome
	// IdentityAbsent means a completed, unambiguous lookup resolved no open identity field.
	IdentityAbsent bool
	// DefinitiveAbsent means a real lookup found no usable track data.
	DefinitiveAbsent bool
}

// Provider isolates source-specific lookup from persistence and reconciliation.
type Provider interface {
	Lookup(context.Context, Request) Result
	Instance() string
}
