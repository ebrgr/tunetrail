package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"regexp"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/listenbrainz"
	"github.com/ebrgr/tunetrail/internal/testfixtures"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// commitBeforeWriteConnector lets a separate writer commit right before the first
// write of the operation under test. Reads on the operation's transaction run normally.
type commitBeforeWriteConnector struct {
	diagnosticConnector
	commit func() error
	// locked runs right after that first write, while the transaction is still open.
	locked func()
}

func (c commitBeforeWriteConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.diagnosticConnector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &commitBeforeWriteConn{diagnosticConnInterfaces: conn.(diagnosticConnInterfaces), commit: c.commit, locked: c.locked}, nil
}

type commitBeforeWriteConn struct {
	diagnosticConnInterfaces
	commit func() error
	locked func()
}

func (c *commitBeforeWriteConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	return firstWrite(c, func() (driver.Result, error) {
		return c.diagnosticConnInterfaces.ExecContext(ctx, query, args)
	})
}

// rowWritePattern finds writes that return rows, such as INSERT ... RETURNING.
var rowWritePattern = regexp.MustCompile(`^\s*(INSERT|UPDATE|DELETE)\b`)

func (c *commitBeforeWriteConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	read := func() (driver.Rows, error) { return c.diagnosticConnInterfaces.QueryContext(ctx, query, args) }
	if !rowWritePattern.MatchString(query) {
		return read()
	}
	return firstWrite(c, read)
}

// firstWrite commits the other writer before the first write only, then probes the lock.
func firstWrite[T any](c *commitBeforeWriteConn, write func() (T, error)) (T, error) {
	if c.commit == nil {
		return write()
	}
	commit := c.commit
	c.commit = nil
	if err := commit(); err != nil {
		var none T
		return none, err
	}
	result, err := write()
	c.locked()
	return result, err
}

// editDuringCommit runs edit while another connection commits change right before its first write.
// It returns the error of the edit and the error a third writer got right after that first write.
func editDuringCommit(t *testing.T, s *Sqlite, path string, edit func(*Sqlite) error, change string, args ...any) (err, lockErr error) {
	t.Helper()
	ctx := t.Context()
	var writer *sql.Tx
	var committed bool
	// A writer that does not wait shows whether the first statement holds the write lock.
	other, err := sql.Open("sqlite", sqliteURI(path)+"?mode=rw&_txlock=immediate&_pragma=busy_timeout(0)")
	require.NoError(t, err)
	defer other.Close()
	pool := sql.OpenDB(commitBeforeWriteConnector{
		diagnosticConnector: diagnosticConnector{
			driver: s.db.Driver(),
			dsn:    sqliteURI(path) + "?mode=rw&_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)",
		},
		commit: func() error {
			err := writer.Commit()
			committed = err == nil
			return err
		},
		locked: func() {
			var tx *sql.Tx
			if tx, lockErr = other.BeginTx(ctx, nil); lockErr == nil {
				_ = tx.Rollback()
			}
		},
	})
	defer pool.Close()
	pool.SetMaxOpenConns(1)
	require.NoError(t, pool.PingContext(ctx))
	writer, err = s.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer writer.Rollback()
	// A real write ensures the commit advances the WAL snapshot.
	_, err = writer.ExecContext(ctx, change, args...)
	require.NoError(t, err)

	err = edit(&Sqlite{db: pool})
	require.True(t, committed, "the test writer must commit before the first write")
	return err, lockErr
}

func TestCatalogAndListenEditsSurviveConcurrentCommit(t *testing.T) {
	ctx := db.WithProfile(t.Context(), 1)
	image := uuid.New()
	const at = int64(db.DatedListenStart) + 100
	cases := []struct {
		name  string
		edit  func(*testing.T, *Sqlite) error
		check string
	}{
		{"SaveArtistAliases", func(_ *testing.T, s *Sqlite) error {
			return s.SaveArtistAliases(ctx, 1, []string{"Added"}, "User")
		}, `SELECT count(*) FROM artist_aliases WHERE artist_id=1 AND alias='Added'`},
		{"SaveAlbumAliases", func(_ *testing.T, s *Sqlite) error {
			return s.SaveAlbumAliases(ctx, 1, []string{"Added"}, "User")
		}, `SELECT count(*) FROM release_aliases WHERE release_id=1 AND alias='Added'`},
		{"SaveTrackAliases", func(_ *testing.T, s *Sqlite) error {
			return s.SaveTrackAliases(ctx, 1, []string{"Added"}, "User")
		}, `SELECT count(*) FROM track_aliases WHERE track_id=1 AND alias='Added'`},
		{"UpdateArtist", func(_ *testing.T, s *Sqlite) error {
			return s.UpdateArtist(ctx, db.UpdateArtistOpts{ID: 1, Image: image, ImageSrc: "fixture"})
		}, `SELECT count(*) FROM artists WHERE id=1 AND image_source='fixture'`},
		{"UpdateAlbum", func(_ *testing.T, s *Sqlite) error {
			return s.UpdateAlbum(ctx, db.UpdateAlbumOpts{ID: 1, VariousArtistsUpdate: true, VariousArtistsValue: true})
		}, `SELECT count(*) FROM releases WHERE id=1 AND various_artists=1`},
		{"UpdateTrack", func(_ *testing.T, s *Sqlite) error {
			return s.UpdateTrack(ctx, db.UpdateTrackOpts{ID: 1, Duration: 200})
		}, `SELECT count(*) FROM tracks WHERE id=1 AND duration=200`},
		{"SetPrimaryArtistAlias", func(_ *testing.T, s *Sqlite) error {
			return s.SetPrimaryArtistAlias(ctx, 1, "Secondary")
		}, `SELECT count(*) FROM artist_aliases WHERE artist_id=1 AND alias='Secondary' AND is_primary=1`},
		{"SetPrimaryAlbumAlias", func(_ *testing.T, s *Sqlite) error {
			return s.SetPrimaryAlbumAlias(ctx, 1, "Secondary")
		}, `SELECT count(*) FROM release_aliases WHERE release_id=1 AND alias='Secondary' AND is_primary=1`},
		{"SetPrimaryTrackAlias", func(_ *testing.T, s *Sqlite) error {
			return s.SetPrimaryTrackAlias(ctx, 1, "Secondary")
		}, `SELECT count(*) FROM track_aliases WHERE track_id=1 AND alias='Secondary' AND is_primary=1`},
		{"DeleteListensByRecordingMSID", func(t *testing.T, s *Sqlite) error {
			msid := historyMSID(t, s, at)
			count, err := s.DeleteListensByRecordingMSID(ctx, msid, at, listenbrainz.DeriveRecordingMSID)
			if err == nil {
				require.Equal(t, 1, count)
			}
			return err
		}, `SELECT count(*) FROM listens WHERE profile_id=1 AND event_id='keep'`},
	}
	s, _, path := migrationDB(t, currentSchemaVersion)
	testfixtures.Profile(t, s, 1, "listener", "Fictional listener", 1)
	seedMusic(t, s)
	execSQL(t, s, `INSERT INTO artist_tracks VALUES (1,1,1)`)
	execSQL(t, s, `INSERT INTO artist_aliases VALUES (1,'Secondary','User',0)`)
	execSQL(t, s, `INSERT INTO release_aliases VALUES (1,'Album','User',1),(1,'Secondary','User',0)`)
	execSQL(t, s, `INSERT INTO track_aliases VALUES (1,'Track','User',1),(1,'Secondary','User',0)`)
	execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at,event_id) VALUES(1,1,?,'delete'),(1,1,?,'keep')`, at, at+1)

	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err, lockErr := editDuringCommit(t, s, path, func(s *Sqlite) error { return c.edit(t, s) },
				`INSERT INTO artists(id) VALUES(?)`, 100+i)
			require.NoError(t, err)
			require.ErrorContains(t, lockErr, "database is locked", "the first statement must take the write lock")
			require.Equal(t, 1, scalar(t, s, c.check))
		})
	}
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM listens WHERE profile_id=1 AND event_id='delete'`))
}

// confirmCatalog164 reviews and confirms a catalog change on the connection under test.
func confirmCatalog164(action, kind string, from, to int32) func(context.Context, *Sqlite) error {
	return func(ctx context.Context, s *Sqlite) error {
		plan, err := s.PreviewCatalogMutation(ctx, db.CatalogPlan{Action: action, Kind: kind, From: from, To: to})
		if err != nil {
			return err
		}
		return s.ApplyCatalogMutation(ctx, plan)
	}
}

// confirmDelete164 reviews and confirms the deletion of the listens of item 1 of profile 1.
func confirmDelete164(kind string) func(context.Context, *Sqlite) error {
	return func(ctx context.Context, s *Sqlite) error {
		plan, err := s.PreviewProfileDelete(ctx, 1, kind, 1)
		if err != nil {
			return err
		}
		_, err = s.ApplyProfileDelete(ctx, plan)
		return err
	}
}

// saveTrack164 saves a new track with the given recording MBID.
func saveTrack164(mbid uuid.UUID) func(context.Context, *Sqlite) error {
	return func(ctx context.Context, s *Sqlite) error {
		_, err := s.SaveTrack(ctx, db.SaveTrackOpts{Title: "New", AlbumID: 1, ArtistIDs: []int32{1}, RecordingMbzID: mbid})
		return err
	}
}

// writeLockFixture164 adds to the merge fixture two occurrences of one recording, which can be split.
func writeLockFixture164(t *testing.T) (*Sqlite, string) {
	t.Helper()
	s, _, path := migrationDB(t, currentSchemaVersion)
	seedMergeFixture(t, s)
	execSQL(t, s, `INSERT INTO recordings(id,mbid_source) VALUES(50,'legacy_declared')`)
	execSQL(t, s, `INSERT INTO occurrences(id,recording_id,presented_title) VALUES(51,50,'First'),(52,50,'Second')`)
	return s, path
}

// TestMergesReviewsAndNewTracksSurviveConcurrentCommit commits data that no review covers (#164).
// A catalog review covers the whole catalog and history, so that data is an unrelated integration.
func TestMergesReviewsAndNewTracksSurviveConcurrentCommit(t *testing.T) {
	const (
		oneArtist    = `SELECT count(*)=1 FROM artists`
		oneAlbum     = `SELECT count(*)=1 FROM releases`
		oneRecording = `SELECT count(DISTINCT recording_id)=1 FROM occurrences WHERE id IN (1,2)`
		separated    = `SELECT count(DISTINCT recording_id)=2 FROM occurrences WHERE id IN (51,52)`
		noListens    = `SELECT count(*)=0 FROM listens WHERE profile_id=1 AND track_id=1`
		newTrack     = `SELECT count(*)=1 FROM track_aliases WHERE alias='New'`
	)
	for _, c := range []struct {
		name  string
		edit  func(context.Context, *Sqlite) error
		check string
	}{
		// Without an MBID the first statement already is the insert; this case never failed.
		{"SaveTrack without MBID", saveTrack164(uuid.Nil), newTrack},
		{"SaveTrack with MBID", saveTrack164(uuid.New()), newTrack},
		{"MergeArtists", func(ctx context.Context, s *Sqlite) error { return s.MergeArtists(ctx, 1, 2, false) }, oneArtist},
		{"MergeAlbums", func(ctx context.Context, s *Sqlite) error { return s.MergeAlbums(ctx, 1, 2, false) }, oneAlbum},
		{"MergeTracks", func(ctx context.Context, s *Sqlite) error { return s.MergeTracks(ctx, 1, 2) }, oneRecording},
		{"confirmed artist merge", confirmCatalog164("merge", "artist", 1, 2), oneArtist},
		{"confirmed album merge", confirmCatalog164("merge", "album", 1, 2), oneAlbum},
		{"confirmed track merge", confirmCatalog164("merge", "track", 1, 2), oneRecording},
		{"confirmed split", confirmCatalog164("split", "track", 51, 0), separated},
		{"confirmed artist deletion", confirmDelete164("artist"), noListens},
		{"confirmed album deletion", confirmDelete164("album"), noListens},
		{"confirmed track deletion", confirmDelete164("track"), noListens},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, path := writeLockFixture164(t)
			err, lockErr := editDuringCommit(t, s, path, func(s *Sqlite) error { return c.edit(t.Context(), s) },
				`INSERT INTO integrations(id,profile_id,source_type,created_at) VALUES('unrelated',2,'listenbrainz',0)`)
			require.NoError(t, err)
			require.ErrorContains(t, lockErr, "database is locked", "the first statement must take the write lock")
			require.Equal(t, 1, scalar(t, s, c.check))
			assertForeignKeys(t, s)
		})
	}
}

// TestStaleReviewStillConflictsUnderWriteLock commits a change of the reviewed data before the
// confirmation takes the write lock: it must be refused by the comparison, not by a lock error (#164).
func TestStaleReviewStillConflictsUnderWriteLock(t *testing.T) {
	const newListen = `INSERT INTO listens(profile_id,track_id,listened_at) VALUES(1,1,200)`
	for _, c := range []struct {
		name   string
		edit   func(context.Context, *Sqlite) error
		change string
	}{
		{"artist merge", confirmCatalog164("merge", "artist", 1, 2), `UPDATE artist_aliases SET source='changed' WHERE artist_id=1`},
		{"album merge", confirmCatalog164("merge", "album", 1, 2), `UPDATE release_aliases SET source='changed' WHERE release_id=1`},
		{"track merge", confirmCatalog164("merge", "track", 1, 2), newListen},
		{"split", confirmCatalog164("split", "track", 51, 0), `UPDATE occurrences SET presented_title='Changed' WHERE id=51`},
		{"artist deletion", confirmDelete164("artist"), newListen},
		{"album deletion", confirmDelete164("album"), newListen},
		{"track deletion", confirmDelete164("track"), newListen},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, path := writeLockFixture164(t)
			err, lockErr := editDuringCommit(t, s, path, func(s *Sqlite) error { return c.edit(t.Context(), s) }, c.change)
			require.ErrorIs(t, err, db.ErrConflict)
			require.NotContains(t, err.Error(), "concurrent catalog change")
			require.ErrorContains(t, lockErr, "database is locked")
			// Nothing was merged, separated or deleted.
			require.Equal(t, 1, scalar(t, s, `SELECT (SELECT count(*) FROM artists)=2 AND (SELECT count(*) FROM releases)=2
				AND (SELECT count(DISTINCT recording_id) FROM occurrences)=3`))
			require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM listens WHERE profile_id=1 AND track_id=1 AND listened_at=100`))
		})
	}
}

// TestConfirmationsReportBusyDatabase keeps the busy timeout and cancellation: a writer that never
// finishes says nothing about the reviewed data, so neither may ask for a new review (#164).
func TestConfirmationsReportBusyDatabase(t *testing.T) {
	for name, edit := range map[string]func(context.Context, *Sqlite) error{
		"merge":    confirmCatalog164("merge", "artist", 1, 2),
		"deletion": confirmDelete164("track"),
	} {
		t.Run(name, func(t *testing.T) {
			s, path := writeLockFixture164(t)
			writer, err := s.db.BeginTx(t.Context(), nil)
			require.NoError(t, err)
			defer writer.Rollback()
			_, err = writer.ExecContext(t.Context(), `UPDATE artists SET id=id WHERE 0`)
			require.NoError(t, err)

			// The pragma is the time limit of the production connection, shortened.
			pool, err := sql.Open("sqlite", sqliteURI(path)+"?mode=rw&_pragma=foreign_keys(ON)&_pragma=busy_timeout(20)")
			require.NoError(t, err)
			defer pool.Close()
			err = edit(t.Context(), &Sqlite{db: pool})
			require.ErrorContains(t, err, "database is locked")
			require.NotErrorIs(t, err, db.ErrConflict)

			// The driver reports a cancellation during the wait as such once the busy timeout ends.
			waiting, err := sql.Open("sqlite", sqliteURI(path)+"?mode=rw&_pragma=foreign_keys(ON)&_pragma=busy_timeout(300)")
			require.NoError(t, err)
			defer waiting.Close()
			short, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
			defer cancel()
			require.ErrorIs(t, edit(short, &Sqlite{db: waiting}), context.DeadlineExceeded)

			require.NoError(t, writer.Rollback())
			require.NoError(t, edit(t.Context(), &Sqlite{db: pool}))
		})
	}
}
