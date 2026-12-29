package sqlite

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/ebrgr/tunetrail/internal/db"
)

// KnownFeaturedArtists probes exact aliases visible to the destination profile
// through the alias index, leaving identity ties to the artist resolver.
func (s *Sqlite) KnownFeaturedArtists(ctx context.Context, names []string) (map[string]bool, error) {
	encoded, err := json.Marshal(names)
	if err != nil {
		return nil, fmt.Errorf("encode featured artist candidates: %w", err)
	}
	//nolint:gosec // the predicate is built from constants
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT c.value FROM json_each(?) c
		WHERE EXISTS (`+standaloneArtistCandidates("c.value", "?2")+`)`, string(encoded), db.CatalogProfile(ctx))
	if err != nil {
		return nil, fmt.Errorf("look up featured artist candidates: %w", err)
	}
	defer rows.Close()
	known := make(map[string]bool)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("read featured artist candidate: %w", err)
		}
		known[name] = true
	}
	return known, rows.Err()
}
