package engine

import (
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/utils"
	"github.com/stretchr/testify/require"
)

// These shortcuts apply to this test binary only, before TestMain starts any server.
func init() {
	utils.UseMinimumPasswordCostForTests()
	ingestRecoveryInterval = 20 * time.Millisecond
}

// TestServerKeepsRecoveryInterval pins the pace of the real server.
func TestServerKeepsRecoveryInterval(t *testing.T) {
	require.Equal(t, time.Second, defaultIngestRecoveryInterval)
}
