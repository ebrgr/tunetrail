package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/listenbrainz"
	"github.com/ebrgr/tunetrail/internal/testfixtures"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// commitBeforeWriteConnector lets a separate writer commit at the first Exec of
// the operation under test. Queries on the operation's transaction run normally.
type commitBeforeWriteConnector struct {
	diagnosticConnector
	commit func() error
	// locked runs right after that first Exec, while the transaction is still open.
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
	if c.commit != nil {
		commit := c.commit
		c.commit = nil
		if err := commit(); err != nil {
			return nil, err
		}
		result, err := c.diagnosticConnInterfaces.ExecContext(ctx, query, args)
		c.locked()
		return result, err
	}
	return c.diagnosticConnInterfaces.ExecContext(ctx, query, args)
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
			var writer *sql.Tx
			var committed bool
			var lockErr error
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
			// A real, unrelated write ensures the commit advances the WAL snapshot.
			_, err = writer.ExecContext(ctx, `INSERT INTO artists(id) VALUES(?)`, 100+i)
			require.NoError(t, err)

			err = c.edit(t, &Sqlite{db: pool})
			require.True(t, committed, "the test writer must commit before the first write")
			require.NoError(t, err)
			require.ErrorContains(t, lockErr, "database is locked", "the first statement must take the write lock")
			require.Equal(t, 1, scalar(t, s, c.check))
		})
	}
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM listens WHERE profile_id=1 AND event_id='delete'`))
}
