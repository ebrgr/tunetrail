package sqlite

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/stretchr/testify/require"
)

// previousArtistAlbumCounts60 is artistAlbumCountsCTE as it was before #60, kept as the reference.
const previousArtistAlbumCounts60 = `AlbumCounts AS (
	SELECT t.release_id, COUNT(*) AS listen_count
	FROM listens l
	JOIN occurrences t ON l.track_id = t.id
	JOIN ` + albumArtistRelations + ` ar ON t.release_id = ar.release_id
	WHERE ar.artist_id = ? AND l.listened_at BETWEEN ? AND ?
	GROUP BY t.release_id
)`

// The two readers of the counts, frozen with the reference: the ranking page and the positions.
const (
	rankingPage60 = `, RankedAlbums AS (
		SELECT release_id, listen_count, RANK() OVER (ORDER BY listen_count DESC) AS rank, COUNT(*) OVER () AS total_count
		FROM AlbumCounts ORDER BY listen_count DESC, release_id LIMIT ? OFFSET ?)
		SELECT r.release_id, r.listen_count, r.rank, r.total_count
		FROM RankedAlbums r JOIN releases_with_title rwt ON rwt.id = r.release_id ORDER BY r.rank, r.release_id`
	positions60 = `, Ranked AS MATERIALIZED (SELECT release_id AS id, RANK() OVER (ORDER BY listen_count DESC) AS rank FROM AlbumCounts)
		SELECT 0, COUNT(*) FROM Ranked UNION ALL SELECT id, rank FROM Ranked WHERE id IN (?,?,?)`
)

type albumRow60 struct{ id, count, rank, total int64 }

// generate60 writes a varied history: albums credited directly, only through a track or both ways,
// primary and not; tracks shared by artists; standalone occurrences, which have no album; and few
// distinct counts, so that ties cross the pages. Artist 11 is heard by profile 2 only and 12 by nobody.
func generate60(t *testing.T, seed uint64) *Sqlite {
	t.Helper()
	s := mergeFixture(t)
	rng := rand.New(rand.NewPCG(seed, 60))
	tx, err := s.db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	exec := func(query string, args ...any) {
		t.Helper()
		_, err := tx.Exec(query, args...)
		require.NoError(t, err)
	}
	exec(`DELETE FROM listens`)
	exec(`DELETE FROM artist_tracks`)
	for id := 3; id <= 12; id++ {
		exec(`INSERT INTO artists(id) VALUES(?)`, id)
	}
	for id := 3; id <= 60; id++ {
		exec(`INSERT INTO releases(id) VALUES(?)`, id)
		exec(`INSERT INTO release_aliases VALUES(?,?,'User',1)`, id, fmt.Sprintf("Album %d", id))
	}
	for id := 3; id <= 200; id++ {
		exec(`INSERT INTO tracks(id,release_id) VALUES(?,?)`, id, 1+rng.IntN(60))
	}
	for id := 201; id <= 240; id++ {
		exec(`INSERT INTO recordings(id) VALUES(?)`, id+1000)
		exec(`INSERT INTO occurrences(id,recording_id,presented_title) VALUES(?,?,'Standalone')`, id, id+1000)
	}
	// The first artists have the largest catalogs.
	for artist := 1; artist <= 10; artist++ {
		for range 130 / artist {
			exec(`INSERT OR IGNORE INTO artist_tracks VALUES(?,?,?)`, artist, 1+rng.IntN(200), rng.IntN(2))
		}
		for range 40 / artist {
			exec(`INSERT OR IGNORE INTO artist_releases VALUES(?,?,?)`, artist, 1+rng.IntN(60), rng.IntN(2))
		}
	}
	for artist := 11; artist <= 12; artist++ {
		exec(`INSERT INTO releases(id) VALUES(?)`, 50+artist)
		exec(`INSERT INTO release_aliases VALUES(?,'Own','User',1)`, 50+artist)
		exec(`INSERT INTO tracks(id,release_id) VALUES(?,?)`, 290+artist, 50+artist)
		exec(`INSERT INTO artist_tracks VALUES(?,?,1)`, artist, 290+artist)
		exec(`INSERT INTO artist_releases VALUES(?,?,1)`, artist, 50+artist)
	}
	exec(`INSERT INTO listens(profile_id,track_id,listened_at) VALUES(2,301,?)`, db.DatedListenStart+500)
	for range 800 {
		at := db.DatedListenStart + int64(rng.IntN(1000))
		if rng.IntN(10) == 0 {
			at = int64(rng.IntN(1000)) // undated
		}
		exec(`INSERT INTO listens(profile_id,track_id,listened_at) VALUES(?,?,?)`, 1+rng.IntN(2), 1+rng.IntN(240), at)
	}
	require.NoError(t, tx.Commit())
	return s
}

// TestArtistAlbumsParity60 compares the album ranking and the positions of an artist with the
// statement they replaced, over generated histories.
func TestArtistAlbumsParity60(t *testing.T) {
	ctx := context.Background()
	at := func(offset int64) time.Time { return time.Unix(db.DatedListenStart+offset, 0) }
	periods := map[string]db.Timeframe{
		"all time": {Period: db.PeriodAllTime},
		"undated":  {From: time.Unix(1, 0), To: at(400)}, // a period drops the undated listens
		"long":     {From: at(100), To: at(900)},
		"short":    {From: at(500), To: at(520)},
		"instant":  {From: at(500), To: at(500)},
		"empty":    {From: at(5000), To: at(6000)},
	}
	const limit = 7
	// What the generated data must have contained for the comparison to mean anything.
	seen := map[string]int{}
	for seed := range uint64(2) {
		s := generate60(t, seed)
		seen["credited both ways"] += scalar(t, s, `SELECT COUNT(*) FROM artist_releases r WHERE EXISTS
			(SELECT 1 FROM artist_tracks a JOIN tracks t ON t.id=a.track_id WHERE a.artist_id=r.artist_id AND t.release_id=r.release_id)`)
		seen["credited by several tracks only"] += scalar(t, s, `SELECT COUNT(*) FROM (SELECT 1 FROM artist_tracks a JOIN tracks t ON t.id=a.track_id
			WHERE NOT EXISTS (SELECT 1 FROM artist_releases r WHERE r.artist_id=a.artist_id AND r.release_id=t.release_id)
			GROUP BY a.artist_id,t.release_id HAVING COUNT(*)>1)`)
		for profile := range int32(3) { // 0 reads without a profile, as the internal jobs do
			scope := ctx
			if profile > 0 {
				scope = db.WithProfile(ctx, profile)
			}
			for artist := 1; artist <= 12; artist++ {
				for name, period := range periods {
					label := fmt.Sprintf("seed %d profile %d artist %d %s", seed, profile, artist, name)
					from, to := db.StatisticsTimeRange(period)
					rows, err := s.queryContext(scope, "WITH "+previousArtistAlbumCounts60+rankingPage60, artist, from.Unix(), to.Unix(), 1000, 0)
					require.NoError(t, err, label)
					all := []albumRow60{}
					for rows.Next() {
						var row albumRow60
						require.NoError(t, rows.Scan(&row.id, &row.count, &row.rank, &row.total))
						all = append(all, row)
					}
					require.NoError(t, rows.Err())
					require.NoError(t, rows.Close())
					opts := db.GetItemsOpts{ArtistID: artist, Limit: limit, Timeframe: period}
					// One page more than there is, to cover a page past the end.
					for opts.Page = 1; opts.Page <= len(all)/limit+2; opts.Page++ {
						want := all[min((opts.Page-1)*limit, len(all)):min(opts.Page*limit, len(all))]
						page, err := s.GetTopAlbumsPaginated(scope, opts)
						require.NoError(t, err, label)
						got := []albumRow60{}
						for _, item := range page.Items {
							got = append(got, albumRow60{int64(item.Item.ID), item.Item.ListenCount, item.Rank, page.TotalCount})
						}
						require.Equal(t, want, got, "%s page %d", label, opts.Page)
						require.Equal(t, len(want) > 0 && (opts.Page-1)*limit+len(want) < len(all), page.HasNextPage, "%s page %d", label, opts.Page)
						if opts.Page > 1 && len(want) > 0 {
							seen["second page"]++
							if want[0].rank == all[(opts.Page-1)*limit-1].rank {
								seen["tie across pages"]++
							}
						}
					}
					// Every album is asked for, so those the reference does not rank must be missing too.
					ids, ranks := make([]int32, 62), map[int32]int64{}
					for i := range ids {
						ids[i] = int32(i + 1)
					}
					for _, row := range all {
						ranks[int32(row.id)] = row.rank
					}
					positions, err := s.RankPositions(scope, db.RankAlbums, opts, ids)
					require.NoError(t, err, label)
					require.Equal(t, db.RankPositions{Ranks: ranks, Listened: len(all) > 0}, positions, label)
					if len(all) > 0 {
						seen["ranked "+name]++
						seen[fmt.Sprintf("artist %d profile %d", artist, profile)]++
					}
				}
			}
		}
	}
	for _, name := range []string{"credited both ways", "credited by several tracks only", "second page", "tie across pages", "ranked all time",
		"ranked undated", "ranked long", "ranked short", "ranked instant", "artist 1 profile 1", "artist 1 profile 2", "artist 11 profile 2"} {
		require.NotZero(t, seen[name], "the generated data never had: %s", name)
	}
	for _, name := range []string{"ranked empty", "artist 11 profile 1", "artist 12 profile 0", "artist 12 profile 1", "artist 12 profile 2"} {
		require.Zero(t, seen[name], name)
	}
}

// TestArtistAlbumsPlan60 keeps the counts starting from the albums of the artist and reaching the
// listens by track. Walking the listens of the profile costs listens times albums.
func TestArtistAlbumsPlan60(t *testing.T) {
	s := generate60(t, 1)
	plan := func(ctx context.Context, counts, reader string, args ...any) []string {
		t.Helper()
		rows, err := s.db.Query("EXPLAIN QUERY PLAN "+scopedRead(db.ProfileID(ctx), "WITH "+counts+reader), append([]any{db.ProfileID(ctx), 1, 0, 1 << 40}, args...)...)
		require.NoError(t, err)
		defer rows.Close()
		var steps []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			require.NoError(t, rows.Scan(&id, &parent, &unused, &detail))
			steps = append(steps, detail)
		}
		require.NoError(t, rows.Err())
		return steps
	}
	index := func(steps []string, text string) int {
		return slices.IndexFunc(steps, func(step string) bool { return strings.Contains(step, text) })
	}
	for profile, listens := range map[int32]string{
		0: "SEARCH l USING COVERING INDEX idx_listens_track_id_listened_at (track_id=?)",
		1: "SEARCH main.listens USING INDEX idx_listens_profile_track (profile_id=? AND track_id=?)",
	} {
		ctx := context.Background()
		if profile > 0 {
			ctx = db.WithProfile(ctx, profile)
		}
		for name, steps := range map[string][]string{
			"ranking":   plan(ctx, artistAlbumCountsCTE, rankingPage60, 100, 0),
			"positions": plan(ctx, artistAlbumCountsCTE, positions60, 1, 2, 3),
		} {
			text := name + ":\n" + strings.Join(steps, "\n")
			albums, tracks, heard := index(steps, "SCAN ar"), index(steps, "SEARCH t USING COVERING INDEX idx_occurrences_release (release_id=?)"), index(steps, listens)
			require.True(t, albums >= 0 && albums < tracks && tracks < heard, text)
			require.NotContains(t, text, "listened_at>", "the date range must not choose the index\n"+text)
		}
	}
	// The check above must be able to fail: the previous statement does walk the listens by date.
	require.Contains(t, strings.Join(plan(db.WithProfile(context.Background(), 1), previousArtistAlbumCounts60, rankingPage60, 100, 0), "\n"), "listened_at>?")
}
