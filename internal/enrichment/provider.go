// Package enrichment implements external metadata providers.
package enrichment

import (
	"github.com/ebrgr/tunetrail/internal/enrichment/types"
)

type Status = types.Status
type Declaration = types.Declaration
type MetadataTarget = types.MetadataTarget
type MetadataOutcome = types.MetadataOutcome
type Request = types.Request
type Result = types.Result
type Provider = types.Provider
type MetadataSearcher = types.MetadataSearcher
type ListenBrainzRequest = types.ListenBrainzRequest
type Chain = types.Chain
type Eligibility = types.Eligibility
type Descriptor = types.Descriptor
type Budget = types.Budget
type Registry = types.Registry

const (
	Found                = types.Found
	Absent               = types.Absent
	Ambiguous            = types.Ambiguous
	Disabled             = types.Disabled
	Failed               = types.Failed
	ChainIdentity        = types.ChainIdentity
	ChainMetadata        = types.ChainMetadata
	EligibleConfigured   = types.EligibleConfigured
	EligibleProfileRelay = types.EligibleProfileRelay
	BudgetMusicBrainz    = types.BudgetMusicBrainz
)
