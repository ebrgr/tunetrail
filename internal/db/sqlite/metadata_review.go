package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ebrgr/TuneTrail/internal/db"
	enrichtypes "github.com/ebrgr/TuneTrail/internal/enrichment/types"
)

type enrichmentReasonKey struct {
	profile          int32
	occurrence       int64
	source, instance string
}

// MetadataReceiptReview authorizes the receipt before resolving a heard entity; unresolved
// receipts expose only bounded display fields and never gain manual editing privileges.
func (s *Sqlite) MetadataReceiptReview(ctx context.Context, profile int32, receipt string) (db.MetadataReview, error) {
	var review db.MetadataReview
	var occurrence int64
	err := s.db.QueryRowContext(ctx, `SELECT
		coalesce((SELECT l.track_id FROM listens l WHERE l.profile_id=e.profile_id AND l.track_id=e.occurrence_id LIMIT 1),0),
		coalesce(CASE WHEN json_valid(original_snapshot) THEN
			CASE WHEN json_type(original_snapshot,'$.title')='text' THEN substr(json_extract(original_snapshot,'$.title'),1,240) END END,''),
		coalesce(CASE WHEN json_valid(original_snapshot) THEN
			CASE WHEN json_type(original_snapshot,'$.artist')='text' THEN substr(json_extract(original_snapshot,'$.artist'),1,240) END END,'')
		FROM ingest_events e WHERE e.profile_id=? AND e.receipt_id=? AND e.source_type<>'enrichment-history'`, profile, receipt).
		Scan(&occurrence, &review.Title, &review.Artist)
	if errors.Is(err, sql.ErrNoRows) {
		return review, db.ErrNotFound
	}
	if err != nil {
		return review, fmt.Errorf("read metadata receipt: %w", err)
	}
	if occurrence != 0 {
		return s.MetadataReview(ctx, profile, db.EnrichmentAbsenceRef{Kind: db.EnrichmentAbsenceTrack, ID: occurrence})
	}
	review.Title, review.Artist = inboxOriginText(review.Title), inboxOriginText(review.Artist)
	return review, nil
}

// reviewEntities resolves only entities supported by the selected profile's own listens.
func reviewEntities(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, profile int32, item db.EnrichmentAbsenceRef) ([]db.EnrichmentAbsenceRef, error) {
	if profile <= 0 || !item.Kind.Valid() || item.ID <= 0 {
		return nil, db.ErrInvalidInput
	}
	var visible bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM listens l WHERE l.profile_id=? AND `+absenceEntityCondition(item.Kind)+`)`, profile, item.ID).Scan(&visible); err != nil {
		return nil, err
	}
	if !visible {
		return nil, db.ErrNotFound
	}
	out := []db.EnrichmentAbsenceRef{item}
	if item.Kind != db.EnrichmentAbsenceTrack {
		return out, nil
	}
	rows, err := q.QueryContext(ctx, `SELECT 'release',release_id FROM occurrences WHERE id=?1 AND release_id IS NOT NULL
 UNION SELECT 'artist',artist_id FROM occurrence_credits WHERE occurrence_id=?1 AND artist_id IS NOT NULL
 UNION SELECT 'artist',artist_id FROM artist_tracks WHERE track_id=?1 ORDER BY 1,2`, item.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var ref db.EnrichmentAbsenceRef
		if err := rows.Scan(&ref.Kind, &ref.ID); err != nil {
			return nil, err
		}
		out = append(out, ref)
	}
	return out, rows.Err()
}

// reviewKinds is the schema's editable descriptive subset for each entity level.
func reviewKinds(kind db.EnrichmentAbsenceKind) []string {
	switch kind {
	case db.EnrichmentAbsenceTrack:
		return []string{"genre", "tag", "recording_year", "first_recording_date"}
	case db.EnrichmentAbsenceRelease:
		return []string{"genre", "tag", "release_date", "first_release_date"}
	case db.EnrichmentAbsenceArtist:
		return []string{"genre", "tag", "artist_origin_country"}
	}
	return nil
}

// MetadataReview prefills each level from manual values or its highest-priority provider.
func (s *Sqlite) MetadataReview(ctx context.Context, profile int32, item db.EnrichmentAbsenceRef) (db.MetadataReview, error) {
	out := db.MetadataReview{Item: item}
	priorities, err := s.metadataReviewPriorities(ctx)
	if err != nil {
		return out, err
	}
	entities, err := reviewEntities(ctx, s.db, profile, item)
	if err != nil {
		return out, err
	}
	for _, entity := range entities {
		nameQuery := "SELECT coalesce((SELECT alias FROM artist_aliases WHERE artist_id=? AND is_primary=1),'')"
		if entity.Kind == db.EnrichmentAbsenceRelease {
			nameQuery = "SELECT coalesce((SELECT alias FROM release_aliases WHERE release_id=? AND is_primary=1),'')"
		}
		if entity.Kind == db.EnrichmentAbsenceTrack {
			nameQuery = "SELECT coalesce(nullif(presented_title,''),(SELECT min(alias) FROM track_aliases WHERE track_id=o.id AND is_primary=1),'') FROM occurrences o WHERE id=?"
		}
		var name string
		if err := s.db.QueryRowContext(ctx, nameQuery, entity.ID).Scan(&name); err != nil {
			return out, err
		}
		if entity == item {
			out.Title = name
		}
		column := absenceKindColumn[entity.Kind]
		// Collapse repeated event declarations while retaining the first observation order.
		rows, err := s.db.QueryContext(ctx, `SELECT kind,value,source FROM (
 SELECT d.kind,d.value,src.source,d.id position,0 legacy FROM descriptive_metadata d JOIN metadata_sources src ON src.id=d.source_id WHERE d.profile_id=?1 AND d.`+column+`=?2
 UNION ALL SELECT kind,value,source,id,1 FROM metadata_values WHERE profile_id=?1 AND `+column+`=?2)
 GROUP BY kind,value,source ORDER BY source,kind,min(legacy),min(position)`, profile, entity.ID)
		if err != nil {
			return out, err
		}
		bySource := map[string]map[string][]string{}
		present := map[string]bool{}
		for rows.Next() {
			value := db.MetadataReviewValue{Entity: entity, EntityName: name}
			if err := rows.Scan(&value.Kind, &value.Value, &value.Source); err != nil {
				rows.Close()
				return out, err
			}
			out.Values = append(out.Values, value)
			present[value.Kind] = true
			if bySource[value.Kind] == nil {
				bySource[value.Kind] = map[string][]string{}
			}
			bySource[value.Kind][value.Source] = append(bySource[value.Kind][value.Source], value.Value)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return out, err
		}
		// Catalog identifiers are shared identity facts, shown only after profile support is checked.
		identityQuery := "SELECT musicbrainz_id FROM artists WHERE id=?"
		if entity.Kind == db.EnrichmentAbsenceRelease {
			identityQuery = "SELECT musicbrainz_id FROM releases WHERE id=?"
		}
		if entity.Kind == db.EnrichmentAbsenceTrack {
			identityQuery = "SELECT r.musicbrainz_id FROM occurrences o JOIN recordings r ON r.id=o.recording_id WHERE o.id=?"
		}
		var identifier sql.NullString
		if err := s.db.QueryRowContext(ctx, identityQuery, entity.ID).Scan(&identifier); err != nil {
			return out, err
		}
		if identifier.Valid && identifier.String != "" {
			out.Values = append(out.Values, db.MetadataReviewValue{Entity: entity, EntityName: name, Kind: "musicbrainz_id", Value: identifier.String, Source: "catalog"})
		}
		if (!identifier.Valid || identifier.String == "") && !present["mbid"] && !present["musicbrainz_id"] {
			out.MissingIdentity = append(out.MissingIdentity, db.MetadataReviewField{Entity: entity, EntityName: name, Kind: "musicbrainz_id"})
		}
		group := db.MetadataReviewGroup{Entity: entity, Name: name}
		for _, kind := range reviewKinds(entity.Kind) {
			source := ""
			for candidate := range bySource[kind] {
				if source == "" || metadataPriority(priorities, candidate) < metadataPriority(priorities, source) || (metadataPriority(priorities, candidate) == metadataPriority(priorities, source) && candidate < source) {
					source = candidate
				}
			}
			value := strings.Join(bySource[kind][source], "\n")
			if canonicalReviewKind(kind) == "first_recording_date" || canonicalReviewKind(kind) == "release_date" {
				for _, candidate := range bySource[kind][source] {
					if value == "" || candidate < value {
						value = candidate
					}
				}
			}
			if kind == "genre" || kind == "tag" {
				value = strings.Join(db.MetadataReviewList(value), ", ")
			}
			field := db.MetadataReviewField{Entity: entity, EntityName: name, Kind: kind, Value: value, Present: present[kind], Source: source}
			field.Original = db.MetadataReviewFingerprint(kind, field.Value)
			out.Fields = append(out.Fields, field)
			group.Fields = append(group.Fields, field)
		}
		out.Groups = append(out.Groups, group)
	}
	// The heading credits use the same profile-supported occurrence that supplied the fields.
	if item.Kind == db.EnrichmentAbsenceTrack {
		if err := s.db.QueryRowContext(ctx, `SELECT coalesce(group_concat(name, ', '),'') FROM (
   SELECT name FROM occurrence_credits WHERE occurrence_id=?1
   UNION SELECT aa.alias FROM artist_tracks a JOIN artist_aliases aa ON aa.artist_id=a.artist_id AND aa.is_primary=1 WHERE a.track_id=?1)`, item.ID).Scan(&out.Artist); err != nil {
			return out, err
		}
	}
	order := map[db.EnrichmentAbsenceKind]int{db.EnrichmentAbsenceTrack: 0, db.EnrichmentAbsenceRelease: 1, db.EnrichmentAbsenceArtist: 2}
	slices.SortStableFunc(out.Groups, func(a, b db.MetadataReviewGroup) int { return order[a.Entity.Kind] - order[b.Entity.Kind] })
	consolidateMetadataReview(&out, priorities)
	if err := s.metadataSearchControls(ctx, &out); err != nil {
		return out, err
	}
	return out, nil
}

// consolidateMetadataReview exposes one ID3-style field per label, retaining source observations.
func consolidateMetadataReview(out *db.MetadataReview, priorities map[string]int) {
	fields := out.Fields
	out.Fields = nil
	for _, kind := range []string{"genre", "tag", "first_recording_date", "release_date", "artist_origin_country"} {
		candidates := []db.MetadataReviewField{}
		for _, field := range fields {
			// Genres and tags belong only to artists in this editor; legacy observations stay stored.
			if (kind == "genre" || kind == "tag") && field.Entity.Kind != db.EnrichmentAbsenceArtist {
				continue
			}
			canonical := canonicalReviewKind(field.Kind)
			if canonical == kind {
				field.Kind = kind
				candidates = append(candidates, field)
			}
		}
		if len(candidates) == 0 {
			continue
		}
		best := candidates[0]
		for _, field := range candidates[1:] {
			if field.Value == "" {
				continue
			}
			manual, bestManual := field.Source == "manual", best.Source == "manual"
			date := kind == "first_recording_date" || kind == "release_date"
			if best.Value == "" || (manual && !bestManual) || (manual == bestManual && date && field.Value < best.Value) || (manual == bestManual && !date && metadataPriority(priorities, field.Source) < metadataPriority(priorities, best.Source)) {
				best = field
			}
		}
		best.Original = db.MetadataReviewFingerprint(kind, best.Value)
		out.Fields = append(out.Fields, best)
	}
	for i := range out.Groups {
		out.Groups[i].Fields = nil
		for _, field := range out.Fields {
			if field.Entity == out.Groups[i].Entity {
				out.Groups[i].Fields = append(out.Groups[i].Fields, field)
			}
		}
	}
	out.Groups = slices.DeleteFunc(out.Groups, func(group db.MetadataReviewGroup) bool { return len(group.Fields) == 0 })
	out.Summary = append([]db.MetadataReviewField(nil), out.Fields...)
}

// canonicalReviewKind maps historical date aliases without changing stored automatic evidence.
func canonicalReviewKind(kind string) string {
	switch kind {
	case "recording_year":
		return "first_recording_date"
	case "first_release_date":
		return "release_date"
	}
	return kind
}

// metadataReviewPriorities follows the configured provider precedence and keeps manual first.
func (s *Sqlite) metadataReviewPriorities(ctx context.Context) (map[string]int, error) {
	priorities := map[string]int{"manual": -1}
	rows, err := s.db.QueryContext(ctx, `SELECT id,priority FROM enrichment_providers`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	s.enrichmentMu.RLock()
	labels := make(map[string]string, len(s.enrichmentSourceLabels))
	for id, source := range s.enrichmentSourceLabels {
		labels[id] = source
	}
	s.enrichmentMu.RUnlock()
	for rows.Next() {
		var id string
		var priority int
		if err := rows.Scan(&id, &priority); err != nil {
			return nil, err
		}
		source := labels[id]
		if source == "" {
			source = id
			if id == enrichtypes.MusicBrainzDescriptor.ID {
				source = enrichtypes.MusicBrainzDescriptor.Source
			}
			if id == enrichtypes.ListenBrainzDescriptor.ID {
				source = enrichtypes.ListenBrainzDescriptor.Source
			}
		}
		priorities[source] = priority
	}
	return priorities, rows.Err()
}

// metadataPriority gives unknown historical sources a stable fallback after configured providers.
func metadataPriority(priorities map[string]int, source string) int {
	if n, ok := priorities[source]; ok {
		return n
	}
	return int(^uint(0) >> 1)
}

// manualValues validates bounded fields and parses genre/tag lists without changing their order.
func manualValues(field db.MetadataReviewField) ([]string, error) {
	if !slices.Contains(reviewKinds(field.Entity.Kind), field.Kind) || len(field.Value) > 2048 || !utf8.ValidString(field.Value) {
		return nil, db.ErrInvalidInput
	}
	var values []string
	parts := strings.Split(field.Value, "\n")
	if field.Kind == "genre" || field.Kind == "tag" {
		parts = db.MetadataReviewList(field.Value)
	}
	for _, raw := range parts {
		value := strings.TrimSpace(raw)
		if value == "" {
			continue
		}
		if len(value) > 200 || strings.ContainsAny(value, "\x00\r\t") {
			return nil, db.ErrInvalidInput
		}
		switch field.Kind {
		case "artist_origin_country":
			value = strings.ToUpper(value)
			if len(value) != 2 || value[0] < 'A' || value[0] > 'Z' || value[1] < 'A' || value[1] > 'Z' {
				return nil, db.ErrInvalidInput
			}
		case "recording_year", "first_recording_date", "release_date", "first_release_date":
			layout := "2006"
			if len(value) == 7 {
				layout = "2006-01"
			}
			if len(value) == 10 {
				layout = "2006-01-02"
			}
			date, err := time.Parse(layout, value)
			if err != nil || date.Year() < 1 || (field.Kind == "recording_year" && len(value) != 4) {
				return nil, db.ErrInvalidInput
			}
		}
		if !slices.Contains(values, value) {
			values = append(values, value)
		}
	}
	if len(values) > 20 || (field.Kind != "genre" && field.Kind != "tag" && len(values) > 1) {
		return nil, db.ErrInvalidInput
	}
	return values, nil
}

// SaveManualMetadata atomically replaces only explicitly edited manual fields; automatic sources
// retain their observations and can never remove or overwrite the manual source.
func (s *Sqlite) SaveManualMetadata(ctx context.Context, profile int32, item db.EnrichmentAbsenceRef, fields []db.MetadataReviewField) error {
	if len(fields) > 64 {
		return db.ErrInvalidInput
	}
	return s.withIngestWriter(ctx, func(tx *sql.Conn) error {
		entities, err := reviewEntities(ctx, tx, profile, item)
		if err != nil {
			return err
		}
		if len(fields) == 0 {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO metadata_sources(source,instance) VALUES('manual','local')`); err != nil {
			return err
		}
		seen := map[string]bool{}
		for _, field := range fields {
			if !slices.Contains(entities, field.Entity) {
				return db.ErrNotFound
			}
			key := fmt.Sprintf("%s:%d:%s", field.Entity.Kind, field.Entity.ID, canonicalReviewKind(field.Kind))
			if seen[key] {
				return db.ErrInvalidInput
			}
			seen[key] = true
			values, err := manualValues(field)
			if err != nil {
				return err
			}
			column := absenceKindColumn[field.Entity.Kind]
			alias := field.Kind
			if field.Kind == "first_recording_date" {
				alias = "recording_year"
			}
			if field.Kind == "recording_year" {
				alias = "first_recording_date"
			}
			if field.Kind == "first_release_date" {
				alias = "release_date"
			}
			if field.Kind == "release_date" {
				alias = "first_release_date"
			}
			// Replace both manual date aliases atomically; provider observations remain intact.
			if _, err := tx.ExecContext(ctx, `DELETE FROM descriptive_metadata WHERE profile_id=? AND `+column+`=? AND kind IN (?,?) AND source_id IN (SELECT id FROM metadata_sources WHERE source='manual')`, profile, field.Entity.ID, field.Kind, alias); err != nil {
				return err
			}
			// Older archives can retain manual fields as event-bound declarations as well.
			if _, err := tx.ExecContext(ctx, `DELETE FROM metadata_values WHERE profile_id=? AND `+column+`=? AND kind IN (?,?) AND source='manual'`, profile, field.Entity.ID, field.Kind, alias); err != nil {
				return err
			}
			for _, value := range values {
				if _, err := tx.ExecContext(ctx, `INSERT INTO descriptive_metadata(profile_id,`+column+`,source_id,kind,value,observed_at) SELECT ?,?,id,?,?,? FROM metadata_sources WHERE source='manual' AND instance='local'`, profile, field.Entity.ID, field.Kind, value, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
					return err
				}
			}
		}
		return nil
	})
}
