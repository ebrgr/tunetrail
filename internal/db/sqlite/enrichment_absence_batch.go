package sqlite

import (
	"context"
	"strings"

	"github.com/ebrgr/tunetrail/internal/db"
	enrichtypes "github.com/ebrgr/tunetrail/internal/enrichment/types"
)

// ISSUE-395: the health-center listing reads its source badges here, with a fixed number of
// statements per kind instead of one set per listed entity.

// absenceEvidence is what the listing knows about one source of one entity.
type absenceEvidence struct{ failed, ambiguous bool }

// absenceOwners expands the listed ids (?2) into the (owner, kind, id) rows whose stored values
// describe them: a track also shows its release and artists, in the order the review lists them.
func absenceOwners(kind db.EnrichmentAbsenceKind) string {
	const items = `SELECT value AS id FROM json_each(?2)`
	if kind != db.EnrichmentAbsenceTrack {
		return `SELECT id AS owner,0 AS rank,'` + string(kind) + `' AS kind,id FROM (` + items + `)`
	}
	return `SELECT id AS owner,0 AS rank,'track' AS kind,id FROM (` + items + `)
	 UNION ALL SELECT id,1,'release',release_id FROM occurrences WHERE id IN (` + items + `) AND release_id IS NOT NULL
	 UNION SELECT occurrence_id,1,'artist',artist_id FROM occurrence_credits WHERE occurrence_id IN (` + items + `) AND artist_id IS NOT NULL
	 UNION SELECT track_id,1,'artist',artist_id FROM artist_tracks WHERE track_id IN (` + items + `)`
}

// absenceValueSources returns, per listed entity, the sources that stored a value for it, without
// repetitions and in the order the metadata review produces them: the entity, then its artists and
// release, each sorted by source name with the catalog identifier last.
func (s *Sqlite) absenceValueSources(ctx context.Context, profile int32, kind db.EnrichmentAbsenceKind, ids []int64) (map[int64][]string, error) {
	owned := `WITH owned AS MATERIALIZED (` + absenceOwners(kind) + `) `
	var query strings.Builder
	query.WriteString(owned + `SELECT owner,source FROM (`) //nolint:gosec // kind is one of the three constants of absenceKindOrder
	for i, level := range absenceKindOrder {
		column, name := absenceKindColumn[level], "'"+string(level)+"'"
		if i > 0 {
			query.WriteString(` UNION ALL `)
		}
		// One branch per level and table keeps each lookup on that level's index.
		match := ` ON d.profile_id=?1 AND d.` + column + `=o.id`
		query.WriteString(`SELECT o.owner,o.rank,o.kind,o.id,0 AS catalog,src.source AS source FROM owned o CROSS JOIN descriptive_metadata d` + match +
			` JOIN metadata_sources src ON src.id=d.source_id WHERE o.kind=` + name +
			` UNION ALL SELECT o.owner,o.rank,o.kind,o.id,0,d.source FROM owned o CROSS JOIN metadata_values d` + match + ` WHERE o.kind=` + name)
	}
	query.WriteString(` UNION ALL SELECT owner,rank,o.kind,o.id,1,'catalog' FROM owned o JOIN artists a ON a.id=o.id WHERE o.kind='artist' AND a.musicbrainz_id<>''
	 UNION ALL SELECT owner,rank,o.kind,o.id,1,'catalog' FROM owned o JOIN releases r ON r.id=o.id WHERE o.kind='release' AND r.musicbrainz_id<>''
	 UNION ALL SELECT owner,rank,o.kind,o.id,1,'catalog' FROM owned o JOIN occurrences t ON t.id=o.id JOIN recordings r ON r.id=t.recording_id WHERE o.kind='track' AND r.musicbrainz_id<>''
	 ) ORDER BY owner,rank,kind,id,catalog,source`)
	rows, err := s.db.QueryContext(ctx, query.String(), profile, string(mustJSON(ids)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sources := map[int64][]string{}
	seen := map[int64]map[string]bool{}
	for rows.Next() {
		var owner int64
		var source string
		if err := rows.Scan(&owner, &source); err != nil {
			return nil, err
		}
		if seen[owner] == nil {
			seen[owner] = map[string]bool{}
		}
		if !seen[owner][source] {
			seen[owner][source] = true
			sources[owner] = append(sources[owner], source)
		}
	}
	return sources, rows.Err()
}

// absenceRunEvidence returns the failed and ambiguous answers of the attending providers, at their
// current instance, for every listed entity and keyed by entity and provider.
func (s *Sqlite) absenceRunEvidence(ctx context.Context, profile int32, kind db.EnrichmentAbsenceKind, ids []int64, providers string) (map[int64]map[string]absenceEvidence, error) {
	const items = `SELECT value AS id FROM json_each(?2)`
	links := `SELECT id AS owner,id AS track_id FROM (` + items + `)`
	switch kind {
	case db.EnrichmentAbsenceRelease:
		links = `SELECT release_id AS owner,id AS track_id FROM occurrences WHERE release_id IN (` + items + `)`
	case db.EnrichmentAbsenceArtist:
		links = `SELECT artist_id AS owner,occurrence_id AS track_id FROM occurrence_credits WHERE artist_id IN (` + items + `)
		 UNION SELECT artist_id,track_id FROM artist_tracks WHERE artist_id IN (` + items + `)`
	}
	// CROSS JOIN fixes the order: from the listed tracks into their receipts, never the reverse.
	rows, err := s.db.QueryContext(ctx, `WITH links AS MATERIALIZED (`+links+`)
	 SELECT k.owner,r.provider,max(r.state='failed'),max(r.state='ambiguous')
	 FROM links k CROSS JOIN ingest_events e INDEXED BY idx_ingest_occurrence
	 CROSS JOIN enrichment_provider_runs r
	 WHERE e.occurrence_id=k.track_id AND e.profile_id=?1 AND r.receipt_id=e.receipt_id
	 AND EXISTS(SELECT 1 FROM listens l WHERE l.profile_id=?1 AND l.track_id=k.track_id)
	 AND EXISTS(SELECT 1 FROM json_each(?3) c WHERE json_extract(c.value,'$.provider')=r.provider AND json_extract(c.value,'$.instance')=instance_key(r.instance))
	 GROUP BY k.owner,r.provider`, profile, string(mustJSON(ids)), providers)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	evidence := map[int64]map[string]absenceEvidence{}
	for rows.Next() {
		var owner int64
		var provider string
		var v absenceEvidence
		if err := rows.Scan(&owner, &provider, &v.failed, &v.ambiguous); err != nil {
			return nil, err
		}
		if evidence[owner] == nil {
			evidence[owner] = map[string]absenceEvidence{}
		}
		evidence[owner][provider] = v
	}
	return evidence, rows.Err()
}

// absenceSourceState reports evidence rather than interpreting a missing absence as availability.
func (s *Sqlite) absenceSourceState(profile int32, id int64, source attendingSource, marked, found bool, evidence absenceEvidence) (string, string) {
	state := "not_consulted"
	if marked {
		state = "absent"
	}
	if found {
		state = "found"
	}
	if evidence.ambiguous && !found {
		state = "ambiguous"
	}
	if evidence.failed {
		state = "failed"
	}
	s.enrichmentMu.RLock()
	reason := s.enrichmentReasons[enrichmentReasonKey{profile, id, source.source, enrichtypes.InstanceKey(source.instance)}]
	s.enrichmentMu.RUnlock()
	if evidence.failed {
		reason = "provider_failed"
	} else if evidence.ambiguous {
		reason = "multiple_results"
	}
	if source.source == enrichtypes.SubsonicDescriptor.Source && reason == "" && marked {
		reason = "not_recorded"
	}
	return state, reason
}
