package sqlite

import (
	"context"
	"database/sql"
	"strings"
	"sync"
	"unicode/utf8"
)

const (
	// Wait for several fallback lookups on the same catalog before scanning it into memory.
	// Imports that keep adding new artists can continue to use the normal query.
	artistFoldWarmup       = 4
	artistFoldMaxSpellings = 200000
	artistFoldMaxBytes     = 16 << 20
)

type artistFoldRevision struct {
	connection, aliases uint64
	dataVersion         int64
}

type artistFoldCache struct {
	mu       sync.Mutex
	revision artistFoldRevision
	lookups  int
	names    map[string][]string
}

// foldedArtistSpellings runs after BEGIN IMMEDIATE, so another writer cannot change
// the catalog between the version check, the map lookup and the exact SQL query.
// The write hook detects changes by this connection, and data_version detects other
// connections, including writers outside TuneTrail.
func (s *Sqlite) foldedArtistSpellings(ctx context.Context, tx *sql.Conn, name string) ([]string, bool, error) {
	var revision artistFoldRevision
	if err := tx.Raw(func(raw any) error {
		if conn, ok := raw.(diagnosticConn); ok {
			revision.connection = conn.id
		}
		return nil
	}); err != nil || revision.connection == 0 {
		return nil, false, err
	}
	if err := tx.QueryRowContext(ctx, "PRAGMA data_version").Scan(&revision.dataVersion); err != nil {
		return nil, false, err
	}
	revision.aliases = s.changes.artistAliases.Load()
	c := &s.artistFoldCache
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.revision != revision {
		c.revision, c.lookups, c.names = revision, 0, nil
	}
	if c.lookups <= artistFoldWarmup {
		c.lookups++
		if c.lookups == artistFoldWarmup+1 {
			names, err := loadArtistFoldSpellings(ctx, tx)
			if err != nil {
				c.lookups--
				return nil, false, err
			}
			c.names = names
		}
	}
	return c.names[caseFoldKey(name)], c.names != nil, nil
}

// loadArtistFoldSpellings keeps only distinct spellings. A catalog over either size
// limit keeps the ordinary lookup until the next revision.
func loadArtistFoldSpellings(ctx context.Context, tx *sql.Conn) (map[string][]string, error) {
	rows, err := tx.QueryContext(ctx, "SELECT DISTINCT alias FROM artist_aliases LIMIT ?", artistFoldMaxSpellings+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names := make(map[string][]string)
	count, size := 0, 0
	for rows.Next() {
		var alias string
		if err := rows.Scan(&alias); err != nil {
			return nil, err
		}
		key := caseFoldKey(alias)
		count++
		size += len(alias) + len(key)
		// The indexed query passes spellings through JSON, which must preserve their exact bytes.
		if count > artistFoldMaxSpellings || size > artistFoldMaxBytes || !utf8.ValidString(alias) || strings.ContainsRune(alias, 0) {
			return nil, nil
		}
		names[key] = append(names[key], alias)
	}
	return names, rows.Err()
}
