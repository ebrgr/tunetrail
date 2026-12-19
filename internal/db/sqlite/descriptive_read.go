package sqlite

import (
	"context"
	"fmt"

	"github.com/ebrgr/tunetrail/internal/db"
)

// DescriptiveValues reads profile-scoped values, suppressing automatic values for manually edited fields.
func (s *Sqlite) DescriptiveValues(ctx context.Context, kind string, id int32) ([]db.DescriptiveValue, error) {
	profile := db.ProfileID(ctx)
	if profile <= 0 || id <= 0 {
		return nil, fmt.Errorf("descriptive values: profile and entity required")
	}
	column := map[string]string{"artist": "artist_id", "album": "release_id", "track": "occurrence_id"}[kind]
	if column == "" {
		return nil, fmt.Errorf("descriptive values: invalid entity kind")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT m.kind,m.value,s.source FROM descriptive_metadata m JOIN metadata_sources s ON s.id=m.source_id WHERE m.profile_id=? AND m.`+column+`=? ORDER BY m.kind,m.value,s.source`, profile, id)
	if err != nil {
		return nil, fmt.Errorf("descriptive values: query: %w", err)
	}
	defer rows.Close()
	manual := map[string]bool{}
	var values []db.DescriptiveValue
	for rows.Next() {
		var value db.DescriptiveValue
		if err := rows.Scan(&value.Kind, &value.Value, &value.Source); err != nil {
			return nil, fmt.Errorf("descriptive values: scan: %w", err)
		}
		manual[value.Kind] = manual[value.Kind] || value.Source == "manual"
		values = append(values, value)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("descriptive values: read: %w", err)
	}
	// Keep provider observations intact so clearing a manual field restores its fallback.
	effective := values[:0]
	for _, value := range values {
		if !manual[value.Kind] || value.Source == "manual" {
			effective = append(effective, value)
		}
	}
	return effective, nil
}
