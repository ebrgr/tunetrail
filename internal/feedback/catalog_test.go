package feedback

import (
	"context"
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/stretchr/testify/require"
)

// asked67 records the identifiers of a lookup.
type asked67 struct {
	db.RecordingFeedbackReader
	mbids, msids []string
	calls        int
}

func (s *asked67) FeedbackRecordingTracks(_ context.Context, mbids, msids []string, metadata bool, _ func(map[string]any) (string, error)) ([]db.FeedbackTrack, error) {
	s.mbids, s.msids, s.calls = mbids, msids, s.calls+1
	return []db.FeedbackTrack{{RecordingMBID: "a"}}, nil
}

// TestEntryTracks67 covers entries with both identifiers, which the table refuses to store,
// and never asks for an empty one.
func TestEntryTracks67(t *testing.T) {
	store := &asked67{}
	tracks, err := EntryTracks(t.Context(), store, []db.RecordingFeedback{{RecordingMBID: "a", RecordingMSID: "b"}, {RecordingMSID: "c"}, {RecordingMBID: "d"}, {}})
	require.NoError(t, err)
	require.Len(t, tracks, 1)
	require.Equal(t, []string{"a", "d"}, store.mbids)
	require.Equal(t, []string{"b", "c"}, store.msids)

	tracks, err = EntryTracks(t.Context(), store, []db.RecordingFeedback{{}})
	require.NoError(t, err)
	require.Empty(t, tracks)
	require.Equal(t, 1, store.calls)

	both := db.RecordingFeedback{RecordingMBID: "a", RecordingMSID: "b"}
	require.True(t, Matches(both, db.FeedbackTrack{RecordingMBID: "x", RecordingMSID: "b"}))
	require.True(t, Matches(both, db.FeedbackTrack{RecordingMBID: "a", RecordingMSID: "x"}))
	require.False(t, Matches(both, db.FeedbackTrack{}))
	require.False(t, Matches(db.RecordingFeedback{}, db.FeedbackTrack{}))
}
