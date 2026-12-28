package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"unicode"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/imageurl"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/lithammer/fuzzysearch/fuzzy"
)

// caseInsensitiveGlob admits Unicode case variants that SQLite LIKE cannot match.
// Each query rune stays literal, LIKE and GLOB wildcards included. The pattern matches the whole
// text: callers append "*" for a prefix match and also prepend it for a substring match (#68).
func caseInsensitiveGlob(query string) string {
	var pattern strings.Builder
	for _, r := range query {
		if next := unicode.SimpleFold(r); next != r {
			pattern.WriteByte('[')
			pattern.WriteRune(r)
			for folded := next; folded != r; folded = unicode.SimpleFold(folded) {
				pattern.WriteRune(folded)
			}
			pattern.WriteByte(']')
			continue
		}
		switch r {
		case '[', ']', '*', '?':
			pattern.WriteByte('[')
			pattern.WriteRune(r)
			pattern.WriteByte(']')
		default:
			pattern.WriteRune(r)
		}
	}
	return pattern.String()
}

// fuzzyScore returns a similarity score [0, 1] between query and target using
// trigram-based matching. Scores below ~0.2 indicate poor matches.
func fuzzyScore(query, target string) float64 {
	if query == target {
		return 1.0
	}
	// fuzzy.RankMatchNormalized returns 0 if no match, positive float for match quality
	rank := fuzzy.RankMatchNormalized(query, target)
	if rank < 0 {
		return 0
	}
	return float64(rank) / float64(len(target)+1)
}

// catalogSearch ranks every match before applying the limit, so an exact name cannot be cut off by
// partial matches read first (#68). Any name of the entity can match, but each entity is one row with
// its best rank: exact name, exact alternative name, name prefix, alternative prefix, then the rest;
// shorter names, closer to the typed text, come first within a rank. A profile search ignores the
// alternative names another profile imported. CROSS JOIN makes SQLite filter the names before reading
// their entities, whatever the table statistics say. The arguments are constant SQL: the alias table, its
// entity column, the view and name column to read, extra columns, and the heard-by-profile set.
func catalogSearch(aliases, key, view, name, columns, heard string) string {
	return `SELECT e.id, MIN(e.` + name + `) AS name, e.musicbrainz_id, e.image` + columns + `
		FROM ` + aliases + ` n CROSS JOIN ` + view + ` e ON e.id = n.` + key + `
		WHERE n.alias GLOB ?
		AND (? = 0 OR (n.is_primary = 1 OR n.source NOT LIKE '` + db.ImportedAliasPrefix + `%' OR n.source = ?)
			AND e.id IN (` + heard + `))
		GROUP BY e.id
		ORDER BY MIN(CASE
			WHEN n.alias GLOB ? THEN 1 - n.is_primary
			WHEN n.alias GLOB ? THEN 3 - n.is_primary
			ELSE 4
		END), length(name), name COLLATE NOCASE, e.id
		LIMIT ?`
}

// The heard sets are uncorrelated: SQLite computes each once instead of probing history per match.
var (
	artistSearch = catalogSearch("artist_aliases", "artist_id", "artists_with_name", "name", "",
		`SELECT at2.artist_id FROM `+occurrenceArtistRelations+` at2
		WHERE EXISTS (SELECT 1 FROM listens l WHERE l.track_id=at2.track_id)`)
	albumSearch = catalogSearch("release_aliases", "release_id", "releases_with_title", "title", ", e.various_artists",
		`SELECT t.release_id FROM tracks t WHERE EXISTS (SELECT 1 FROM listens l WHERE l.track_id=t.id)`)
)

// catalogSearchArgs binds the typed text and the active profile in the order of catalogSearch.
func catalogSearchArgs(ctx context.Context, q string, limit int) []any {
	profile := db.ProfileID(ctx)
	exact := caseInsensitiveGlob(q)
	return []any{"*" + exact + "*", profile, fmt.Sprintf("%s%d", db.ImportedAliasPrefix, profile), exact, exact + "*", limit}
}

// SearchArtists returns up to limit artists by relevance; SQL orders all matches before the limit.
func (s *Sqlite) SearchArtists(ctx context.Context, q string, limit int) ([]*models.Artist, error) {
	rows, err := s.queryContext(ctx, artistSearch, catalogSearchArgs(ctx, q, limit)...)
	if err != nil {
		return nil, fmt.Errorf("SearchArtists: %w", err)
	}
	defer rows.Close()

	artists := []*models.Artist{}
	for rows.Next() {
		var a models.Artist
		var mbzID, image sql.NullString
		if err := rows.Scan(&a.ID, &a.Name, &mbzID, &image); err != nil {
			return nil, err
		}
		a.MbzID = parseNullableUUID(mbzID)
		a.Image = imageurl.List(ctx, parseNullableUUID(image))
		artists = append(artists, &a)
	}
	return artists, rows.Err()
}

// SearchAlbums returns up to limit albums by relevance; credits are read only for the returned ones.
func (s *Sqlite) SearchAlbums(ctx context.Context, q string, limit int) ([]*models.Album, error) {
	rows, err := s.queryContext(ctx, albumSearch, catalogSearchArgs(ctx, q, limit)...)
	if err != nil {
		return nil, fmt.Errorf("SearchAlbums: %w", err)
	}
	defer rows.Close()

	albums := []*models.Album{}
	for rows.Next() {
		var a models.Album
		var mbzID, image sql.NullString
		var variousArtists int
		if err := rows.Scan(&a.ID, &a.Title, &mbzID, &image, &variousArtists); err != nil {
			return nil, err
		}
		a.MbzID = parseNullableUUID(mbzID)
		a.Image = imageurl.List(ctx, parseNullableUUID(image))
		a.VariousArtists = variousArtists == 1
		albums = append(albums, &a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for _, album := range albums {
		if album.Artists, err = s.artistsForRelease(ctx, album.ID); err != nil {
			return nil, err
		}
	}
	return albums, nil
}
