package sqlite

import (
	"fmt"
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/stretchr/testify/require"
)

type searchHit struct {
	ID   int32
	Name string
}

// searchCatalog runs the artist or the album search and reduces both to comparable hits.
func searchCatalog(t *testing.T, s *Sqlite, kind string, profile int32, q string) []searchHit {
	t.Helper()
	ctx := db.WithProfile(t.Context(), profile)
	hits := []searchHit{}
	if kind == "artist" {
		found, err := s.SearchArtists(ctx, q, db.SearchLimit)
		require.NoError(t, err)
		for _, a := range found {
			hits = append(hits, searchHit{a.ID, a.Name})
		}
		return hits
	}
	found, err := s.SearchAlbums(ctx, q, db.SearchLimit)
	require.NoError(t, err)
	for _, a := range found {
		hits = append(hits, searchHit{a.ID, a.Title})
	}
	return hits
}

// seedSearchEntry adds one artist and one album with the same ID and name, heard by the profile.
func seedSearchEntry(t *testing.T, s *Sqlite, id, profile int, name string, aliases ...string) {
	t.Helper()
	execSQL(t, s, fmt.Sprintf(`INSERT INTO artists(id) VALUES(%[1]d); INSERT INTO releases(id,various_artists) VALUES(%[1]d,0);
		INSERT INTO artist_releases VALUES(%[1]d,%[1]d,1); INSERT INTO tracks(id,release_id,duration) VALUES(%[1]d,%[1]d,60);
		INSERT INTO track_aliases VALUES(%[1]d,'Track %[1]d','User',1); INSERT INTO artist_tracks VALUES(%[1]d,%[1]d,1);
		INSERT INTO listens(profile_id,track_id,listened_at) VALUES(%[2]d,%[1]d,100)`, id, profile))
	for i, alias := range append([]string{name}, aliases...) {
		for _, insert := range []string{`INSERT INTO artist_aliases VALUES(?,?,'User',?)`, `INSERT INTO release_aliases VALUES(?,?,'User',?)`} {
			_, err := s.db.ExecContext(t.Context(), insert, id, alias, i == 0)
			require.NoError(t, err)
		}
	}
}

// eachSearch runs the case for artists and albums, over the whole catalog and in one profile.
func eachSearch(t *testing.T, s *Sqlite, check func(t *testing.T, search func(q string) []searchHit)) {
	t.Helper()
	for _, kind := range []string{"artist", "album"} {
		for _, profile := range []int32{0, 1} {
			t.Run(fmt.Sprintf("%s/profile-%d", kind, profile), func(t *testing.T) {
				check(t, func(q string) []searchHit { return searchCatalog(t, s, kind, profile, q) })
			})
		}
	}
}

// TestSearchRelevance68 keeps exact, alternative and prefix names ahead of more than fifty partial matches.
func TestSearchRelevance68(t *testing.T) {
	s := mergeFixture(t)
	for i := 100; i < 180; i++ {
		seedSearchEntry(t, s, i, 1, fmt.Sprintf("The Love and Élan %d", i))
	}
	seedSearchEntry(t, s, 200, 1, "Lovely Days")
	seedSearchEntry(t, s, 201, 1, "Renamed", "love", "Love Again", "Old Love")
	seedSearchEntry(t, s, 202, 1, "LOVE")
	seedSearchEntry(t, s, 203, 1, "élan")
	seedSearchEntry(t, s, 204, 1, "Élan Vital")
	eachSearch(t, s, func(t *testing.T, search func(string) []searchHit) {
		found := search("Love")
		require.Len(t, found, 50)
		require.Equal(t, []searchHit{{202, "LOVE"}, {201, "Renamed"}, {200, "Lovely Days"}, {100, "The Love and Élan 100"}}, found[:4])
		seen := map[int32]bool{}
		for _, hit := range found {
			require.False(t, seen[hit.ID], "entity %d is listed once whatever aliases match", hit.ID)
			seen[hit.ID] = true
		}
		// Unicode case is folded, as in the track search, before the limit applies.
		require.Equal(t, []searchHit{{203, "élan"}, {204, "Élan Vital"}}, search("ÉLAN")[:2])
		// Accents stay significant, as in the track search.
		require.Empty(t, search("Elan"))
	})
}

// TestSearchLiterals68 keeps LIKE and GLOB punctuation in the typed text literal.
func TestSearchLiterals68(t *testing.T) {
	s := mergeFixture(t)
	seedSearchEntry(t, s, 100, 1, "100% Pure")
	seedSearchEntry(t, s, 101, 1, "100 Percent Pure")
	seedSearchEntry(t, s, 102, 1, "snake_case")
	seedSearchEntry(t, s, 103, 1, "snakeXcase")
	seedSearchEntry(t, s, 104, 1, `Back\slash [Live]* ok?`)
	eachSearch(t, s, func(t *testing.T, search func(string) []searchHit) {
		for q, id := range map[string]int32{"100% p": 100, "E_C": 102, `K\S`: 104, "[LIVE]*": 104, "OK?": 104} {
			found := search(q)
			require.Len(t, found, 1, q)
			require.Equal(t, id, found[0].ID, q)
		}
		require.Empty(t, search("[a-z]"))
	})
	execSQL(t, s, `UPDATE track_aliases SET alias='100% Pure' WHERE track_id=100; UPDATE track_aliases SET alias='100 Percent Pure' WHERE track_id=101`)
	tracks, err := s.SearchTracks(db.WithProfile(t.Context(), 1), "100% P")
	require.NoError(t, err)
	require.Len(t, tracks, 1)
	require.EqualValues(t, 100, tracks[0].ID)
}

// TestSearchProfileScope68 hides entities heard elsewhere and names imported privately by another profile.
func TestSearchProfileScope68(t *testing.T) {
	s := mergeFixture(t)
	seedSearchEntry(t, s, 100, 2, "Hidden Needle")
	seedSearchEntry(t, s, 101, 1, "Shared")
	execSQL(t, s, `INSERT INTO artist_aliases VALUES(101,'Needle two','ProfileImport:2',0),(101,'Own one','ProfileImport:1',0);
		INSERT INTO release_aliases VALUES(101,'Needle two','ProfileImport:2',0),(101,'Own one','ProfileImport:1',0)`)
	for _, kind := range []string{"artist", "album"} {
		t.Run(kind, func(t *testing.T) {
			require.Empty(t, searchCatalog(t, s, kind, 1, "needle"))
			require.Equal(t, []searchHit{{101, "Shared"}}, searchCatalog(t, s, kind, 1, "own ONE"))
			require.Equal(t, []searchHit{{100, "Hidden Needle"}}, searchCatalog(t, s, kind, 2, "needle"))
			// The shared catalog administration still finds every name.
			require.Len(t, searchCatalog(t, s, kind, 0, "needle"), 2)
		})
	}
}

// TestTrackSearchUnicodeLimit68 keeps an accented exact title beyond fifty partial matches in another case.
func TestTrackSearchUnicodeLimit68(t *testing.T) {
	s := mergeFixture(t)
	for i := 100; i < 180; i++ {
		seedSearchEntry(t, s, i, 1, fmt.Sprintf("Entry %d", i))
	}
	execSQL(t, s, `UPDATE track_aliases SET alias='The Élan '||track_id WHERE track_id>=100;
		UPDATE track_aliases SET alias='élan' WHERE track_id=179`)
	tracks, err := s.SearchTracks(db.WithProfile(t.Context(), 1), "ÉLAN")
	require.NoError(t, err)
	require.Len(t, tracks, 8)
	require.EqualValues(t, 179, tracks[0].ID)
}
