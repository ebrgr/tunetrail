package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/stretchr/testify/require"
)

// generate63 writes a varied history of two profiles: few titles, album and artist names in several
// letter cases, so that many occurrences agree on everything but the credits; missing names and
// identifiers; standalone occurrences; repeated and unknown credits; and genres of three scopes.
func generate63(t *testing.T, seed uint64) *Sqlite {
	t.Helper()
	s := mergeFixture(t)
	rng := rand.New(rand.NewPCG(seed, 63))
	tx, err := s.db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	exec := func(query string, args ...any) {
		t.Helper()
		_, err := tx.Exec(query, args...)
		require.NoError(t, err)
	}
	pick := func(values ...string) string { return values[rng.IntN(len(values))] }
	exec(`DELETE FROM listens`)
	exec(`DELETE FROM artist_tracks`)
	for id := 3; id <= 14; id++ {
		exec(`INSERT INTO artists(id) VALUES(?)`, id)
		exec(`INSERT INTO artist_aliases VALUES(?,?,'User',1)`, id, pick("Band", "band", "BAND", fmt.Sprintf("Artist %d", id)))
	}
	exec(`INSERT INTO artists(id) VALUES(15)`) // no name
	exec(`UPDATE artists SET musicbrainz_id='artist-'||id WHERE id%3=0`)
	for id := 3; id <= 24; id++ {
		exec(`INSERT INTO releases(id) VALUES(?)`, id)
		if name := pick("Album", "album", "Other", "", "none"); name != "none" {
			exec(`INSERT INTO release_aliases VALUES(?,?,'User',1)`, id, name)
		}
	}
	exec(`UPDATE releases SET musicbrainz_id='release-'||id WHERE id%4=0`)
	for id := 3; id <= 200; id++ {
		exec(`INSERT INTO tracks(id,release_id) VALUES(?,?)`, id, 1+rng.IntN(24))
		if rng.IntN(20) > 0 {
			exec(`INSERT INTO track_aliases VALUES(?,?,'User',1)`, id, pick("Song", "song", "Intro", "Outro"))
		}
		if rng.IntN(12) == 0 {
			exec(`INSERT INTO track_aliases VALUES(?,'Second title','User',1)`, id)
		}
		if rng.IntN(5) == 0 { // the same recording on another release
			exec(`UPDATE occurrences SET recording_id=(SELECT recording_id FROM occurrences WHERE id=?) WHERE id=?`, 1+rng.IntN(id-1), id)
		}
	}
	for id := 201; id <= 230; id++ {
		exec(`INSERT INTO recordings(id) VALUES(?)`, id+1000)
		exec(`INSERT INTO occurrences(id,recording_id,presented_title) VALUES(?,?,?)`, id, id+1000, pick("Song", "Standalone"))
	}
	exec(`UPDATE recordings SET musicbrainz_id='recording-'||id WHERE id%5=0`)
	for id := 1; id <= 230; id++ {
		if id <= 200 {
			for range rng.IntN(3) {
				exec(`INSERT OR IGNORE INTO artist_tracks VALUES(?,?,?)`, 1+rng.IntN(15), id, rng.IntN(2))
			}
		}
		for position := range max(0, rng.IntN(5)-2) {
			var artist any
			if rng.IntN(2) == 0 {
				artist = 1 + rng.IntN(15)
			}
			exec(`INSERT INTO occurrence_credits(occurrence_id,position,name,artist_id) VALUES(?,?,?,?)`, id, position, pick("Guest", "guest", "Band"), artist)
		}
	}
	for range 900 {
		at := db.DatedListenStart + int64(rng.IntN(500))*86400 + int64(rng.IntN(4))*3600 + int64(rng.IntN(60))
		if rng.IntN(10) == 0 {
			at = int64(rng.IntN(1000)) // undated
		}
		exec(`INSERT INTO listens(profile_id,track_id,listened_at) VALUES(?,?,?)`, 1+rng.IntN(2), 1+rng.IntN(230), at)
	}
	exec(`INSERT INTO metadata_sources(id,source,instance) VALUES(901,'manual','m'),(902,'lastfm','l'),(903,'musicbrainz','m')`)
	// Metadata needs a listen of its profile, so its subject comes from one.
	for range 500 {
		source, value := 901+min(2, rng.IntN(8)), fmt.Sprintf("genre %d", rng.IntN(16))
		if rng.IntN(4) == 0 {
			value = pick("Rock", "rock", " ROCK ")
		}
		kind := pick("genre", "genre", "genre", "tag")
		subject := []string{"occurrence_id", "release_id", "artist_id"}[rng.IntN(3)]
		column := map[string]string{"occurrence_id": "o.id", "release_id": "o.release_id", "artist_id": "a.artist_id"}[subject]
		exec(`INSERT OR IGNORE INTO descriptive_metadata(profile_id,`+subject+`,source_id,kind,value,observed_at)
			SELECT profile_id,subject,?,?,?,'2026-01-01T00:00:00Z' FROM (SELECT l.profile_id,`+column+` AS subject FROM listens l JOIN occurrences o ON o.id=l.track_id
			LEFT JOIN `+occurrenceArtistRelations+` a ON a.track_id=o.id ORDER BY l.export_sequence LIMIT 1 OFFSET ?) WHERE subject IS NOT NULL`,
			source, kind, value, rng.IntN(900))
	}
	require.NoError(t, tx.Commit())
	return s
}

// TestListenBrainzParity63 compares every entity, page and period with the statements they replaced.
func TestListenBrainzParity63(t *testing.T) {
	day := func(n int64) time.Time { return time.Unix(db.DatedListenStart+n*86400, 0) }
	periods := map[string]db.Timeframe{
		"all time": {From: time.Unix(db.DatedListenStart, 0), To: day(5000)},
		"undated":  {From: time.Unix(0, 0), To: day(100)},
		"long":     {From: day(50), To: day(400)},
		"short":    {From: day(200), To: day(207)},
		"empty":    {From: day(6000), To: day(6001)},
	}
	seen := map[string]int{}
	for seed := range uint64(3) {
		s := generate63(t, seed)
		// What the data must contain for the comparison to mean anything.
		for name, query := range map[string]string{
			"credit without artist":         `SELECT count(*) FROM occurrence_credits WHERE artist_id IS NULL`,
			"artist credited both ways":     `SELECT count(*) FROM occurrence_credits c JOIN artist_tracks a ON a.artist_id=c.artist_id AND a.track_id=c.occurrence_id`,
			"standalone occurrence heard":   `SELECT count(*) FROM listens WHERE track_id>200`,
			"undated listen":                fmt.Sprintf(`SELECT count(*) FROM listens WHERE listened_at<%d`, db.DatedListenStart),
			"heard release without name":    `SELECT count(*) FROM listens l JOIN occurrences o ON o.id=l.track_id JOIN releases r ON r.id=o.release_id WHERE NOT EXISTS (SELECT 1 FROM release_aliases WHERE release_id=r.id)`,
			"heard release with empty name": `SELECT count(*) FROM listens l JOIN occurrences o ON o.id=l.track_id JOIN release_aliases r ON r.release_id=o.release_id WHERE r.alias=''`,
			"heard track with two titles":   `SELECT count(*) FROM listens l JOIN track_aliases a ON a.track_id=l.track_id WHERE a.alias='Second title'`,
			"manual genre of an artist":     `SELECT count(*) FROM descriptive_metadata WHERE source_id=901 AND kind='genre' AND artist_id IS NOT NULL`,
			"other genre of an occurrence":  `SELECT count(*) FROM descriptive_metadata WHERE source_id<>901 AND kind='genre' AND occurrence_id IS NOT NULL`,
			"genre of a release":            `SELECT count(*) FROM descriptive_metadata WHERE kind='genre' AND release_id IS NOT NULL`,
			"value that is not a genre":     `SELECT count(*) FROM descriptive_metadata WHERE kind='tag'`,
			"same genre from two sources":   `SELECT count(*) FROM descriptive_metadata a JOIN descriptive_metadata b USING(profile_id,occurrence_id,kind) WHERE a.source_id=902 AND b.source_id=903 AND lower(trim(a.value))=lower(trim(b.value))`,
		} {
			seen[name] += scalar(t, s, query)
		}
		for profile := int32(1); profile <= 3; profile++ { // the third one has no listens
			ctx := db.WithProfile(t.Context(), profile)
			for period, tf := range periods {
				tf.Resolved = true
				label := fmt.Sprintf("seed %d profile %d %s", seed, profile, period)
				want, err := s.previousGenreActivity63(ctx, tf)
				require.NoError(t, err, label)
				got, err := s.ListenBrainzGenreActivity(ctx, tf)
				require.NoError(t, err, label)
				require.Equal(t, want.Items, got.Items, "genre %s", label)
				require.Equal(t, want.Total, got.Total, "genre %s", label)
				if want.Total > int64(len(want.Items)) {
					seen["genres beyond the first ten of an hour"]++
				}
				if want.Total == 0 {
					seen["no genre "+period]++
				}
				for _, entity := range []string{"artists", "recordings", "releases", "activity_day", "activity_month", "activity_year"} {
					all, err := s.previousStatistics63(ctx, entity, tf, 1000, 0)
					require.NoError(t, err, label)
					total := all.Total
					for _, page := range []struct {
						count  int
						offset int64
					}{{1000, 0}, {7, 0}, {7, 7}, {7, max(0, total-1)}, {7, total}, {25, math.MaxInt64}, {0, 0}} {
						label := fmt.Sprintf("%s %s count %d offset %d", entity, label, page.count, page.offset)
						want, err := s.previousStatistics63(ctx, entity, tf, page.count, page.offset)
						require.NoError(t, err, label)
						got, err := s.ListenBrainzStatistics(ctx, entity, tf, page.count, page.offset)
						require.NoError(t, err, label)
						require.Equal(t, want.Items, got.Items, label)
						require.Equal(t, want.Total, got.Total, label)
						if total > 0 && len(want.Items) == 0 {
							seen["total of an empty page"]++
						}
					}
					if total > 0 {
						seen[fmt.Sprintf("%s profile %d", period, profile)]++
					}
				}
				recordings, err := s.previousStatistics63(ctx, "recordings", tf, 1000, 0)
				require.NoError(t, err, label)
				credits := map[string]string{}
				for i, item := range recordings.Items {
					tuple := strings.ToLower(fmt.Sprint(item["track_name"], "|", item["recording_mbid"], "|", item["release_name"], "|", item["release_mbid"]))
					artists := strings.ToLower(fmt.Sprint(item["artist_name"], item["artist_mbids"]))
					if other, ok := credits[tuple]; ok && other != artists {
						seen["recordings split only by credits"]++
					}
					credits[tuple] = artists
					if i > 0 && item["listen_count"] == recordings.Items[i-1]["listen_count"] {
						seen["tied recordings"]++
					}
				}
			}
		}
		// Artists of the same occurrences share the count and the first occurrence.
		seen["artists tied on count and occurrence"] += scalar(t, s, `SELECT count(*) FROM (SELECT 1 FROM
			(SELECT rel.artist_id,min(l.track_id) AS id,count(*) AS n FROM listens l JOIN `+occurrenceArtistRelations+` rel ON rel.track_id=l.track_id
			 WHERE l.profile_id=1 AND l.listened_at BETWEEN `+fmt.Sprint(day(200).Unix())+` AND `+fmt.Sprint(day(207).Unix())+` GROUP BY rel.artist_id) GROUP BY id,n HAVING count(*)>1)`)
	}
	for _, name := range []string{"credit without artist", "artist credited both ways", "standalone occurrence heard", "undated listen",
		"heard release without name", "heard release with empty name", "heard track with two titles", "manual genre of an artist",
		"other genre of an occurrence", "genre of a release", "value that is not a genre", "same genre from two sources",
		"genres beyond the first ten of an hour", "no genre empty", "total of an empty page", "recordings split only by credits",
		"tied recordings", "artists tied on count and occurrence", "all time profile 1", "all time profile 2", "undated profile 1",
		"long profile 2", "short profile 1", "short profile 2"} {
		require.NotZero(t, seen[name], "the generated data never had: %s", name)
	}
	require.Zero(t, seen["all time profile 3"])
	require.Zero(t, seen["empty profile 1"])
}

// recordingConn63 keeps the text of every statement of a pool. It exposes Prepare and not the
// direct query methods, so nothing goes around it.
type recordingConn63 struct {
	driver.Conn
	sent *[]string
}

func (c recordingConn63) Prepare(query string) (driver.Stmt, error) {
	*c.sent = append(*c.sent, query)
	return c.Conn.Prepare(query)
}

// BeginTx lets the previous reads, which opened a read-only transaction, run as the counterexample.
func (c recordingConn63) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	return c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
}

type recordingConnector63 struct {
	driver driver.Driver
	dsn    string
	sent   *[]string
}

func (c recordingConnector63) Driver() driver.Driver { return c.driver }
func (c recordingConnector63) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.driver.Open(c.dsn)
	return recordingConn63{conn, c.sent}, err
}

// TestListenBrainzAggregatesOnce63 reads the statements a request really sends: there is one, it
// reaches the listens once and it evaluates the aggregate once, for the total and for the page.
func TestListenBrainzAggregatesOnce63(t *testing.T) {
	s := generate63(t, 1)
	var sent []string
	recorded := sql.OpenDB(recordingConnector63{s.db.Driver(), s.dsn, &sent})
	defer recorded.Close()
	watched := &Sqlite{db: recorded}
	ctx := db.WithProfile(t.Context(), 1)
	tf := db.Timeframe{From: time.Unix(db.DatedListenStart, 0), To: time.Unix(1<<40, 0), Resolved: true}
	// count returns the plan steps of one statement that contain text.
	count := func(statement, text string) int {
		t.Helper()
		args := make([]any, strings.Count(statement, "?"))
		for i := range args {
			args[i] = 1
		}
		rows, err := s.db.Query("EXPLAIN QUERY PLAN "+statement, args...)
		require.NoError(t, err)
		defer rows.Close()
		found := 0
		for rows.Next() {
			var id, parent, unused int
			var detail string
			require.NoError(t, rows.Scan(&id, &parent, &unused, &detail))
			if strings.Contains(detail, text) {
				found++
			}
		}
		require.NoError(t, rows.Err())
		return found
	}
	for _, entity := range []string{"artists", "recordings", "releases", "activity_year", "genre"} {
		aggregate := "Entities"
		read := func(offset int64) (*db.ListenBrainzStatistics, error) {
			return watched.ListenBrainzStatistics(ctx, entity, tf, 25, offset)
		}
		previous := func() (*db.ListenBrainzStatistics, error) {
			return watched.previousStatistics63(ctx, entity, tf, 25, 0)
		}
		if entity == "genre" {
			aggregate = "genre_hours"
			read = func(int64) (*db.ListenBrainzStatistics, error) { return watched.ListenBrainzGenreActivity(ctx, tf) }
			previous = func() (*db.ListenBrainzStatistics, error) { return watched.previousGenreActivity63(ctx, tf) }
		}
		for _, offset := range []int64{0, 100000} { // the total of an empty page needs no second read
			sent = nil
			snapshot, err := read(offset)
			require.NoError(t, err)
			require.NotZero(t, snapshot.Total, entity)
			require.Len(t, sent, 1, entity)
			require.Equal(t, 1, count(sent[0], "SEARCH listens"), entity)
			require.Equal(t, 1, count(sent[0], "MATERIALIZE "+aggregate)+count(sent[0], "CO-ROUTINE "+aggregate), entity)
		}
		// The check must be able to fail: the previous read sends the aggregate twice.
		sent = nil
		_, err := previous()
		require.NoError(t, err)
		require.Len(t, sent, 2, entity)
	}
}
