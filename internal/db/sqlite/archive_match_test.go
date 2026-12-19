package sqlite

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/ebrgr/tunetrail/internal/testfixtures"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// The fixtures of ISSUE-252 use mergeFixture as the destination: profiles 1 and 2 each heard
// "One" by One on album One and "Two" by Two on album Two, both at instant 100. The file items
// below come from another origin, with their own event and catalog numbering.

const originNamespace = "origin"

var originArtists = map[string]int32{"One": 901, "Two": 902, "Three": 903, "Guest": 904}

func originCredit(name string, primary bool) models.ArtistWithFullAliases {
	id, ok := originArtists[name]
	if !ok {
		id = 950 + int32(len(name))
	}
	return models.ArtistWithFullAliases{ID: id, Name: name, IsPrimary: primary,
		Aliases: []models.Alias{{Alias: name, Source: "User", Primary: true}}}
}

// originItem describes source occurrence `track`, on source album `album` unless it is zero.
func originItem(event string, at int64, track int32, title string, album int32, albumTitle string, artists ...string) *db.ExportItem {
	client := "file"
	item := &db.ExportItem{EventID: event, EventNamespace: originNamespace, CatalogNamespace: originNamespace,
		TrackID: 700 + track, RecordingID: int64(800 + track), Origin: "listenbrainz_api", Provenance: []byte("[]"),
		ListenedAt: time.Unix(at, 0), Client: &client, TrackAliases: []models.Alias{{Alias: title, Source: "User", Primary: true}}}
	for i, name := range artists {
		item.Artists = append(item.Artists, originCredit(name, i == 0))
	}
	if album != 0 {
		item.ReleaseID = 600 + album
		item.ReleaseAliases = []models.Alias{{Alias: albumTitle, Source: "User", Primary: true}}
		item.ReleaseArtists = append(item.ReleaseArtists, item.Artists[0])
	}
	return item
}

func one(event string, at int64) *db.ExportItem {
	return originItem(event, at, 1, "One", 1, "One", "One")
}

func restore(t *testing.T, s *Sqlite, ctx context.Context, profile int32, items ...*db.ExportItem) int {
	t.Helper()
	count, err := s.RestoreArchive(ctx, profile, items)
	require.NoError(t, err)
	assertForeignKeys(t, s)
	return count
}

// catalogSize counts occurrences, albums and artists.
func catalogSize(t *testing.T, s *Sqlite) [3]int {
	t.Helper()
	return [3]int{scalar(t, s, `SELECT count(*) FROM occurrences`), scalar(t, s, `SELECT count(*) FROM releases`),
		scalar(t, s, `SELECT count(*) FROM artists`)}
}

func occurrenceAt(t *testing.T, s *Sqlite, profile int32, at int64) int {
	t.Helper()
	return scalar(t, s, `SELECT track_id FROM listens WHERE profile_id=? AND listened_at=?`, profile, at)
}

// TestArchiveOverlapRecognizesAndReusesCatalog covers the recognized listen, the same track at
// another instant and the repeated import.
func TestArchiveOverlapRecognizesAndReusesCatalog(t *testing.T) {
	s := mergeFixture(t)
	ctx := t.Context()
	before := catalogSize(t, s)
	original := scalarStr(t, s, `SELECT event_id||'|'||client||'|'||origin FROM listens WHERE profile_id=1 AND track_id=1`)
	items := []*db.ExportItem{one("a", 100), one("b", 200),
		// A track unknown here, on a known album by a known artist.
		originItem("c", 300, 3, "Third", 1, "One", "One")}
	require.Equal(t, 2, restore(t, s, ctx, 1, items...))
	require.Equal(t, 1, occurrenceAt(t, s, 1, 200))
	require.Equal(t, [3]int{before[0] + 1, before[1], before[2]}, catalogSize(t, s))
	require.Equal(t, 1, scalar(t, s, `SELECT release_id FROM occurrences WHERE id=?`, occurrenceAt(t, s, 1, 300)))
	require.Equal(t, 4, scalar(t, s, `SELECT count(*) FROM listens WHERE profile_id=1`))
	require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM listens WHERE profile_id=2`))
	// The recognized listen is untouched and gains no archive identity.
	require.Equal(t, original, scalarStr(t, s, `SELECT event_id||'|'||client||'|'||origin FROM listens WHERE profile_id=1 AND track_id=1 AND listened_at=100`))
	require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM archive_events`))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM archive_catalog WHERE trusted=1 AND local_id IN (1)`))
	for range 2 {
		require.Zero(t, restore(t, s, ctx, 1, items...))
	}
	require.Equal(t, 4, scalar(t, s, `SELECT count(*) FROM listens WHERE profile_id=1`))
}

// TestArchiveRepeatSurvivesRename relies on the saved correspondence, not on the names.
func TestArchiveRepeatSurvivesRename(t *testing.T) {
	s := mergeFixture(t)
	ctx := t.Context()
	require.Zero(t, restore(t, s, ctx, 1, one("a", 100)))
	execSQL(t, s, `UPDATE track_aliases SET alias='Renamed' WHERE track_id=1`)
	execSQL(t, s, `UPDATE artist_aliases SET alias='Renamed artist' WHERE artist_id=1`)
	require.Zero(t, restore(t, s, ctx, 1, one("a", 100)))
	require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM listens WHERE profile_id=1`))
}

// TestArchiveOneToOne keeps legitimate repetitions: M file listens over N stored ones add M-N.
func TestArchiveOneToOne(t *testing.T) {
	for _, tc := range []struct{ stored, file int }{{0, 3}, {1, 1}, {1, 3}, {3, 1}, {2, 2}, {3, 5}} {
		t.Run(fmt.Sprintf("stored%d_file%d", tc.stored, tc.file), func(t *testing.T) {
			s := mergeFixture(t)
			execSQL(t, s, `DELETE FROM listens WHERE profile_id=1 AND track_id=1`)
			for range tc.stored {
				execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at) VALUES(1,1,100)`)
			}
			var items []*db.ExportItem
			for i := range tc.file {
				items = append(items, one(fmt.Sprint(i), 100))
			}
			require.Equal(t, max(0, tc.file-tc.stored), restore(t, s, t.Context(), 1, items...))
			require.Equal(t, max(tc.file, tc.stored), scalar(t, s, `SELECT count(*) FROM listens l JOIN track_aliases a ON a.track_id=l.track_id
				WHERE l.profile_id=1 AND l.listened_at=100 AND a.alias='One'`))
			require.Zero(t, restore(t, s, t.Context(), 1, items...))
		})
	}
}

// TestArchiveEmptyProfileKeepsRepetitions restores equal listens of one file into a shared bank.
func TestArchiveEmptyProfileKeepsRepetitions(t *testing.T) {
	s := mergeFixture(t)
	testfixtures.Profile(t, s, 3, "gamma", "Gamma", 1)
	items := []*db.ExportItem{one("a", 100), one("b", 100), one("a", 100)}
	// The third item repeats an identity, which stays recognized as before.
	require.Equal(t, 2, restore(t, s, t.Context(), 3, items...))
	require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM listens WHERE profile_id=3`))
	// Other profiles' names are not candidates: the restore creates its own catalog.
	require.Equal(t, [3]int{3, 3, 3}, catalogSize(t, s))
}

// TestArchiveDistinctEventsOfOneOrigin never absorbs an event into a different event of the same
// origin, so two legitimate repetitions split into two files both arrive.
func TestArchiveDistinctEventsOfOneOrigin(t *testing.T) {
	s := mergeFixture(t)
	ctx := t.Context()
	require.Equal(t, 1, restore(t, s, ctx, 1, one("a", 200)))
	require.Equal(t, 1, restore(t, s, ctx, 1, one("b", 200)))
	require.Zero(t, restore(t, s, ctx, 1, one("a", 200), one("b", 200)))
	require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM listens WHERE profile_id=1 AND listened_at=200`))
}

// TestArchiveIdentityClaimsItsListen stops content matching from reusing a listen that a known
// event identity of another origin already stands for.
func TestArchiveIdentityClaimsItsListen(t *testing.T) {
	s := mergeFixture(t)
	ctx := t.Context()
	execSQL(t, s, `INSERT INTO archive_events SELECT 1,'third','x',event_id,'legacy','[]' FROM listens WHERE profile_id=1 AND track_id=1`)
	known := one("x", 100)
	known.EventNamespace = "third"
	// The content-matched item comes first in the file.
	require.Equal(t, 1, restore(t, s, ctx, 1, one("a", 100), known))
	require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM listens WHERE profile_id=1 AND listened_at=100 AND track_id=1`))
}

// TestArchiveSameInstanceBackup keeps today's behaviour for a profile's own export.
func TestArchiveSameInstanceBackup(t *testing.T) {
	s := mergeFixture(t)
	ctx := t.Context()
	items, err := s.GetExportPage(ctx, db.GetExportPageOpts{ProfileID: 1, Limit: 10})
	require.NoError(t, err)
	require.Zero(t, restore(t, s, ctx, 1, items...))
	execSQL(t, s, `DELETE FROM listens WHERE profile_id=1 AND event_id=?`, items[0].EventID)
	require.Equal(t, 1, restore(t, s, ctx, 1, items...))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM listens WHERE profile_id=1 AND event_id=?`, items[0].EventID))
	require.Equal(t, [3]int{2, 2, 2}, catalogSize(t, s))
}

// TestArchiveCoincidenceRules states which differences make a file listen a new one.
func TestArchiveCoincidenceRules(t *testing.T) {
	recording, other := uuid.New(), uuid.New()
	for _, tc := range []struct {
		name  string
		setup string
		item  func() *db.ExportItem
		saved int
	}{
		{"identical", "", func() *db.ExportItem { return one("a", 100) }, 0},
		{"one second later", "", func() *db.ExportItem { return one("a", 101) }, 1},
		{"one second earlier", "", func() *db.ExportItem { return one("a", 99) }, 1},
		{"surrounding and repeated spaces", `UPDATE track_aliases SET alias='O  ne ' WHERE track_id=1`,
			func() *db.ExportItem { return originItem("a", 100, 1, " O ne", 1, "One", "One") }, 0},
		{"canonical Unicode forms", `UPDATE track_aliases SET alias='Caf` + "é" + `' WHERE track_id=1`,
			func() *db.ExportItem { return originItem("a", 100, 1, "Café", 1, "One", "One") }, 0},
		{"accent", `UPDATE track_aliases SET alias='Caf` + "é" + `' WHERE track_id=1`,
			func() *db.ExportItem { return originItem("a", 100, 1, "Cafe", 1, "One", "One") }, 1},
		{"title case", "", func() *db.ExportItem { return originItem("a", 100, 1, "ONE", 1, "One", "One") }, 1},
		{"artist case", "", func() *db.ExportItem { return originItem("a", 100, 1, "One", 1, "One", "one") }, 1},
		{"other title", "", func() *db.ExportItem { return originItem("a", 100, 1, "Other", 1, "One", "One") }, 1},
		{"other artist", "", func() *db.ExportItem { return originItem("a", 100, 1, "One", 1, "One", "Three") }, 1},
		{"extra artist", "", func() *db.ExportItem { return originItem("a", 100, 1, "One", 1, "One", "One", "Guest") }, 1},
		{"missing artist", `INSERT INTO artist_tracks VALUES(2,1,0)`, func() *db.ExportItem { return one("a", 100) }, 1},
		{"artists in any order", `INSERT INTO artist_tracks VALUES(2,1,0)`,
			func() *db.ExportItem { return originItem("a", 100, 1, "One", 1, "One", "Two", "One") }, 0},
		{"one artist cannot match twice", `INSERT INTO artist_tracks VALUES(2,1,0)`,
			func() *db.ExportItem { return originItem("a", 100, 1, "One", 1, "One", "One", "One") }, 1},
		{"other album", "", func() *db.ExportItem { return originItem("a", 100, 1, "One", 9, "Compilation", "One") }, 0},
		{"no album in the file", "", func() *db.ExportItem { return originItem("a", 100, 1, "One", 0, "", "One") }, 0},
		{"known secondary title", `INSERT INTO track_aliases VALUES(1,'Uno','MusicBrainz',0)`,
			func() *db.ExportItem { return originItem("a", 100, 1, "Uno", 1, "One", "One") }, 0},
		{"known secondary artist", `INSERT INTO artist_aliases VALUES(1,'Uno','MusicBrainz',0)`,
			func() *db.ExportItem { return originItem("a", 100, 1, "One", 1, "One", "Uno") }, 0},
		{"file secondary title is not evidence", "", func() *db.ExportItem {
			item := originItem("a", 100, 1, "Uno", 1, "One", "One")
			item.TrackAliases = append(item.TrackAliases, models.Alias{Alias: "One", Source: "User"})
			return item
		}, 1},
		{"another profile's imported title", `UPDATE track_aliases SET source='ProfileImport:2' WHERE track_id=1`,
			func() *db.ExportItem { return one("a", 100) }, 1},
		{"another profile's imported artist", `UPDATE artist_aliases SET source='ProfileImport:2' WHERE artist_id=1`,
			func() *db.ExportItem { return one("a", 100) }, 1},
		{"own imported title", `UPDATE track_aliases SET source='ProfileImport:1' WHERE track_id=1`,
			func() *db.ExportItem { return one("a", 100) }, 0},
		{"own imported secondary title", `INSERT INTO track_aliases VALUES(1,'Uno','ProfileImport:1',0)`,
			func() *db.ExportItem { return originItem("a", 100, 1, "Uno", 1, "One", "One") }, 1},
		{"recording MBID only in the file", "", func() *db.ExportItem {
			item := one("a", 100)
			item.TrackMbid = &recording
			return item
		}, 0},
		{"recording MBID only here", `UPDATE recordings SET musicbrainz_id='` + recording.String() + `' WHERE id=1`,
			func() *db.ExportItem { return one("a", 100) }, 0},
		{"conflicting recording MBIDs", `UPDATE recordings SET musicbrainz_id='` + recording.String() + `' WHERE id=1`,
			func() *db.ExportItem {
				item := one("a", 100)
				item.TrackMbid = &other
				return item
			}, 1},
		{"conflicting artist MBIDs", `UPDATE artists SET musicbrainz_id='` + recording.String() + `' WHERE id=1`,
			func() *db.ExportItem {
				item := one("a", 100)
				item.Artists[0].MbzID = &other
				return item
			}, 1},
		{"heard only by another profile", `DELETE FROM listens WHERE profile_id=1 AND track_id=1`,
			func() *db.ExportItem { return one("a", 100) }, 1},
		{"no artists", `DELETE FROM artist_tracks WHERE track_id=1`,
			func() *db.ExportItem { return originItem("a", 100, 1, "One", 0, "") }, 1},
	} {
		for _, owner := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/owner=%t", tc.name, owner), func(t *testing.T) {
				s := mergeFixture(t)
				if tc.setup != "" {
					execSQL(t, s, tc.setup)
				}
				ctx := t.Context()
				if owner {
					ctx = db.WithImportedCatalog(ctx, 1)
				}
				require.Equal(t, tc.saved, restore(t, s, ctx, 1, tc.item()))
			})
		}
	}
}

// TestArchiveCatalogCorrespondence reuses one unambiguous item and keeps doubtful ones apart.
func TestArchiveCatalogCorrespondence(t *testing.T) {
	mbid, other := uuid.New(), uuid.New()
	// Each case restores one listen at a new instant; added counts occurrences, albums, artists.
	for _, tc := range []struct {
		name  string
		setup []string
		item  func() *db.ExportItem
		added [3]int
	}{
		{"same track", nil, func() *db.ExportItem { return one("a", 200) }, [3]int{}},
		{"other album keeps the artist", nil,
			func() *db.ExportItem { return originItem("a", 200, 1, "One", 9, "Compilation", "One") }, [3]int{1, 1, 0}},
		{"no album", nil, func() *db.ExportItem { return originItem("a", 200, 1, "One", 0, "", "One") }, [3]int{1, 0, 0}},
		{"new track of a known artist and album", nil,
			func() *db.ExportItem { return originItem("a", 200, 3, "Third", 1, "One", "One") }, [3]int{1, 0, 0}},
		{"new featured artist on a known album", nil,
			func() *db.ExportItem { return originItem("a", 200, 3, "Third", 1, "One", "One", "Guest") }, [3]int{1, 0, 1}},
		{"homonym album of another artist", nil,
			func() *db.ExportItem { return originItem("a", 200, 3, "Third", 1, "One", "Three") }, [3]int{1, 1, 1}},
		{"album MBID conflict", []string{`UPDATE releases SET musicbrainz_id='` + mbid.String() + `' WHERE id=1`},
			func() *db.ExportItem {
				item := one("a", 200)
				item.ReleaseMbid = &other
				return item
			}, [3]int{1, 1, 0}},
		{"artist MBID conflict", []string{`UPDATE artists SET musicbrainz_id='` + mbid.String() + `' WHERE id=1`},
			func() *db.ExportItem {
				item := one("a", 200)
				item.Artists[0].MbzID = &other
				item.ReleaseArtists[0].MbzID = &other
				return item
			}, [3]int{1, 1, 1}},
		{"recording MBID conflict", []string{`UPDATE recordings SET musicbrainz_id='` + mbid.String() + `' WHERE id=1`},
			func() *db.ExportItem {
				item := one("a", 200)
				item.TrackMbid = &other
				return item
			}, [3]int{1, 0, 0}},
		{"other track number", []string{`UPDATE occurrences SET track_number=1 WHERE id=1`},
			func() *db.ExportItem {
				item := one("a", 200)
				item.TrackNumber = 2
				return item
			}, [3]int{1, 0, 0}},
		{"two equal local tracks", []string{`INSERT INTO tracks(id,release_id,duration) VALUES(3,1,180)`,
			`INSERT INTO track_aliases VALUES(3,'One','User',1)`, `INSERT INTO artist_tracks VALUES(1,3,1)`,
			`INSERT INTO listens(profile_id,track_id,listened_at) VALUES(1,3,150)`},
			func() *db.ExportItem { return one("a", 200) }, [3]int{1, 0, 0}},
		{"two local homonym artists", []string{`INSERT INTO artists(id) VALUES(3)`,
			`INSERT INTO artist_aliases VALUES(3,'One','User',1)`, `INSERT INTO artist_tracks VALUES(3,2,0)`},
			func() *db.ExportItem { return originItem("a", 200, 3, "Third", 0, "", "One") }, [3]int{1, 0, 1}},
		{"track heard only by another profile", []string{`DELETE FROM listens WHERE profile_id=1 AND track_id=1`},
			func() *db.ExportItem { return one("a", 200) }, [3]int{1, 1, 1}},
	} {
		for _, owner := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/owner=%t", tc.name, owner), func(t *testing.T) {
				s := mergeFixture(t)
				for _, query := range tc.setup {
					execSQL(t, s, query)
				}
				ctx := t.Context()
				if owner {
					ctx = db.WithImportedCatalog(ctx, 1)
				}
				before := catalogSize(t, s)
				require.Equal(t, 1, restore(t, s, ctx, 1, tc.item()))
				after := catalogSize(t, s)
				require.Equal(t, tc.added, [3]int{after[0] - before[0], after[1] - before[1], after[2] - before[2]})
			})
		}
	}
}

// TestArchiveDistinctSourceItemsStayApart never joins two items its origin keeps distinct.
func TestArchiveDistinctSourceItemsStayApart(t *testing.T) {
	t.Run("two source tracks, one candidate", func(t *testing.T) {
		s := mergeFixture(t)
		second := originItem("b", 300, 3, "One", 1, "One", "One")
		require.Equal(t, 2, restore(t, s, t.Context(), 1, one("a", 200), second))
		require.NotEqual(t, occurrenceAt(t, s, 1, 200), occurrenceAt(t, s, 1, 300))
		require.NotContains(t, []int{occurrenceAt(t, s, 1, 200), occurrenceAt(t, s, 1, 300)}, 1)
	})
	t.Run("a proved correspondence wins over a name", func(t *testing.T) {
		s := mergeFixture(t)
		second := originItem("b", 300, 3, "One", 1, "One", "One")
		require.Equal(t, 1, restore(t, s, t.Context(), 1, one("a", 100), second))
		require.NotEqual(t, 1, occurrenceAt(t, s, 1, 300))
		require.Equal(t, 1, scalar(t, s, `SELECT local_id FROM archive_catalog WHERE kind='occurrences' AND source_id=701`))
	})
	t.Run("a local item already claimed by an earlier file", func(t *testing.T) {
		s := mergeFixture(t)
		require.Equal(t, 1, restore(t, s, t.Context(), 1, one("a", 200)))
		require.Equal(t, 1, restore(t, s, t.Context(), 1, originItem("b", 300, 3, "One", 1, "One", "One")))
		require.NotEqual(t, 1, occurrenceAt(t, s, 1, 300))
	})
	t.Run("two source artists of one name", func(t *testing.T) {
		s := mergeFixture(t)
		first := originItem("a", 200, 3, "Third", 0, "", "One")
		second := originItem("b", 300, 4, "Fourth", 0, "", "One")
		second.Artists[0].ID = 999
		artists := catalogSize(t, s)[2]
		require.Equal(t, 2, restore(t, s, t.Context(), 1, first, second))
		require.Equal(t, artists+2, catalogSize(t, s)[2])
	})
	t.Run("two credits one artist could be", func(t *testing.T) {
		s := mergeFixture(t)
		execSQL(t, s, `INSERT INTO artist_aliases VALUES(2,'One','MusicBrainz',0); INSERT INTO artist_tracks VALUES(2,1,0)`)
		require.Equal(t, 1, restore(t, s, t.Context(), 1,
			originItem("a", 100, 1, "One", 1, "One", "One", "Two"), originItem("b", 200, 3, "Third", 0, "", "One")))
		require.Zero(t, scalar(t, s, `SELECT count(*) FROM archive_catalog WHERE kind='artists' AND source_id=901 AND local_id IN (1,2)`))
	})
	t.Run("a live mapping is not replaced", func(t *testing.T) {
		s := mergeFixture(t)
		// Only the track the mapping does not point to was heard at the recognized instant.
		execSQL(t, s, `INSERT INTO archive_catalog VALUES(1,'origin','occurrences',701,2,0);
			UPDATE listens SET listened_at=50 WHERE profile_id=1 AND track_id=2`)
		require.Zero(t, restore(t, s, t.Context(), 1, one("a", 100)))
		require.Equal(t, 2, scalar(t, s, `SELECT local_id FROM archive_catalog WHERE kind='occurrences' AND source_id=701`))
	})
	t.Run("a stale mapping is replaced", func(t *testing.T) {
		s := mergeFixture(t)
		execSQL(t, s, `INSERT INTO archive_catalog VALUES(1,'origin','occurrences',701,999,0)`)
		require.Equal(t, 1, restore(t, s, t.Context(), 1, one("a", 200)))
		require.Equal(t, 1, occurrenceAt(t, s, 1, 200))
	})
}

// TestArchiveMappingsStayInTheDestination keeps a correspondence found in one history untrusted,
// and owners never join a recording inferred from names.
func TestArchiveMappingsStayInTheDestination(t *testing.T) {
	for _, owner := range []bool{false, true} {
		t.Run(fmt.Sprintf("owner=%t", owner), func(t *testing.T) {
			s := mergeFixture(t)
			testfixtures.Profile(t, s, 3, "gamma", "Gamma", 1)
			ctx := t.Context()
			if owner {
				ctx = db.WithImportedCatalog(ctx, 1)
			}
			require.Equal(t, 1, restore(t, s, ctx, 1, one("a", 100), one("b", 200)))
			require.Zero(t, scalar(t, s, `SELECT count(*) FROM archive_catalog WHERE trusted=1`))
			require.Equal(t, map[bool]int{false: 1, true: 0}[owner],
				scalar(t, s, `SELECT count(*) FROM archive_catalog WHERE kind='recordings'`))
			// An administrator restore elsewhere does not inherit what was inferred for profile 1.
			require.Equal(t, 1, restore(t, s, t.Context(), 3, one("c", 400)))
			require.NotEqual(t, 1, occurrenceAt(t, s, 3, 400))
		})
	}
}

// TestArchiveOwnHistoryBeatsSharedMapping avoids duplicating a track the destination already has
// when an administrator restored the same origin into another profile before.
func TestArchiveOwnHistoryBeatsSharedMapping(t *testing.T) {
	s := mergeFixture(t)
	testfixtures.Profile(t, s, 3, "gamma", "Gamma", 1)
	ctx := t.Context()
	require.Equal(t, 1, restore(t, s, ctx, 3, one("a", 100)))
	shared := occurrenceAt(t, s, 3, 100)
	require.NotEqual(t, 1, shared)
	require.Equal(t, 1, restore(t, s, ctx, 1, one("a", 100), one("b", 200)))
	require.Equal(t, 1, occurrenceAt(t, s, 1, 200))
}

// TestArchiveStandaloneListens matches release-less occurrences by their ordered credit names.
func TestArchiveStandaloneListens(t *testing.T) {
	for _, owner := range []bool{false, true} {
		t.Run(fmt.Sprintf("owner=%t", owner), func(t *testing.T) {
			s := mergeFixture(t)
			execSQL(t, s, `INSERT INTO recordings(id) VALUES(50);
				INSERT INTO occurrences(id,recording_id,presented_title) VALUES(50,50,'Loose');
				INSERT INTO occurrence_credits VALUES(50,0,'Unlinked',NULL),(50,1,'One',1);
				INSERT INTO listens(profile_id,track_id,listened_at) VALUES(1,50,100)`)
			ctx := t.Context()
			if owner {
				ctx = db.WithImportedCatalog(ctx, 1)
			}
			item := func(event string, at int64) *db.ExportItem {
				i := originItem(event, at, 5, "Loose", 0, "", "Unlinked", "One")
				i.Artists[0].ID = 0
				return i
			}
			before := catalogSize(t, s)
			items := []*db.ExportItem{item("a", 100), item("b", 200)}
			require.Equal(t, 1, restore(t, s, ctx, 1, items...))
			require.Equal(t, 50, occurrenceAt(t, s, 1, 200))
			require.Equal(t, before, catalogSize(t, s))
			require.Zero(t, restore(t, s, ctx, 1, items...))
			// A release-less listen does not join an album track of the same name.
			require.Equal(t, 1, restore(t, s, ctx, 1, originItem("c", 300, 6, "One", 0, "", "One")))
			require.NotEqual(t, 1, occurrenceAt(t, s, 1, 300))
		})
	}
}

// TestArchiveUsedTrackMBID keeps a separate occurrence instead of failing on the unique MBID.
func TestArchiveUsedTrackMBID(t *testing.T) {
	s := mergeFixture(t)
	mbid := uuid.NewString()
	execSQL(t, s, `UPDATE occurrences SET track_mbid=?,track_number=1 WHERE id=1`, mbid)
	item := one("a", 200)
	item.TrackReference, item.TrackNumber = mbid, 2
	require.Equal(t, 1, restore(t, s, t.Context(), 1, item))
	added := occurrenceAt(t, s, 1, 200)
	require.NotEqual(t, 1, added)
	require.Equal(t, 1, scalar(t, s, `SELECT track_mbid IS NULL AND track_number=2 FROM occurrences WHERE id=?`, added))
}

// TestArchiveFailureLeavesNothing rolls back the inserts and the catalog correspondences together.
func TestArchiveFailureLeavesNothing(t *testing.T) {
	s := mergeFixture(t)
	state := func() string {
		return scalarStr(t, s, `SELECT (SELECT count(*) FROM listens)||'/'||(SELECT count(*) FROM occurrences)||'/'||
			(SELECT count(*) FROM releases)||'/'||(SELECT count(*) FROM artists)||'/'||(SELECT count(*) FROM recordings)||'/'||
			(SELECT count(*) FROM archive_events)||'/'||(SELECT count(*) FROM archive_catalog)||'/'||(SELECT count(*) FROM artist_tracks)`)
	}
	before := state()
	broken := originItem("c", 400, 4, "Fourth", 4, "Fourth", "Three")
	broken.Provenance = []byte("not json")
	items := []*db.ExportItem{one("a", 100), one("b", 200), originItem("d", 300, 3, "Third", 1, "One", "One"), broken}
	count, err := s.RestoreArchive(t.Context(), 1, items)
	require.ErrorContains(t, err, "json_valid")
	require.Zero(t, count)
	require.Equal(t, before, state())
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = s.RestoreArchive(cancelled, 1, items[:3])
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, before, state())
	// The connection is usable again and the same file succeeds once corrected.
	require.Equal(t, 2, restore(t, s, t.Context(), 1, items[:3]...))
}

// TestArchiveUnheardCatalog lets only the administrator reuse a track nobody has listened to, as an
// upgraded Koito database can hold.
func TestArchiveUnheardCatalog(t *testing.T) {
	for _, owner := range []bool{false, true} {
		t.Run(fmt.Sprintf("owner=%t", owner), func(t *testing.T) {
			s := mergeFixture(t)
			execSQL(t, s, `DELETE FROM listens WHERE track_id=1`)
			ctx := t.Context()
			if owner {
				ctx = db.WithImportedCatalog(ctx, 1)
			}
			require.Equal(t, 1, restore(t, s, ctx, 1, one("a", 200)))
			require.Equal(t, owner, occurrenceAt(t, s, 1, 200) != 1)
		})
	}
}

// TestArchiveKnownMBIDWinsOverName leaves an administrator's canonical identifiers in charge.
func TestArchiveKnownMBIDWinsOverName(t *testing.T) {
	s := mergeFixture(t)
	mbid := uuid.New()
	execSQL(t, s, `UPDATE artists SET musicbrainz_id=? WHERE id=2`, mbid.String())
	item := originItem("a", 200, 3, "Third", 0, "", "One")
	item.Artists[0].MbzID = &mbid
	require.Equal(t, 1, restore(t, s, t.Context(), 1, item))
	require.Equal(t, 2, scalar(t, s, `SELECT artist_id FROM occurrence_credits WHERE occurrence_id=?`, occurrenceAt(t, s, 1, 200)))
}

// TestArchiveDeclarationsFollowReusedArtist keeps the file's claims on the artist that was reused.
func TestArchiveDeclarationsFollowReusedArtist(t *testing.T) {
	s := mergeFixture(t)
	claim := uuid.New()
	item := one("a", 200)
	item.Artists[0].MBIDDeclarations = []models.MBIDDeclaration{{MBID: claim, Source: "source-event", DeclaredAt: "2026-01-02T03:04:05Z"}}
	require.Equal(t, 1, restore(t, s, t.Context(), 1, item))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM metadata_values WHERE profile_id=1 AND artist_id=1 AND value=?`, claim.String()))
}

// TestArchiveConcurrentRestores compares and writes under one lock: two origins restoring the same
// history at once never count it twice.
func TestArchiveConcurrentRestores(t *testing.T) {
	s, _, _ := migrationDB(t, currentSchemaVersion)
	s.db.SetMaxOpenConns(4)
	testfixtures.Profile(t, s, 1, "alpha", "Alpha", 1)
	const listens = 300
	var wg sync.WaitGroup
	saved := make([]int, 4)
	errs := make([]error, 4)
	for n := range saved {
		var items []*db.ExportItem
		for i := range listens {
			item := one(fmt.Sprintf("%d-%d", n, i), int64(100+i))
			item.EventNamespace = fmt.Sprint("origin-", n)
			item.CatalogNamespace = item.EventNamespace
			items = append(items, item)
		}
		wg.Go(func() { saved[n], errs[n] = s.RestoreArchive(t.Context(), 1, items) })
	}
	wg.Wait()
	total := 0
	for n := range saved {
		require.NoError(t, errs[n])
		total += saved[n]
	}
	require.Equal(t, listens, total)
	require.Equal(t, listens, scalar(t, s, `SELECT count(*) FROM listens`))
	require.Equal(t, [3]int{1, 1, 1}, catalogSize(t, s))
}
