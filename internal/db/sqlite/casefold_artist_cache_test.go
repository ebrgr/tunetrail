package sqlite

import (
	"database/sql"
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/stretchr/testify/require"
)

// TestArtistFoldCacheCatalogEdits warms the cache before alias changes, a merge and deletion.
func TestArtistFoldCacheCatalogEdits(t *testing.T) {
	ctx := t.Context()
	s, err := NewInMemory()
	require.NoError(t, err)
	defer s.Close(ctx)
	first, err := s.SaveArtist(ctx, db.SaveArtistOpts{Name: "Straße"})
	require.NoError(t, err)
	second, err := s.SaveArtist(ctx, db.SaveArtistOpts{Name: "STRASSE"})
	require.NoError(t, err)

	check := func(name, want string, conflicts int) {
		t.Helper()
		require.NoError(t, s.withIngestWriter(ctx, func(conn *sql.Conn) error {
			for range artistFoldWarmup + 2 {
				spelling, matches, err := foldArtist(ctx, conn, s, 1, name)
				require.NoError(t, err)
				require.Equal(t, want, spelling)
				require.Len(t, matches, conflicts)
			}
			require.NotNil(t, s.artistFoldCache.names)
			return nil
		}))
	}
	check("strasse", "", 2)
	require.NoError(t, s.MergeArtists(ctx, second.ID, first.ID, false))
	check("strasse", "Straße", 0)
	require.NoError(t, s.SaveArtistAliases(ctx, first.ID, []string{"Fictional New Name"}, "User"))
	require.NoError(t, s.SetPrimaryArtistAlias(ctx, first.ID, "Fictional New Name"))
	require.NoError(t, s.DeleteArtistAlias(ctx, first.ID, "Straße"))
	require.NoError(t, s.DeleteArtistAlias(ctx, first.ID, "STRASSE"))
	check("strasse", "", 0)
	check("FICTIONAL NEW NAME", "Fictional New Name", 0)
	require.NoError(t, s.DeleteArtist(ctx, first.ID))
	check("FICTIONAL NEW NAME", "", 0)

	_, err = s.SaveArtist(db.WithImportedCatalog(ctx, 1), db.SaveArtistOpts{Name: "Private Fictional Band"})
	require.NoError(t, err)
	check("PRIVATE FICTIONAL BAND", "Private Fictional Band", 0)
	require.NoError(t, s.withIngestWriter(ctx, func(conn *sql.Conn) error {
		got, _, err := foldArtist(ctx, conn, s, 2, "PRIVATE FICTIONAL BAND")
		require.NoError(t, err)
		require.Empty(t, got)
		require.NotNil(t, s.artistFoldCache.names)
		return nil
	}))
}

// TestArtistFoldCacheExternalWrite bypasses the change hook and verifies that the
// next transaction detects an alias added by a separate SQLite connection.
func TestArtistFoldCacheExternalWrite(t *testing.T) {
	ctx := t.Context()
	fixture, _, filename := migrationDB(t, currentSchemaVersion)
	seedMusic(t, fixture)
	dsn := sqliteURI(filename) + "?mode=rw&_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)"
	trackChanges(dsn)
	d, err := openObserved(dsn)
	require.NoError(t, err)
	s, err := newStatsStore(d, dsn)
	require.NoError(t, err)
	defer s.Close(ctx)
	require.NoError(t, s.withIngestWriter(ctx, func(conn *sql.Conn) error {
		for range artistFoldWarmup + 1 {
			got, _, err := foldArtist(ctx, conn, s, 1, "NEW SPELLING")
			require.NoError(t, err)
			require.Empty(t, got)
		}
		require.NotNil(t, s.artistFoldCache.names)
		return nil
	}))
	epoch := s.changes.artistAliases.Load()
	execSQL(t, fixture, `INSERT INTO artist_aliases VALUES (1,'New Spelling','User',0)`)
	require.Equal(t, epoch, s.changes.artistAliases.Load(), "the foreign connection bypassed the hook")
	require.NoError(t, s.withIngestWriter(ctx, func(conn *sql.Conn) error {
		got, _, err := foldArtist(ctx, conn, s, 1, "NEW SPELLING")
		require.NoError(t, err)
		require.Equal(t, "New Spelling", got)
		return nil
	}))
}
