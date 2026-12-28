package sqlite

import (
	"context"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/testfixtures"
	"github.com/stretchr/testify/require"
)

// TestSearchScale68 times the searches on a generated history of 12,000 tracks and 44,000 listens.
// Run with TUNETRAIL_TEST_SEARCH_SCALE=1 go test ./internal/db/sqlite -run '^TestSearchScale68$' -count=1 -v.
func TestSearchScale68(t *testing.T) {
	if os.Getenv("TUNETRAIL_TEST_SEARCH_SCALE") != "1" {
		t.Skip("set TUNETRAIL_TEST_SEARCH_SCALE=1 to build a 44,000-listen fixture")
	}
	s, _, _ := migrationDB(t, currentSchemaVersion)
	testfixtures.Profile(t, s, 1, "search-one", "One", 0)
	testfixtures.Profile(t, s, 2, "search-two", "Two", 0)
	// 3,000 artists and 4,000 albums of three tracks; every fifth one has a second name.
	execSQL(t, s, `CREATE TEMP TABLE words(i INTEGER PRIMARY KEY,w TEXT);
		INSERT INTO words VALUES(0,'Love'),(1,'Night'),(2,'River'),(3,'Até'),(4,'Echo'),(5,'Glass'),(6,'Winter'),(7,'Coração'),(8,'Static'),(9,'Harbor');
		WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<3000) INSERT INTO artists(id) SELECT i FROM n;
		INSERT INTO artist_aliases(artist_id,alias,source,is_primary)
			SELECT id,'The '||(SELECT w FROM words WHERE i=id%10)||' Band '||id,'fixture',1 FROM artists;
		INSERT INTO artist_aliases(artist_id,alias,source,is_primary)
			SELECT id,'Old '||(SELECT w FROM words WHERE i=id%7)||' Name '||id,'fixture',0 FROM artists WHERE id%5=0;
		WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<4000) INSERT INTO releases(id,various_artists) SELECT i,0 FROM n;
		INSERT INTO release_aliases(release_id,alias,source,is_primary)
			SELECT id,'Songs of '||(SELECT w FROM words WHERE i=id%10)||' '||id,'fixture',1 FROM releases;
		INSERT INTO release_aliases(release_id,alias,source,is_primary)
			SELECT id,'Older '||(SELECT w FROM words WHERE i=id%7)||' '||id,'fixture',0 FROM releases WHERE id%5=0;
		UPDATE artist_aliases SET alias='Love' WHERE artist_id=2990 AND is_primary=1;
		UPDATE release_aliases SET alias='Love' WHERE release_id=3990 AND is_primary=1;
		INSERT INTO artist_releases(artist_id,release_id,is_primary) SELECT 1+id%3000,id,1 FROM releases;
		WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<12000) INSERT INTO tracks(id,release_id,duration) SELECT i,1+i%4000,180 FROM n;
		INSERT INTO track_aliases(track_id,alias,source,is_primary)
			SELECT id,(SELECT w FROM words WHERE i=id%10)||' Song '||id,'fixture',1 FROM tracks;
		INSERT INTO artist_tracks(artist_id,track_id,is_primary) SELECT 1+release_id%3000,id,1 FROM tracks;
		WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<44000)
			INSERT INTO listens(profile_id,track_id,listened_at) SELECT CASE WHEN i%4=0 THEN 2 ELSE 1 END,1+(i*7)%12000,1700000000+i*200 FROM n`)
	require.Equal(t, 12000, scalar(t, s, `SELECT count(*) FROM occurrences`))
	require.Equal(t, 44000, scalar(t, s, `SELECT count(*) FROM listens`))

	for name, query := range map[string]string{"artists": artistSearch, "albums": albumSearch} {
		ctx := db.WithProfile(t.Context(), 1)
		args := append([]any{1}, catalogSearchArgs(ctx, "Love", db.SearchLimit)...)
		rows, err := s.db.QueryContext(ctx, "EXPLAIN QUERY PLAN "+scopedRead(1, query), args...)
		require.NoError(t, err)
		for rows.Next() {
			var id, parent, unused int
			var detail string
			require.NoError(t, rows.Scan(&id, &parent, &unused, &detail))
			t.Logf("%s plan: %d<-%d %s", name, id, parent, detail)
			// One history probe per matching name made the album search take hundreds of milliseconds.
			if parent == 0 {
				require.NotContains(t, detail, "CORRELATED")
			}
		}
		require.NoError(t, rows.Err())
		require.NoError(t, rows.Close())
	}

	measure := func(name string, search func(context.Context, string) (int, error)) {
		for _, profile := range []int32{0, 1} {
			ctx := db.WithProfile(t.Context(), profile)
			// Common word, one letter, accented word, one single match and no match.
			for _, q := range []string{"Love", "o", "coração", "Echo Band 2004", "zzzz"} {
				var samples []time.Duration
				var found int
				for range 21 {
					started := time.Now()
					var err error
					found, err = search(ctx, q)
					require.NoError(t, err)
					samples = append(samples, time.Since(started))
				}
				samples = samples[1:]
				slices.Sort(samples)
				t.Logf("%-10s profile=%d %-16q found=%2d median=%s max=%s", name, profile, q, found, samples[10], samples[19])
			}
		}
	}
	// The instant preview reads eight rows per keystroke; the page and the merge screens read the full limit.
	for _, limit := range []int{8, db.SearchLimit} {
		measure(fmt.Sprintf("artists/%d", limit), func(ctx context.Context, q string) (int, error) {
			r, err := s.SearchArtists(ctx, q, limit)
			return len(r), err
		})
		measure(fmt.Sprintf("albums/%d", limit), func(ctx context.Context, q string) (int, error) {
			r, err := s.SearchAlbums(ctx, q, limit)
			return len(r), err
		})
	}
	measure("tracks", func(ctx context.Context, q string) (int, error) { r, err := s.SearchTracks(ctx, q); return len(r), err })
}
