package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/ebrgr/TuneTrail/internal/db"
	enrichtypes "github.com/ebrgr/TuneTrail/internal/enrichment/types"
)

// absencePageSize bounds the health-center listing and each reconsult batch.
const absencePageSize = 25

// defaultAbsenceKinds lists, per source label, the entity kinds whose definitive empty answers this
// process records. A future metadata provider or the ISSUE-239 identification chain extends this
// map together with its marker writes; the health center treats an entry as a source that must have
// a current empty mark for the entity to count as "sem dado".
var defaultAbsenceKinds = map[string][]db.EnrichmentAbsenceKind{
	enrichtypes.SubsonicDescriptor.Source:     {db.EnrichmentAbsenceTrack},
	enrichtypes.ListenBrainzDescriptor.Source: {db.EnrichmentAbsenceTrack},
	enrichtypes.MusicBrainzDescriptor.Source:  {db.EnrichmentAbsenceTrack, db.EnrichmentAbsenceRelease, db.EnrichmentAbsenceArtist},
}

// absenceSourceNames maps source labels to the names shown in the health center. Unknown labels
// display as-is, so a simulated or future service still appears.
var absenceSourceNames = map[string]string{
	enrichtypes.SubsonicDescriptor.Source:     "Navidrome",
	enrichtypes.MusicBrainzDescriptor.Source:  "MusicBrainz",
	enrichtypes.ListenBrainzDescriptor.Source: "ListenBrainz",
}

// absenceKindColumn maps one entity kind to the enrichment_absences column that binds it.
var absenceKindColumn = map[db.EnrichmentAbsenceKind]string{
	db.EnrichmentAbsenceTrack:   "occurrence_id",
	db.EnrichmentAbsenceRelease: "release_id",
	db.EnrichmentAbsenceArtist:  "artist_id",
}

// attendingSource is one enabled and available provider together with the current instance of its
// source label, read from the process that configured the registry.
type attendingSource struct {
	provider string
	source   string
	instance string
	kinds    map[db.EnrichmentAbsenceKind]bool
}

// attendingSources reads the enabled and available registry rows and resolves each provider id to
// its source label, current instance and marked kinds via the snapshot taken at configuration.
func (s *Sqlite) attendingSources(ctx context.Context) ([]attendingSource, error) {
	s.enrichmentMu.RLock()
	labels := make(map[string]string, len(s.enrichmentSourceLabels))
	for id, label := range s.enrichmentSourceLabels {
		labels[id] = label
	}
	instances := make(map[string]string, len(s.enrichmentInstances))
	for label, instance := range s.enrichmentInstances {
		instances[label] = instance
	}
	kinds := s.absenceKinds
	if kinds == nil {
		// Stores assembled outside New (test fixtures, migration helpers) keep the production map.
		kinds = defaultAbsenceKinds
	}
	s.enrichmentMu.RUnlock()
	rows, err := s.db.QueryContext(ctx, `SELECT id,identity FROM enrichment_providers WHERE enabled=1 AND available=1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var attending []attendingSource
	for rows.Next() {
		var id string
		var identity bool
		if err := rows.Scan(&id, &identity); err != nil {
			return nil, err
		}
		label := labels[id]
		if label == "" {
			continue
		}
		source := attendingSource{provider: id, source: label, instance: instances[label]}
		if len(kinds[label]) > 0 {
			source.kinds = make(map[db.EnrichmentAbsenceKind]bool, len(kinds[label]))
			for _, kind := range kinds[label] {
				source.kinds[kind] = true
			}
		}
		if identity {
			if source.kinds == nil {
				source.kinds = map[db.EnrichmentAbsenceKind]bool{}
			}
			source.kinds[db.EnrichmentAbsenceTrack] = true
		}
		attending = append(attending, source)
	}
	return attending, rows.Err()
}

// attendingFor returns the sources that can mark the entity kind and the current instance of each.
func attendingFor(attending []attendingSource, kind db.EnrichmentAbsenceKind) []attendingSource {
	var out []attendingSource
	for _, source := range attending {
		if source.kinds[kind] {
			out = append(out, source)
		}
	}
	return out
}

// attendingLabelsJSON binds both registry IDs and source labels to their active instance.
func attendingLabelsJSON(sources []attendingSource) string {
	labels := make([]map[string]string, 0, len(sources))
	for _, source := range sources {
		labels = append(labels, map[string]string{"provider": source.provider, "source": source.source, "instance": enrichtypes.InstanceKey(source.instance)})
	}
	return string(mustJSON(labels))
}

// EnrichmentAbsences lists, for one authorized profile, the tracks, releases and artists with no
// recorded descriptive value or identity at any linked level. Partial coverage and failures have
// their own bounded lists; a missing mark never implies that a provider found any data.
func (s *Sqlite) EnrichmentAbsences(ctx context.Context, profile int32, page int) (db.EnrichmentAbsencePage, error) {
	// All three categories use independent bounded windows with the same profile predicates.
	out := db.EnrichmentAbsencePage{Page: page}
	if profile <= 0 || page < 1 {
		return out, db.ErrInvalidInput
	}
	attending, err := s.attendingSources(ctx)
	if err != nil {
		return out, err
	}
	labels := absenceLabels(attending)
	for category := 0; category < 3; category++ {
		counts := map[db.EnrichmentAbsenceKind]int64{}
		var total int64
		for _, kind := range absenceKindOrder {
			query := absenceCategorySQL(kind, category)
			var countsValue int64
			if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM ("+strings.Replace(query, "LIMIT ?3 OFFSET ?4", "", 1)+")", profile, labels[kind]).Scan(&countsValue); err != nil {
				return out, err
			}
			counts[kind] = countsValue
			total += countsValue
		}
		items, err := s.absenceCategoryPage(ctx, profile, page, attending, labels, counts, category)
		if err != nil {
			return out, err
		}
		switch category {
		case 0:
			out.Count, out.Items = total, items
		case 1:
			out.PartialCount, out.Partial = total, items
		case 2:
			out.FailureCount, out.Failures = total, items
		}
		out.More = out.More || total > int64(page)*absencePageSize
	}
	if out.More {
		out.Next = page + 1
	}
	return out, nil
}

// absenceKindRowsSQL is the main-category projection used by plan verification.
func absenceKindRowsSQL(kind db.EnrichmentAbsenceKind) string { return absenceCategorySQL(kind, 0) }

// absenceCategorySQL builds count and page projections from the same candidate and data predicates.
func absenceCategorySQL(kind db.EnrichmentAbsenceKind, category int) string {
	column := absenceKindColumn[kind]
	title, artist, from := `''`, `''`, ""
	switch kind {
	case db.EnrichmentAbsenceTrack:
		title = `coalesce(nullif(trim(o.presented_title),''),(SELECT min(alias) FROM track_aliases WHERE track_id=m.entity_id AND is_primary=1),'')`
		artist = `coalesce((SELECT group_concat(name, ', ') FROM (
   SELECT name FROM occurrence_credits c WHERE c.occurrence_id=m.entity_id AND c.name<>''
   UNION SELECT alias FROM artist_tracks at JOIN artist_aliases aa ON aa.artist_id=at.artist_id AND aa.is_primary=1 WHERE at.track_id=m.entity_id)),'')`
		from = `JOIN occurrences o ON o.id=m.entity_id`
	case db.EnrichmentAbsenceRelease:
		title = `coalesce((SELECT alias FROM release_aliases WHERE release_id=m.entity_id AND is_primary=1),'')`
	case db.EnrichmentAbsenceArtist:
		title = `coalesce((SELECT alias FROM artist_aliases WHERE artist_id=m.entity_id AND is_primary=1),'')`
	}
	candidates := `SELECT ` + column + ` AS entity_id FROM enrichment_absences
 WHERE profile_id=?1 AND ` + column + ` IS NOT NULL
 AND (partial=0 OR EXISTS(SELECT 1 FROM descriptive_metadata d WHERE d.profile_id=enrichment_absences.profile_id
 AND d.source_id=enrichment_absences.source_id AND d.` + column + `=enrichment_absences.` + column + `))
 AND source_id IN (SELECT id FROM metadata_sources WHERE source IN (SELECT json_extract(value,'$.source') FROM json_each(?2))) GROUP BY ` + column
	failures := `SELECT e.occurrence_id AS entity_id FROM enrichment_provider_runs r JOIN ingest_events e ON e.receipt_id=r.receipt_id
 WHERE e.profile_id=?1 AND r.state='failed' AND EXISTS(SELECT 1 FROM json_each(?2) configured WHERE json_extract(configured.value,'$.provider')=r.provider AND json_extract(configured.value,'$.instance')=instance_key(r.instance))
 GROUP BY e.occurrence_id`
	if kind == db.EnrichmentAbsenceTrack {
		candidates += ` UNION SELECT occurrence_id FROM identity_absences WHERE profile_id=?1 AND source_id IN (
   SELECT id FROM metadata_sources WHERE source IN (SELECT json_extract(value,'$.source') FROM json_each(?2)))
   UNION SELECT e.occurrence_id FROM enrichment_provider_runs r JOIN ingest_events e ON e.receipt_id=r.receipt_id
   WHERE e.profile_id=?1 AND r.state='ambiguous' AND EXISTS(SELECT 1 FROM json_each(?2) configured WHERE json_extract(configured.value,'$.provider')=r.provider AND json_extract(configured.value,'$.instance')=instance_key(r.instance))`
	}
	predicate := "NOT " + absenceHasDataSQL(kind)
	if category == 1 {
		predicate = absenceHasDataSQL(kind)
	}
	if category == 2 {
		if kind == db.EnrichmentAbsenceTrack {
			candidates = failures
			predicate = "1=1"
		} else {
			predicate = "0"
		}
	} else if kind == db.EnrichmentAbsenceTrack {
		predicate += " AND m.entity_id NOT IN (SELECT entity_id FROM (" + failures + ") WHERE entity_id IS NOT NULL)"
	}
	// The visibility relation never depends on another profile's history.
	relation := strings.Replace(absenceEntityCondition(kind), "?", "m.entity_id", 1)
	return `WITH profile_marks AS MATERIALIZED (` + candidates + `)
 SELECT m.entity_id,` + title + ` AS title,` + artist + ` AS artist FROM profile_marks m ` + from + `
 WHERE ` + predicate + ` AND EXISTS(SELECT 1 FROM listens l WHERE l.profile_id=?1 AND ` + relation + `)
 ORDER BY m.entity_id LIMIT ?3 OFFSET ?4`
}

// absenceKindCountSQL counts the listed entities of one kind with the same read-time conditions.
func absenceKindCountSQL(kind db.EnrichmentAbsenceKind) string {
	// Count and page share the complete cross-level visibility predicate.
	return "SELECT count(*) FROM (" + strings.Replace(absenceCategorySQL(kind, 0), "LIMIT ?3 OFFSET ?4", "", 1) + ")"
}

// absenceHasDataSQL checks metadata and identity supported by this profile at all linked levels.
func absenceHasDataSQL(kind db.EnrichmentAbsenceKind) string {
	relation := "o.id=m.entity_id"
	if kind == db.EnrichmentAbsenceRelease {
		relation = "o.release_id=m.entity_id"
	}
	if kind == db.EnrichmentAbsenceArtist {
		relation = "o.id IN (SELECT occurrence_id FROM occurrence_credits WHERE artist_id=m.entity_id UNION SELECT track_id FROM artist_tracks WHERE artist_id=m.entity_id)"
	}
	return `EXISTS(SELECT 1 FROM occurrences o
 WHERE ` + relation + ` AND EXISTS(SELECT 1 FROM listens l WHERE l.profile_id=?1 AND l.track_id=o.id) AND (
 EXISTS(SELECT 1 FROM recordings r WHERE r.id=o.recording_id AND nullif(r.musicbrainz_id,'') IS NOT NULL)
 OR EXISTS(SELECT 1 FROM descriptive_metadata d WHERE d.profile_id=?1 AND (d.occurrence_id=o.id OR d.release_id=o.release_id OR d.artist_id IN (SELECT artist_id FROM occurrence_credits WHERE occurrence_id=o.id UNION SELECT artist_id FROM artist_tracks WHERE track_id=o.id)))
 OR EXISTS(SELECT 1 FROM releases r WHERE r.id=o.release_id AND nullif(r.musicbrainz_id,'') IS NOT NULL)
 OR EXISTS(SELECT 1 FROM artists a WHERE nullif(a.musicbrainz_id,'') IS NOT NULL AND a.id IN (SELECT artist_id FROM occurrence_credits WHERE occurrence_id=o.id UNION SELECT artist_id FROM artist_tracks WHERE track_id=o.id))
 OR EXISTS(SELECT 1 FROM metadata_values v WHERE v.profile_id=?1 AND (v.occurrence_id=o.id OR v.release_id=o.release_id OR v.artist_id IN (SELECT artist_id FROM occurrence_credits WHERE occurrence_id=o.id UNION SELECT artist_id FROM artist_tracks WHERE track_id=o.id)))
 ))`
}

// absenceKindOrder is the fixed reading order of the listing: tracks, releases, artists.
var absenceKindOrder = []db.EnrichmentAbsenceKind{db.EnrichmentAbsenceTrack, db.EnrichmentAbsenceRelease, db.EnrichmentAbsenceArtist}

// absenceLabels encodes the attending source labels per kind for the listing queries.
func absenceLabels(attending []attendingSource) map[db.EnrichmentAbsenceKind]string {
	labels := map[db.EnrichmentAbsenceKind]string{}
	for _, kind := range absenceKindOrder {
		labels[kind] = attendingLabelsJSON(attendingFor(attending, kind))
	}
	return labels
}

// absencePage reads one page of entities. The page window is split across the kinds with their
// counts, so each branch query stays on the profile-first index and keeps a stable order.
func (s *Sqlite) absencePage(ctx context.Context, profile int32, page int, attending []attendingSource, labels map[db.EnrichmentAbsenceKind]string, counts map[db.EnrichmentAbsenceKind]int64) ([]db.EnrichmentAbsenceItem, error) {
	// Compatibility wrapper shares the main category implementation.
	return s.absenceCategoryPage(ctx, profile, page, attending, labels, counts, 0)
}

func (s *Sqlite) absenceCategoryPage(ctx context.Context, profile int32, page int, attending []attendingSource, labels map[db.EnrichmentAbsenceKind]string, counts map[db.EnrichmentAbsenceKind]int64, category int) ([]db.EnrichmentAbsenceItem, error) {
	start := int64(page-1) * absencePageSize
	var items []db.EnrichmentAbsenceItem
	byKind := map[db.EnrichmentAbsenceKind][]int64{}
	var cum int64
	for _, kind := range absenceKindOrder {
		count := counts[kind]
		overlapStart := max(start, cum)
		overlapEnd := min(start+absencePageSize, cum+count)
		cum += count
		if overlapEnd <= overlapStart {
			continue
		}
		rows, err := s.db.QueryContext(ctx, absenceCategorySQL(kind, category), profile, labels[kind], overlapEnd-overlapStart, overlapStart-cum+count)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var item db.EnrichmentAbsenceItem
			item.Kind = kind
			if err := rows.Scan(&item.ID, &item.Title, &item.Artist); err != nil {
				rows.Close()
				return nil, err
			}
			items = append(items, item)
			byKind[kind] = append(byKind[kind], item.ID)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	marked, err := s.absenceMarksFor(ctx, profile, byKind)
	if err != nil {
		return nil, err
	}
	// ISSUE-395: read the values and provider answers of the whole page at once, per kind.
	values := map[db.EnrichmentAbsenceKind]map[int64][]string{}
	evidence := map[db.EnrichmentAbsenceKind]map[int64]map[string]absenceEvidence{}
	for _, kind := range absenceKindOrder {
		ids := byKind[kind]
		if len(ids) == 0 {
			continue
		}
		if values[kind], err = s.absenceValueSources(ctx, profile, kind, ids); err != nil {
			return nil, err
		}
		if evidence[kind], err = s.absenceRunEvidence(ctx, profile, kind, ids, labels[kind]); err != nil {
			return nil, err
		}
	}
	for i := range items {
		found := values[items[i].Kind][items[i].ID]
		for _, source := range attendingFor(attending, items[i].Kind) {
			name := absenceSourceNames[source.source]
			if name == "" {
				name = source.source
			}
			mark := marked[items[i].Kind][items[i].ID][source.source]
			state, reason := s.absenceSourceState(profile, items[i].ID, source, mark, slices.Contains(found, source.source), evidence[items[i].Kind][items[i].ID][source.provider])
			items[i].Sources = append(items[i].Sources, db.EnrichmentAbsenceSource{Source: source.source, Name: name, Marked: mark, State: state, Reason: reason})
		}
		// Keep contributors visible even if their provider is no longer configured.
		for _, contributor := range found {
			if slices.ContainsFunc(items[i].Sources, func(v db.EnrichmentAbsenceSource) bool { return v.Source == contributor }) {
				continue
			}
			name := absenceSourceNames[contributor]
			if name == "" {
				name = contributor
			}
			items[i].Sources = append(items[i].Sources, db.EnrichmentAbsenceSource{Source: contributor, Name: name, State: "found"})
		}
	}

	return items, nil
}

// absenceKindCounts runs the three per-kind counts against the current registry of sources.
func (s *Sqlite) absenceKindCounts(ctx context.Context, profile int32, attending []attendingSource, labels map[db.EnrichmentAbsenceKind]string) (map[db.EnrichmentAbsenceKind]int64, error) {
	counts := map[db.EnrichmentAbsenceKind]int64{}
	for _, kind := range absenceKindOrder {
		var count int64
		if err := s.db.QueryRowContext(ctx, absenceKindCountSQL(kind), profile, labels[kind]).Scan(&count); err != nil {
			return nil, err
		}
		counts[kind] = count
	}
	return counts, nil
}

// absenceMarksFor returns which page entities carry a partial=0 mark of each source at the current
// instance. A mark from an older instance never covers the current one; a mark recorded under the
// raw legacy MusicBrainz URL covers the validated instance via the shared key (ISSUE-226).
func (s *Sqlite) absenceMarksFor(ctx context.Context, profile int32, byKind map[db.EnrichmentAbsenceKind][]int64) (map[db.EnrichmentAbsenceKind]map[int64]map[string]bool, error) {
	instances := s.currentInstances()
	keys := make(map[string]string, len(instances))
	for label, instance := range instances {
		keys[label] = enrichtypes.InstanceKey(instance)
	}
	out := map[db.EnrichmentAbsenceKind]map[int64]map[string]bool{}
	for kind, ids := range byKind {
		if len(ids) == 0 {
			continue
		}
		column := absenceKindColumn[kind]
		query := `SELECT a.` + column + `,s.source,s.instance FROM enrichment_absences a
			JOIN metadata_sources s ON s.id=a.source_id
			WHERE a.profile_id=?1 AND a.` + column + ` IN (SELECT value FROM json_each(?2)) AND a.partial=0`
		if kind == db.EnrichmentAbsenceTrack {
			query += ` UNION SELECT i.occurrence_id,s.source,s.instance FROM identity_absences i JOIN metadata_sources s ON s.id=i.source_id WHERE i.profile_id=?1 AND i.occurrence_id IN (SELECT value FROM json_each(?2))`
		}
		rows, err := s.db.QueryContext(ctx, query, profile, string(mustJSON(ids)))
		if err != nil {
			return nil, err
		}
		kindMarks := map[int64]map[string]bool{}
		for rows.Next() {
			var id int64
			var source, instance string
			if err := rows.Scan(&id, &source, &instance); err != nil {
				rows.Close()
				return nil, err
			}
			if keys[source] == "" || enrichtypes.InstanceKey(instance) != keys[source] {
				continue
			}
			if kindMarks[id] == nil {
				kindMarks[id] = map[string]bool{}
			}
			kindMarks[id][source] = true
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
		out[kind] = kindMarks
	}
	return out, nil
}

// currentInstances copies the source-label snapshot under the lock.
func (s *Sqlite) currentInstances() map[string]string {
	s.enrichmentMu.RLock()
	defer s.enrichmentMu.RUnlock()
	instances := make(map[string]string, len(s.enrichmentInstances))
	for label, instance := range s.enrichmentInstances {
		instances[label] = instance
	}
	return instances
}

// mustJSON marshals plain values that cannot fail to encode.
func mustJSON(value any) []byte {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(fmt.Sprintf("encoding %T: %v", value, err))
	}
	return encoded
}

// ReconsultEnrichmentAbsences deletes the chosen empty marks and queues the lookup of one listen of
// each entity in the same profile. Work is never duplicated and never disturbed: when any listen of
// the entity already has a pending or working job, that job is left to ask the sources again with
// the marks gone; otherwise one receipt reopens with a fresh attempt budget and without the stored
// provider answers that would otherwise be replayed. The request is also remembered in memory so
// the pass that runs after it reaches the external source instead of the providers' cached answer.
func (s *Sqlite) ReconsultEnrichmentAbsences(ctx context.Context, profile int32, items []db.EnrichmentAbsenceRef) error {
	return s.withIngestWriter(ctx, func(tx *sql.Conn) error {
		for _, item := range items {
			entity := absenceEntityCondition(item.Kind)
			if entity == "" || item.ID <= 0 {
				return db.ErrInvalidInput
			}
			column := absenceKindColumn[item.Kind]
			if _, err := tx.ExecContext(ctx, `DELETE FROM enrichment_absences WHERE profile_id=? AND `+column+`=?`, profile, item.ID); err != nil {
				return err
			}
			// Identity marks are tied to occurrences, including occurrences of a release or artist.
			if _, err := tx.ExecContext(ctx, `DELETE FROM identity_absences WHERE profile_id=? AND occurrence_id IN (SELECT l.track_id FROM listens l WHERE l.profile_id=? AND `+entity+`)`, profile, profile, item.ID); err != nil {
				return err
			}
			if err := s.requeueAbsenceEntity(ctx, tx, profile, item); err != nil {
				return err
			}
		}
		return nil
	})
}

// requeueAbsenceEntity queues one entity of one profile for a fresh consultation after its marks were
// deleted. ISSUE-243 reuses it for a corrected or separated occurrence inside its own transaction.
func (s *Sqlite) requeueAbsenceEntity(ctx context.Context, tx bridgedTrackWriter, profile int32, item db.EnrichmentAbsenceRef) error {
	entity := absenceEntityCondition(item.Kind)
	// Every consultation of the entity that starts after this request must bypass the
	// providers' in-memory caches, including work that was already queued.
	key := reconsultKey{profile: profile, kind: item.Kind, id: item.ID}
	s.markReconsulted(key)
	var inFlight bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM enrichment_jobs j
		JOIN ingest_events e ON e.receipt_id=j.receipt_id
		JOIN listens l ON l.profile_id=e.profile_id AND l.event_id=e.event_id
		WHERE l.profile_id=? AND j.state IN ('pending','working') AND `+entity+`)`, profile, item.ID).Scan(&inFlight)
	if err != nil {
		return err
	}
	if inFlight {
		// The running job sees the marks gone and asks the sources again.
		return nil
	}
	receipt, err := absenceRequeueReceipt(ctx, tx, profile, item)
	if errors.Is(err, sql.ErrNoRows) {
		// No listen with a receipt to queue and no in-flight work: nothing will consult
		// the entity, so the bypass memory can go.
		s.unmarkReconsulted(key)
		return nil
	}
	if err != nil {
		return err
	}
	return reopenEnrichmentJob(ctx, tx, receipt)
}

// absenceEntityCondition matches the listens of one entity for the reconsult queries.
func absenceEntityCondition(kind db.EnrichmentAbsenceKind) string {
	switch kind {
	case db.EnrichmentAbsenceTrack:
		return `l.track_id=?`
	case db.EnrichmentAbsenceRelease:
		return `l.track_id IN (SELECT id FROM occurrences WHERE release_id=?)`
	case db.EnrichmentAbsenceArtist:
		return `l.track_id IN (SELECT track_id FROM (
			SELECT occurrence_id AS track_id, artist_id FROM occurrence_credits
			UNION ALL SELECT track_id, artist_id FROM artist_tracks) links WHERE links.artist_id=?)`
	}
	return ""
}

// absenceRequeueReceipt picks the most recent listen of the entity whose receipt can run the chain.
func absenceRequeueReceipt(ctx context.Context, tx bridgedTrackWriter, profile int32, item db.EnrichmentAbsenceRef) (string, error) {
	var receipt string
	err := tx.QueryRowContext(ctx, `SELECT e.receipt_id FROM ingest_events e
		JOIN listens l ON l.profile_id=e.profile_id AND l.event_id=e.event_id
		WHERE e.profile_id=? AND e.state IN ('accepted','duplicate') AND `+absenceEntityCondition(item.Kind)+`
		ORDER BY l.listened_at DESC,l.event_id DESC LIMIT 1`, profile, item.ID).Scan(&receipt)
	return receipt, err
}

// reopenEnrichmentJob queues a receipt for a fresh enrichment pass without disturbing work that is
// already pending or running.
func reopenEnrichmentJob(ctx context.Context, tx bridgedTrackWriter, receipt string) error {
	var state string
	err := tx.QueryRowContext(ctx, `SELECT state FROM enrichment_jobs WHERE receipt_id=?`, receipt).Scan(&state)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		_, err = tx.ExecContext(ctx, `INSERT INTO enrichment_jobs(receipt_id) VALUES(?)`, receipt)
	case err == nil && state != "pending" && state != "working":
		// A closed job reopens with a fresh attempt budget; drop the stored provider answers so
		// the new pass consults every source again instead of replaying them.
		if _, err = tx.ExecContext(ctx, `UPDATE enrichment_jobs SET state='pending',lease=NULL,lease_until=NULL,attempts=0,instance=NULL
			WHERE receipt_id=? AND state NOT IN ('pending','working')`, receipt); err == nil {
			_, err = tx.ExecContext(ctx, `DELETE FROM enrichment_provider_runs WHERE receipt_id=?`, receipt)
		}
	}
	return err
}
