package sqlite

import (
	"database/sql/driver"

	enrichtypes "github.com/ebrgr/tunetrail/internal/enrichment/types"
	sqlite3 "modernc.org/sqlite"
)

func init() {
	// instance_key lets SQL compare stored instances exactly the way the Go code does (ISSUE-226):
	// a URL-shaped value — a MusicBrainz endpoint recorded by earlier versions, possibly with an
	// embedded credential — collapses onto the hash of its credential-free endpoint, so rows kept
	// under the raw URL still match the validated configuration without a migration. Opaque values
	// such as the Subsonic hash pass through unchanged. Registered before the first connection is
	// opened, so every connection exposes the function.
	err := sqlite3.RegisterFunction("instance_key", &sqlite3.FunctionImpl{
		NArgs:         1,
		Deterministic: true,
		Scalar: func(_ *sqlite3.FunctionContext, args []driver.Value) (driver.Value, error) {
			if args[0] == nil {
				return nil, nil
			}
			raw, ok := args[0].(string)
			if !ok {
				return nil, nil
			}
			return enrichtypes.InstanceKey(raw), nil
		},
	})
	if err != nil {
		panic(err)
	}
}
