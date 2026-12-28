package testfixtures

import (
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	feedbackview "github.com/ebrgr/tunetrail/internal/feedback"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// FeedbackHistory writes a generated history of profiles 1 and 2 in which few titles, artists and
// albums make many occurrences share an MSID, with and without an MBID, and returns preferences that
// profile 1 may have stored: by MBID, by MSID, heard only by the other profile, and never heard. It
// fails when the history lacks a case that makes the choice of the first match matter (#67).
func FeedbackHistory(t testing.TB, store interface {
	OccurrenceStore
	db.FeedbackStore
}, seed uint64) []db.RecordingFeedback {
	t.Helper()
	rng := rand.New(rand.NewPCG(seed, 67))
	exec := func(query string, args ...any) {
		t.Helper()
		require.NoError(t, store.Exec(query, args...))
	}
	id := func() string {
		return uuid.Must(uuid.NewRandomFromReader(randomBytes{rng})).String()
	}
	base := time.Now().Add(-1000 * time.Hour).Unix()
	const first, last = 1000, 1160
	for n := range 5 {
		artist, album := fmt.Sprintf("Generated Artist %d", n%2), fmt.Sprintf("Generated Album %d", n%2)
		if n == 4 { // the resolver only takes the unambiguous names of the variants
			artist, album = "Generated Variants", "Generated Variants"
		}
		exec(`INSERT INTO artists(id) VALUES(?)`, first+n)
		exec(`INSERT INTO artist_aliases VALUES(?,?,'User',1)`, first+n, artist)
		exec(`INSERT INTO releases(id) VALUES(?)`, first+n)
		exec(`INSERT INTO release_aliases VALUES(?,?,'User',1)`, first+n, album)
		exec(`INSERT INTO artist_releases VALUES(?,?,1)`, first+n, first+n)
	}
	for n := first; n < last; n++ {
		title, artist, album := fmt.Sprintf("Generated Song %d", rng.IntN(12)), first+rng.IntN(4), first+rng.IntN(4)
		if n < first+2 {
			title, artist, album = fmt.Sprintf("Generated Variant %d", n), first+4, first+4
		}
		exec(`INSERT INTO tracks(id,release_id,duration) VALUES(?,?,60)`, n, album)
		exec(`INSERT INTO track_aliases VALUES(?,?,'User',1)`, n, title)
		exec(`INSERT INTO artist_tracks VALUES(?,?,1)`, artist, n)
	}
	// Two occurrences report another duration in a later listen, which gives each a second MSID.
	for n := first; n < first+2; n++ {
		for i, duration := range []int{60, 90} {
			exec(`UPDATE tracks SET duration=? WHERE id=?`, duration, n)
			OccurrenceListen(t, store, db.SaveListenOpts{ProfileID: 1, TrackID: int32(n), Time: time.Unix(base+int64(i*600), 0)})
		}
	}
	for n := first; n < last; n++ {
		if n >= first+2 && rng.IntN(5) == 0 { // the same recording on another release
			exec(`UPDATE occurrences SET recording_id=(SELECT recording_id FROM occurrences WHERE id=?) WHERE id=?`, first+rng.IntN(n-first), n)
		} else if n != first && rng.IntN(2) == 0 {
			exec(`UPDATE recordings SET musicbrainz_id=?,mbid_source='validated' WHERE id=(SELECT recording_id FROM occurrences WHERE id=?)`, id(), n)
		}
	}
	for range 260 { // few moments, so the tie-breaks of the catalog order count
		exec(`INSERT INTO listens(profile_id,track_id,listened_at) VALUES(?,?,?)`, 1+rng.IntN(2), first+2+rng.IntN(last-first-2), base+int64(rng.IntN(40))*60)
	}

	own, err := feedbackview.FeedbackCatalog(db.WithProfile(t.Context(), 1), store)
	require.NoError(t, err)
	other, err := feedbackview.FeedbackCatalog(db.WithProfile(t.Context(), 2), store)
	require.NoError(t, err)
	mbids, msids, durations, seen := map[string]db.FeedbackTrack{}, map[string]db.FeedbackTrack{}, map[int32]bool{}, map[string]bool{}
	var entries []db.RecordingFeedback
	known := map[db.RecordingFeedback]bool{}
	add := func(f db.RecordingFeedback) {
		if (f.RecordingMBID != "" || f.RecordingMSID != "") && !known[f] {
			known[f] = true
			entries = append(entries, f)
		}
	}
	for _, track := range own {
		seen["two durations of an occurrence"] = seen["two durations of an occurrence"] || durations[track.OccurrenceID]
		durations[track.OccurrenceID] = true
		if older, ok := mbids[track.RecordingMBID]; ok && track.RecordingMBID != "" && older.OccurrenceID != track.OccurrenceID {
			seen["an MBID on two occurrences"] = true
		}
		if newer, ok := msids[track.RecordingMSID]; !ok {
			msids[track.RecordingMSID] = track
		} else if track.RecordingMBID != "" && newer.RecordingMBID == "" {
			seen["an MSID mapped only by an older row"] = true
		} else if track.RecordingMBID != "" && newer.RecordingMBID != track.RecordingMBID {
			seen["an MSID with two MBIDs"] = true
		}
		mbids[track.RecordingMBID] = track
		add(db.RecordingFeedback{RecordingMBID: track.RecordingMBID})
		add(db.RecordingFeedback{RecordingMSID: track.RecordingMSID})
	}
	for _, track := range other {
		if _, ok := mbids[track.RecordingMBID]; !ok {
			seen["an MBID heard only by the other profile"] = true
			add(db.RecordingFeedback{RecordingMBID: track.RecordingMBID})
		}
		if _, ok := msids[track.RecordingMSID]; !ok {
			seen["an MSID heard only by the other profile"] = true
			add(db.RecordingFeedback{RecordingMSID: track.RecordingMSID})
		}
	}
	require.Len(t, seen, 6, "the generated history misses a case: %v", seen)
	for range 6 {
		add(db.RecordingFeedback{RecordingMBID: id()})
		add(db.RecordingFeedback{RecordingMSID: id()})
	}
	rng.Shuffle(len(entries), func(i, j int) { entries[i], entries[j] = entries[j], entries[i] })
	for i := range entries {
		entries[i].Score, entries[i].Created = 1, base+int64(rng.IntN(20)) // few moments, for ties
		if rng.IntN(6) == 0 {
			entries[i].Score = -1
		}
	}
	return entries
}

// randomBytes feeds identifiers from the seeded generator.
type randomBytes struct{ rng *rand.Rand }

func (r randomBytes) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = byte(r.rng.Uint32())
	}
	return len(p), nil
}
