package engine

import (
	"testing"

	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/ebrgr/tunetrail/internal/utils"
	"github.com/stretchr/testify/require"
)

// TestValidateDefaultAccount275 accepts the defaults and overrides and refuses values outside the
// profile address rules (ISSUE-275). It never reloads cfg: the package's engine runs on it.
func TestValidateDefaultAccount275(t *testing.T) {
	require.NoError(t, validateDefaultAccount("default", "changeme"))
	require.NoError(t, validateDefaultAccount("maria", "another-secret"))
	for _, c := range []struct{ user, pass, want string }{
		{"admin", "changeme", "reserved word"},
		{"Bad Name", "changeme", "not a valid profile address"},
		{"default", "short", "between 8 and 72"},
	} {
		require.ErrorContains(t, validateDefaultAccount(c.user, c.pass), c.want)
	}
}

// TestUsesDefaultPassword275 detects the configured default password from its hash only.
func TestUsesDefaultPassword275(t *testing.T) {
	hash, err := utils.HashPassword([]byte(cfg.DefaultPassword()))
	require.NoError(t, err)
	require.True(t, usesDefaultPassword(hash))
	other, err := utils.HashPassword([]byte("something-else"))
	require.NoError(t, err)
	require.False(t, usesDefaultPassword(other))
	require.False(t, usesDefaultPassword(nil))
}
