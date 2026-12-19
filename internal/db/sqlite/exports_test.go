package sqlite

import (
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/testfixtures"
	"github.com/stretchr/testify/require"
)

// TestExportCeilingIsPerProfile pins the export ceiling to the exporting
// profile (ISSUE-274). The ceiling freezes the pagination snapshot: a global
// aggregate would let the listens of other profiles inflate the boundary a
// profile exports against. A small profile must export against its own
// maximum export_sequence, never the server-wide one.
func TestExportCeilingIsPerProfile(t *testing.T) {
	s, _, _ := migrationDB(t, currentSchemaVersion)
	testfixtures.Profile(t, s, 1, "small", "Small", 1)
	testfixtures.Profile(t, s, 2, "large", "Large", 1)
	seedMusic(t, s)

	// Two profiles of very different sizes: three listens against six hundred.
	execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at) VALUES (1,1,100),(1,1,101),(1,1,102)`)
	execSQL(t, s, `WITH RECURSIVE seq(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM seq WHERE n<600)
		INSERT INTO listens(profile_id,track_id,listened_at) SELECT 2,1,200+n FROM seq`)
	ownCeiling := scalar(t, s, `SELECT coalesce(max(export_sequence),0) FROM listens WHERE profile_id=1`)
	globalCeiling := scalar(t, s, `SELECT coalesce(max(export_sequence),0) FROM listens`)
	require.NotEqual(t, globalCeiling, ownCeiling, "fixture must have two profiles of different sizes")

	page, err := s.GetExportPage(t.Context(), db.GetExportPageOpts{ProfileID: 1, Limit: 1000})
	require.NoError(t, err)
	// The other profile's six hundred listens must neither drop the small
	// profile's rows nor inflate the boundary the export reports.
	require.Len(t, page, 3)
	require.EqualValues(t, ownCeiling, page[0].ThroughSequence,
		"the export ceiling must be the exporting profile's own maximum, not the server-wide aggregate")

	// Pagination continues against the same per-profile ceiling and stops
	// cleanly after the last row of the profile.
	next, err := s.GetExportPage(t.Context(), db.GetExportPageOpts{
		ProfileID:       1,
		AfterEventID:    page[len(page)-1].Cursor,
		ThroughSequence: page[0].ThroughSequence,
		Limit:           1000,
	})
	require.NoError(t, err)
	require.Empty(t, next)
}
