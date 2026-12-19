package sqlite

import (
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/stretchr/testify/require"
)

// remergeFixture349 returns standalone occurrences with linked receipts, so that the recording
// guard trigger rejects any move that recording_moves does not explain.
func remergeFixture349(t *testing.T, mbidOfFirst string) (*Sqlite, []int64) {
	t.Helper()
	s := convertedOccurrenceFixture(t)
	return s, []int64{
		standaloneOccurrence(t, s, "Song A", mbidOfFirst, 500, "a"),
		standaloneOccurrence(t, s, "Song B", "", 501, "b"),
		standaloneOccurrence(t, s, "Song C", "", 502, "c"),
	}
}

func merge349(t *testing.T, s *Sqlite, from, to int64) {
	t.Helper()
	require.NoError(t, s.MergeTracks(t.Context(), int32(from), int32(to)))
}

func split349(t *testing.T, s *Sqlite, occurrence int64) {
	t.Helper()
	plan, err := s.PreviewCatalogMutation(t.Context(), db.CatalogPlan{Action: "split", Kind: "track", From: int32(occurrence)})
	require.NoError(t, err)
	require.NoError(t, s.ApplyCatalogMutation(t.Context(), plan))
}

func undo349(t *testing.T, s *Sqlite, from, to int64) {
	t.Helper()
	require.NoError(t, s.UndoTrackMerge(t.Context(), int32(from), int32(to)))
}

// listed349 returns the undoable merges of one track as source/destination pairs.
func listed349(t *testing.T, s *Sqlite, track int64) [][2]int64 {
	t.Helper()
	merges, err := s.UndoableTrackMerges(t.Context(), int32(track))
	require.NoError(t, err)
	pairs := [][2]int64{}
	for _, m := range merges {
		pairs = append(pairs, [2]int64{int64(m.Source), int64(m.Destination)})
	}
	return pairs
}

func recordings349(t *testing.T, s *Sqlite, occurrences ...int64) []int {
	t.Helper()
	var out []int
	for _, id := range occurrences {
		out = append(out, recordingOf(t, s, id))
	}
	return out
}

// TestMergeAgainAfterSplit merges a pair, separates one side and merges the same pair again.
func TestMergeAgainAfterSplit(t *testing.T) {
	for _, test := range []struct {
		name, mbid     string
		split, inverse bool // split the second track; merge the second time in the opposite order
	}{
		{name: "source separated"},
		{name: "destination separated", split: true},
		{name: "source separated, inverted pair", inverse: true},
		{name: "destination separated, inverted pair", split: true, inverse: true},
		// An MBID on the source makes the merge move the destination's occurrences instead.
		{name: "source with MBID, moved side separated", mbid: "fa000000-0000-4000-8000-000000000349", split: true},
		{name: "source with MBID, kept side separated", mbid: "fa000000-0000-4000-8000-000000000349"},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, ids := remergeFixture349(t, test.mbid)
			a, b := ids[0], ids[1]
			merge349(t, s, a, b)
			if test.split {
				split349(t, s, b)
			} else {
				split349(t, s, a)
			}
			separated := recordings349(t, s, a, b)
			require.NotEqual(t, separated[0], separated[1])

			from, to := a, b
			if test.inverse {
				from, to = b, a
			}
			merge349(t, s, from, to)
			require.Equal(t, recordingOf(t, s, a), recordingOf(t, s, b))
			// Only the new merge is offered; the one broken by the separation is gone.
			require.Equal(t, [][2]int64{{from, to}}, listed349(t, s, a))

			undo349(t, s, from, to)
			require.Equal(t, separated, recordings349(t, s, a, b), "undo returns to the separated state")
			require.Empty(t, listed349(t, s, a))
			require.Empty(t, listed349(t, s, b))
			require.Zero(t, scalar(t, s, `SELECT count(*) FROM ingest_events e JOIN occurrences o ON o.id=e.occurrence_id
				WHERE e.recording_id<>o.recording_id`), "receipts follow their occurrences")
			require.NoError(t, checkDatabase(s.db))
		})
	}
}

// TestSeparationKeepsSiblingUndo separates one of two tracks moved by the same merge: the other
// one stays reversible, and a later merge never carries an older origin with it.
func TestSeparationKeepsSiblingUndo(t *testing.T) {
	s, ids := remergeFixture349(t, "")
	a, b, c := ids[0], ids[1], ids[2]
	original := recordings349(t, s, a, b, c)
	merge349(t, s, c, a) // a and c share a's recording
	merge349(t, s, a, b) // both move to b's recording
	split349(t, s, a)
	separated := recordingOf(t, s, a)
	// The sibling is still reversible after the separation.
	require.Equal(t, [][2]int64{{a, b}}, listed349(t, s, b))

	merge349(t, s, a, b)
	undo349(t, s, a, b)
	require.Equal(t, []int{separated, original[1], original[1]}, recordings349(t, s, a, b, c),
		"undoing the second merge must not move the sibling the second merge never touched")
}

// TestSeparationInChain covers three tracks merged in a chain, one of them separated afterwards.
func TestSeparationInChain(t *testing.T) {
	s, ids := remergeFixture349(t, "")
	a, b, c := ids[0], ids[1], ids[2]
	original := recordings349(t, s, a, b, c)
	merge349(t, s, a, b)
	merge349(t, s, b, c)
	split349(t, s, a)
	separated := recordingOf(t, s, a)
	require.Empty(t, listed349(t, s, a), "no older merge keeps a claim over the separated track")
	require.Equal(t, [][2]int64{{b, c}}, listed349(t, s, c))

	merge349(t, s, a, c)
	undo349(t, s, b, c)
	require.Equal(t, []int{original[2], original[1], original[2]}, recordings349(t, s, a, b, c),
		"undoing b into c leaves the re-merged track with c")
	undo349(t, s, a, c)
	require.Equal(t, []int{separated, original[1], original[2]}, recordings349(t, s, a, b, c))
	require.Empty(t, listed349(t, s, c))

	// The same chain can be built again, twice over the same pairs, and undone in reverse order.
	merge349(t, s, a, b)
	merge349(t, s, b, c)
	undo349(t, s, b, c)
	undo349(t, s, a, b)
	require.Equal(t, []int{separated, original[1], original[2]}, recordings349(t, s, a, b, c))
	require.NoError(t, checkDatabase(s.db))
}

// TestSeparatingMiddleOfChain separates the middle track of a chain: the later undo still
// returns the first track to where it was, without moving the separated one.
func TestSeparatingMiddleOfChain(t *testing.T) {
	s, ids := remergeFixture349(t, "")
	a, b, c := ids[0], ids[1], ids[2]
	original := recordings349(t, s, a, b, c)
	merge349(t, s, a, b)
	merge349(t, s, b, c)
	split349(t, s, b)
	separated := recordingOf(t, s, b)
	undo349(t, s, b, c)
	require.Equal(t, []int{original[1], separated, original[2]}, recordings349(t, s, a, b, c))
	undo349(t, s, a, b)
	require.Equal(t, []int{original[0], separated, original[2]}, recordings349(t, s, a, b, c))
}
