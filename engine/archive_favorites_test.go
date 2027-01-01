package engine

import (
	"bytes"
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/export"
	"github.com/stretchr/testify/require"
)

// TestArchiveRestoresFavoritesPerProfile restores one profile's favorites, with no listen at all, over existing ones.
func TestArchiveRestoresFavoritesPerProfile(t *testing.T) {
	source := newProfileTestApp(t)
	first, second := db.WithProfile(t.Context(), 1), db.WithProfile(t.Context(), 2)
	byMBID := db.RecordingFeedback{RecordingMBID: "00000000-0000-4000-8000-000000000001", Score: 1, Created: 200}
	byMSID := db.RecordingFeedback{RecordingMSID: "00000000-0000-5000-8000-000000000002", Score: -1, Created: 100}
	other := db.RecordingFeedback{RecordingMBID: "00000000-0000-4000-8000-000000000003", Score: 1, Created: 300}
	require.NoError(t, source.store.SetRecordingFeedback(first, byMBID, false))
	require.NoError(t, source.store.SetRecordingFeedback(first, byMSID, false))
	require.NoError(t, source.store.SetRecordingFeedback(second, other, false))
	data, doc := export103(t, source, "")
	require.Empty(t, doc.Listens)
	require.Equal(t, []db.RecordingFeedback{byMBID, byMSID}, doc.Favorites)

	target := newProfileTestApp(t)
	older, local := byMBID, db.RecordingFeedback{RecordingMBID: "00000000-0000-4000-8000-000000000004", Score: 1, Created: 50}
	older.Score, older.Created = -1, 10
	require.NoError(t, target.store.SetRecordingFeedback(first, older, false))
	require.NoError(t, target.store.SetRecordingFeedback(first, local, false))
	require.NoError(t, target.store.SetRecordingFeedback(second, local, false))
	import103(t, target, data, 303)
	values, err := target.store.RecordingFeedback(first)
	require.NoError(t, err)
	require.Equal(t, []db.RecordingFeedback{byMBID, byMSID, local}, values)
	values, err = target.store.RecordingFeedback(second)
	require.NoError(t, err)
	require.Equal(t, []db.RecordingFeedback{local}, values)

	// The package carries the same history, so its restore from the import folder keeps them too.
	profile, err := source.store.GetListeningProfileByID(t.Context(), 1)
	require.NoError(t, err)
	var zipped bytes.Buffer
	require.NoError(t, export.ExportPackage(t.Context(), profile, source.store, TestImageCache(), &zipped))
	packaged := newProfileTestApp(t)
	folder103(t, packaged, zipped.Bytes(), 204)
	values, err = packaged.store.RecordingFeedback(first)
	require.NoError(t, err)
	require.Equal(t, []db.RecordingFeedback{byMBID, byMSID}, values)
}
