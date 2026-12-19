package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/ebrgr/TuneTrail/internal/db"
	"github.com/stretchr/testify/require"
)

// countingConnector counts the statements a pool prepares. The wrapped connection exposes only
// Prepare, so every query and exec goes through it.
type countingConnector struct {
	driver   driver.Driver
	dsn      string
	prepared *atomic.Int64
}

func (c countingConnector) Driver() driver.Driver { return c.driver }
func (c countingConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.driver.Open(c.dsn)
	return countingConn{conn, c.prepared}, err
}

type countingConn struct {
	driver.Conn
	prepared *atomic.Int64
}

func (c countingConn) Prepare(query string) (driver.Stmt, error) {
	c.prepared.Add(1)
	return c.Conn.Prepare(query)
}

// ISSUE-395: the absence listing runs the same number of statements for any number of items, and
// still names the contributing sources in the order the metadata review reads them.
func TestAbsenceListingStatementsDoNotGrowWithItems(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	calls := 0
	absenceTestRegistry(t, s, absenceTestSource{id: "src", instance: "inst",
		kinds: []db.EnrichmentAbsenceKind{db.EnrichmentAbsenceTrack, db.EnrichmentAbsenceRelease, db.EnrichmentAbsenceArtist}, calls: &calls})
	execSQL(t, s, `INSERT INTO metadata_sources(source,instance) VALUES('zeta','z'),('alpha','a')`)
	add := func(i int) {
		t.Helper()
		_, track, release, artists := absenceAdmitTrack(t, s, fmt.Sprintf("Track %d", i), fmt.Sprintf("Artist %d", i), fmt.Sprintf("Album %d", i), int64(100+i))
		for _, mark := range []struct {
			kind db.EnrichmentAbsenceKind
			id   int64
		}{{db.EnrichmentAbsenceTrack, track}, {db.EnrichmentAbsenceRelease, release}, {db.EnrichmentAbsenceArtist, artists[0]}} {
			// A partial mark with a stored value puts the entity in the partial list.
			absenceInsertMark(t, s, 1, "src", "inst", mark.kind, mark.id, true)
			execSQL(t, s, `INSERT INTO descriptive_metadata(profile_id,`+absenceKindColumn[mark.kind]+`,source_id,kind,value,observed_at)
				SELECT 1,?,id,'genre','x','2026-01-01T00:00:00Z' FROM metadata_sources WHERE source='src'`, mark.id)
		}
		// Sources nobody configured, one on the track and one on its artist.
		for source, column := range map[string]string{"zeta": "occurrence_id", "alpha": "artist_id"} {
			id := map[string]int64{"occurrence_id": track, "artist_id": artists[0]}[column]
			execSQL(t, s, `INSERT INTO descriptive_metadata(profile_id,`+column+`,source_id,kind,value,observed_at)
				SELECT 1,?,id,'tag','y','2026-01-01T00:00:00Z' FROM metadata_sources WHERE source=?`, id, source)
		}
	}
	prepared := &atomic.Int64{}
	pool := s.db
	counted := sql.OpenDB(countingConnector{pool.Driver(), sqliteURI(databaseFile(t, s)) + "?mode=rw&_pragma=busy_timeout(5000)", prepared})
	defer counted.Close()
	statements := func() (int64, []db.EnrichmentAbsenceItem) {
		t.Helper()
		s.db = counted
		defer func() { s.db = pool }()
		prepared.Store(0)
		page, err := s.EnrichmentAbsences(t.Context(), 1, 1)
		require.NoError(t, err)
		return prepared.Load(), page.Partial
	}

	add(1)
	one, items := statements()
	require.Len(t, items, 3)
	for i := 2; i <= 6; i++ {
		add(i)
	}
	six, items := statements()
	require.Len(t, items, 18)
	require.Positive(t, one)
	require.Equal(t, one, six)

	for _, item := range items {
		review, err := s.MetadataReview(t.Context(), 1, db.EnrichmentAbsenceRef{Kind: item.Kind, ID: item.ID})
		require.NoError(t, err)
		want := []string{"src"}
		for _, value := range review.Values {
			if !slices.Contains(want, value.Source) {
				want = append(want, value.Source)
			}
		}
		var got []string
		for _, source := range item.Sources {
			got = append(got, source.Source)
		}
		require.Equal(t, want, got, "%s %d", item.Kind, item.ID)
	}
}
