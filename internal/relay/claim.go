package relay

import "github.com/ebrgr/tunetrail/internal/relay/policy"

// Compatibility sentinels retain the same error identity across both package paths.
var (
	ErrConfigInvalid = policy.ErrConfigInvalid
	ErrSourceInvalid = policy.ErrSourceInvalid
	ErrUpstream      = policy.ErrUpstream
)

type Batch = policy.Batch
type Item = policy.Item
