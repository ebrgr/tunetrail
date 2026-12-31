package sqlite

import (
	"database/sql"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// tableCounts152 counts the rows of every table.
func tableCounts152(t *testing.T, s *Sqlite) map[string]int {
	t.Helper()
	rows, err := s.db.Query(`SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'`)
	require.NoError(t, err)
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		require.NoError(t, rows.Scan(&name))
		names = append(names, name)
	}
	require.NoError(t, rows.Err())
	counts := map[string]int{}
	for _, name := range names {
		counts[name] = scalar(t, s, fmt.Sprintf("SELECT count(*) FROM %q", name))
	}
	return counts
}

// TestPlaybackWritesOnlyTheCatalog152 compares every table around a notice: identifying writes nothing, and
// creating adds only catalog rows, so there is no listen, receipt, normalization or enrichment work.
func TestPlaybackWritesOnlyTheCatalog152(t *testing.T) {
	s := mergeFixture(t)
	rule, err := s.SaveMetadataRule(t.Context(), ingest.Rule{Field: ingest.FieldTitle, Operation: ingest.RemoveSuffix, Pattern: " - Remastered"})
	require.NoError(t, err)
	require.NoError(t, s.SetMetadataRuleActive(t.Context(), rule.ID, rule.Revision, true))
	catalogTables := []string{"artists", "artist_aliases", "releases", "release_aliases", "artist_releases", "tracks", "track_aliases",
		"artist_tracks", "recordings", "occurrences", "occurrence_credits"}
	for _, snapshot := range []ingest.Snapshot{
		{Artist: "New Artist", Title: "Song - Remastered", Release: "New Album", ReleaseMBID: uuid.NewString()},
		{Artist: "Another Artist", Title: "No Album"},
	} {
		before := tableCounts152(t, s)
		id, err := s.IdentifyPlayback(t.Context(), 1, snapshot)
		require.NoError(t, err)
		require.Zero(t, id)
		require.Equal(t, before, tableCounts152(t, s))
		result, err := s.ResolvePlayback(t.Context(), 1, snapshot, &mbz.MbzErrorCaller{})
		require.NoError(t, err)
		require.NotZero(t, result.TrackID)
		after := tableCounts152(t, s)
		require.Greater(t, after["occurrences"], before["occurrences"])
		for table, n := range after {
			if !slices.Contains(catalogTables, table) {
				require.Equal(t, before[table], n, table)
			}
		}
		again, err := s.ResolvePlayback(t.Context(), 2, snapshot, &mbz.MbzErrorCaller{})
		require.NoError(t, err)
		require.Equal(t, result.TrackID, again.TrackID)
		require.Equal(t, after, tableCounts152(t, s))
	}
	require.Equal(t, 1, scalar(t, s, "SELECT count(*) FROM track_aliases WHERE alias='Song'"))
	require.Zero(t, scalar(t, s, "SELECT count(*) FROM releases WHERE musicbrainz_id IS NOT NULL"), "an unconfirmed ID is not saved")
}

// TestIdentifyPlaybackNeedsNoWriterLock152 reads while another connection holds the writer lock.
func TestIdentifyPlaybackNeedsNoWriterLock152(t *testing.T) {
	s, _, _ := migrationDB(t, currentSchemaVersion) // A file, with the locks of a real server.
	s.db.SetMaxOpenConns(2)
	seedMusic(t, s)
	execSQL(t, s, `INSERT INTO release_aliases VALUES(1,'Album','User',1)`)
	execSQL(t, s, `INSERT INTO track_aliases VALUES(1,'Song','User',1)`)
	execSQL(t, s, `INSERT INTO artist_tracks VALUES(1,1,1)`)
	require.NoError(t, s.withIngestWriter(t.Context(), func(tx *sql.Conn) error {
		_, err := tx.ExecContext(t.Context(), `INSERT INTO artists(id) VALUES(99)`)
		require.NoError(t, err)
		started := time.Now()
		id, err := s.IdentifyPlayback(t.Context(), 1, ingest.Snapshot{Artist: "Artist", Title: "Song", Release: "Album"})
		require.NoError(t, err)
		require.EqualValues(t, 1, id)
		_, err = s.GetTrack(t.Context(), db.GetTrackOpts{ID: id, AllowUnplayed: true})
		require.NoError(t, err)
		require.Less(t, time.Since(started), time.Second)
		return nil
	}))
}

// TestPlaybackScope152 checks that a notice uses the names and rules that apply to a listen of its profile
// and player: imported secondary names of any profile stay out, and a rule follows its origin.
func TestPlaybackScope152(t *testing.T) {
	s := mergeFixture(t)
	execSQL(t, s, `INSERT INTO release_aliases VALUES(1,'Imported Album','ProfileImport:2',0)`)
	execSQL(t, s, `INSERT INTO track_aliases VALUES(1,'Imported Song','ProfileImport:2',0)`)
	for _, profile := range []int32{1, 2} {
		id, err := s.IdentifyPlayback(t.Context(), profile, ingest.Snapshot{Artist: "One", Title: "One", Release: "Imported Album"})
		require.NoError(t, err)
		require.Zero(t, id, "album name, profile %d", profile)
		id, err = s.IdentifyPlayback(t.Context(), profile, ingest.Snapshot{Artist: "One", Title: "Imported Song", Release: "One"})
		require.NoError(t, err)
		require.Zero(t, id, "track name, profile %d", profile)
	}
	rule, err := s.SaveMetadataRule(t.Context(), ingest.Rule{Field: ingest.FieldTitle, Operation: ingest.RemoveSuffix, Pattern: " (Tagged)", Client: "Player A"})
	require.NoError(t, err)
	require.NoError(t, s.SetMetadataRuleActive(t.Context(), rule.ID, rule.Revision, true))
	for client, want := range map[string]int32{"Player A": 1, "Player B": 0} {
		id, err := s.IdentifyPlayback(t.Context(), 1, ingest.Snapshot{Artist: "One", Title: "One (Tagged)", Release: "One", Client: client})
		require.NoError(t, err)
		require.Equal(t, want, id, client)
	}
}

// TestConfirmArtistFences152 stores an ID only for an artist without one, never over an import or another
// artist, and adds only the names that nobody has.
func TestConfirmArtistFences152(t *testing.T) {
	s := mergeFixture(t)
	execSQL(t, s, `INSERT INTO artists(id) VALUES(3)`)
	execSQL(t, s, `INSERT INTO artist_aliases VALUES(3,'Imported','ProfileImport:1',1)`)
	first, second := uuid.New(), uuid.New()
	ok, err := s.ConfirmArtist(t.Context(), 1, first, []string{"One", "Uno", "Two", " ", "Uno"})
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM artist_aliases WHERE artist_id=1 AND alias='Uno' AND source='MusicBrainz'`))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM artist_aliases WHERE alias='Two'`), "the name belongs to another artist")
	for name, c := range map[string]struct {
		artist int32
		id     uuid.UUID
	}{"already identified": {1, second}, "ID of another artist": {2, first}, "imported": {3, second}, "gone": {99, second}} {
		ok, err := s.ConfirmArtist(t.Context(), c.artist, c.id, []string{"Extra"})
		require.NoError(t, err, name)
		require.False(t, ok, name)
	}
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM artists WHERE musicbrainz_id IS NOT NULL`))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM artist_aliases WHERE alias='Extra'`))
}

// TestConcurrentCreation152 lets two notices and the listen of one new track compete for the writer lock of a
// file, each on its own connection. One track is created and all three use it.
func TestConcurrentCreation152(t *testing.T) {
	s, _, _ := migrationDB(t, currentSchemaVersion)
	s.db.SetMaxOpenConns(4)
	seedMergeFixture(t, s)
	for round := range 10 {
		snapshot := ingest.Snapshot{Artist: fmt.Sprintf("Artist %d", round), Title: "Song", Release: "Album"}
		if round%2 == 1 {
			snapshot.Release = ""
		}
		stamp := int64(1700000000 + round*1000)
		admitOccurrenceFixture(t, s, snapshot, stamp, fmt.Sprint(round))
		before := scalar(t, s, `SELECT count(*) FROM occurrences`)
		var tracks [2]int32
		var errs [3]error
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := range tracks {
			wg.Go(func() {
				<-start
				result, err := s.ResolvePlayback(t.Context(), int32(i+1), snapshot, &mbz.MbzErrorCaller{})
				tracks[i], errs[i] = result.TrackID, err
			})
		}
		wg.Go(func() {
			<-start
			_, errs[2] = s.ResolveNextIngest(t.Context(), &mbz.MbzErrorCaller{})
		})
		close(start)
		wg.Wait()
		for _, err := range errs {
			require.NoError(t, err)
		}
		require.Equal(t, before+1, scalar(t, s, `SELECT count(*) FROM occurrences`))
		require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM artist_aliases WHERE alias=?`, snapshot.Artist))
		heard := scalar(t, s, `SELECT track_id FROM listens WHERE listened_at=?`, stamp)
		require.EqualValues(t, heard, tracks[0])
		require.EqualValues(t, heard, tracks[1])
	}
}
