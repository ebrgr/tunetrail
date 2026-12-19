package db_test

import (
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/stretchr/testify/require"
)

func TestPeriodUnset(t *testing.T) {
	var p db.Period
	require.True(t, p.IsZero())
}
