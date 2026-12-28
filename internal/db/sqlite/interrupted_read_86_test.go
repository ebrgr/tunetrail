package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

var errInterruptedRead = errors.New("injected read interruption")

// readFault makes the query containing match fail after the given number of rows, the way a
// cancelled or broken read ends in the middle of its result.
type readFault struct {
	match string
	after int
}

type faultConnector struct {
	diagnosticConnector
	fault *readFault
}

func (c faultConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.diagnosticConnector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return faultConn{conn.(diagnosticConnInterfaces), c.fault}, nil
}

type faultConn struct {
	diagnosticConnInterfaces
	fault *readFault
}

func (c faultConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	rows, err := c.diagnosticConnInterfaces.QueryContext(ctx, query, args)
	if err != nil || c.fault.match == "" || !strings.Contains(query, c.fault.match) {
		return rows, err
	}
	return &faultRows{Rows: rows, left: c.fault.after}, nil
}

type faultRows struct {
	driver.Rows
	left int
}

func (r *faultRows) Next(dest []driver.Value) error {
	if r.left == 0 {
		return errInterruptedRead
	}
	r.left--
	return r.Rows.Next(dest)
}

// interruptReads routes the store through a second pool on the same database whose reads can be
// interrupted. The original pool stays open, which keeps an in-memory database alive.
func interruptReads(t *testing.T, s *Sqlite, dsn string) *readFault {
	t.Helper()
	fault := &readFault{}
	original := s.db
	faulty := sql.OpenDB(faultConnector{diagnosticConnector{driver: original.Driver(), dsn: dsn}, fault})
	faulty.SetMaxOpenConns(1)
	require.NoError(t, faulty.Ping())
	s.db = faulty
	t.Cleanup(func() {
		s.db = original
		require.NoError(t, faulty.Close())
	})
	return fault
}

// TestSaveAliasesInterruptedRead writes no alias when the read of the existing ones stops midway (#86).
func TestSaveAliasesInterruptedRead(t *testing.T) {
	s, err := NewInMemory()
	require.NoError(t, err)
	t.Cleanup(func() { s.Close(context.Background()) })
	ctx := context.Background()
	artist, err := s.SaveArtist(ctx, db.SaveArtistOpts{Name: "Artist", Aliases: []string{"Artist extra"}})
	require.NoError(t, err)
	album, err := s.SaveAlbum(ctx, db.SaveAlbumOpts{Title: "Album", ArtistIDs: []int32{artist.ID}, Aliases: []string{"Album extra"}})
	require.NoError(t, err)
	track, err := s.SaveTrack(ctx, db.SaveTrackOpts{Title: "Track", ArtistIDs: []int32{artist.ID}, AlbumID: album.ID})
	require.NoError(t, err)
	require.NoError(t, s.SaveTrackAliases(ctx, track.ID, []string{"Track extra"}, "User"))

	fault := interruptReads(t, s, s.dsn)
	// SaveAlbum must not report success when its extra aliases were not saved.
	*fault = readFault{match: "SELECT alias FROM release_aliases"}
	_, err = s.SaveAlbum(ctx, db.SaveAlbumOpts{Title: "Other", ArtistIDs: []int32{artist.ID}, Aliases: []string{"Other extra"}})
	require.ErrorIs(t, err, errInterruptedRead)

	for _, c := range []struct {
		table string
		save  func() error
	}{
		{"artist_aliases", func() error { return s.SaveArtistAliases(ctx, artist.ID, []string{"New alias"}, "User") }},
		{"release_aliases", func() error { return s.SaveAlbumAliases(ctx, album.ID, []string{"New alias"}, "User") }},
		{"track_aliases", func() error { return s.SaveTrackAliases(ctx, track.ID, []string{"New alias"}, "User") }},
	} {
		t.Run(c.table, func(t *testing.T) {
			// Each entity has two aliases, so one row is read before the interruption.
			*fault = readFault{match: "SELECT alias FROM " + c.table, after: 1}
			require.ErrorIs(t, c.save(), errInterruptedRead)
			*fault = readFault{}
			require.Zero(t, scalar(t, s, `SELECT count(*) FROM `+c.table+` WHERE alias='New alias'`))
		})
	}
}

// TestUserUploadedImageIDsInterruptedRead never returns a partial list as a complete one (#86).
func TestUserUploadedImageIDsInterruptedRead(t *testing.T) {
	s, err := NewInMemory()
	require.NoError(t, err)
	t.Cleanup(func() { s.Close(context.Background()) })
	ctx := context.Background()
	seedMusic(t, s)
	execSQL(t, s, `INSERT INTO artists (id) VALUES (2)`)
	execSQL(t, s, `INSERT INTO releases (id) VALUES (2)`)
	for _, table := range []string{"artists", "releases"} {
		execSQL(t, s, `UPDATE `+table+` SET image=?, image_source='User Upload' WHERE id=1`, uuid.NewString())
		execSQL(t, s, `UPDATE `+table+` SET image=?, image_source='User Upload' WHERE id=2`, uuid.NewString())
	}
	ids, err := s.GetUserUploadedImageIDs(ctx)
	require.NoError(t, err)
	require.Len(t, ids, 4)

	fault := interruptReads(t, s, s.dsn)
	for _, table := range []string{"artists", "releases"} {
		t.Run(table+" interrupted", func(t *testing.T) {
			*fault = readFault{match: "SELECT image FROM " + table, after: 1}
			ids, err := s.GetUserUploadedImageIDs(ctx)
			require.ErrorIs(t, err, errInterruptedRead)
			require.Empty(t, ids)
		})
	}
}

// TestUserUploadedImageIDsClosesRows releases the only connection when a stored ID is unreadable (#86).
func TestUserUploadedImageIDsClosesRows(t *testing.T) {
	for _, table := range []string{"artists", "releases"} {
		t.Run(table, func(t *testing.T) {
			s, err := NewInMemory()
			require.NoError(t, err)
			t.Cleanup(func() { s.Close(context.Background()) })
			seedMusic(t, s)
			execSQL(t, s, `UPDATE `+table+` SET image='not-an-image-id', image_source='User Upload' WHERE id=1`)
			_, err = s.GetUserUploadedImageIDs(context.Background())
			require.ErrorContains(t, err, "uuid.Parse")
			require.Zero(t, s.db.Stats().InUse, "the failed read kept its rows open")
		})
	}
}

// TestSeparateUnprovenSiblingsInterruptedRead moves no sibling from a list cut short (#86).
func TestSeparateUnprovenSiblingsInterruptedRead(t *testing.T) {
	ctx := context.Background()
	s, _, filename := migrationDB(t, currentSchemaVersion)
	seedIdentityHistory(t, s)
	require.NoError(t, s.SetIngestReview(ctx, 1, false))
	songA := standaloneOccurrence(t, s, "Song A", fixtureRecording, 500, "a")
	songB := standaloneOccurrence(t, s, "Song B", fixtureRecording, 501, "b")
	songC := standaloneOccurrence(t, s, "Song C", fixtureRecording, 502, "c")
	shared := recordingOf(t, s, songA)
	require.Equal(t, shared, recordingOf(t, s, songB))
	require.Equal(t, shared, recordingOf(t, s, songC))
	recordings := scalar(t, s, `SELECT count(*) FROM recordings`)

	fault := interruptReads(t, s, filename+"?_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)")
	*fault = readFault{match: "SELECT o.id FROM occurrences o JOIN recordings r", after: 1}
	err := s.withIngestWriter(ctx, func(w *sql.Conn) error {
		return separateUnprovenSiblings(ctx, w, int64(shared), songA, fixtureRecording, "Song A", []byte(`[]`))
	})
	require.ErrorIs(t, err, errInterruptedRead)
	*fault = readFault{}
	require.Equal(t, shared, recordingOf(t, s, songB))
	require.Equal(t, shared, recordingOf(t, s, songC))
	require.Equal(t, recordings, scalar(t, s, `SELECT count(*) FROM recordings`))
}

// TestRequeueOccurrenceLookupsInterruptedRead requeues no profile from a list cut short (#86).
func TestRequeueOccurrenceLookupsInterruptedRead(t *testing.T) {
	ctx := context.Background()
	s, _, filename := migrationDB(t, currentSchemaVersion)
	seedIdentityHistory(t, s)
	require.NoError(t, s.SetIngestReview(ctx, 1, false))
	song := standaloneOccurrence(t, s, "Song A", fixtureRecording, 500, "a")
	// A second profile heard the same occurrence, so the list has two rows.
	execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at,user_id,client) VALUES (2,?,500,2,'client-c')`, song)

	fault := interruptReads(t, s, filename+"?_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)")
	*fault = readFault{match: "SELECT DISTINCT profile_id FROM listens", after: 1}
	err := s.withIngestWriter(ctx, func(w *sql.Conn) error {
		return s.requeueOccurrenceLookups(ctx, w, song)
	})
	require.ErrorIs(t, err, errInterruptedRead)
	require.Empty(t, s.reconsultEntities, "a profile was requeued from a partial list")
}
