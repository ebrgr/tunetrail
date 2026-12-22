// Package sqlite keeps the storage adapter. This file holds the exception list
// of the static profile-isolation audit (TestProfileIsolation, ISSUE-211).
//
// Every entry justifies one production statement that touches a table with a
// profile_id column without naming profile_id in its SQL text. The statement
// text is compared after whitespace normalization and must match a current
// statement exactly: the test fails while an entry is stale, and when a
// justification is empty. The accepted categories are shared catalog
// maintenance, administration, retention/health routines and origin-scoped
// workers (see backlog/evidencias/issue-211/DESENHO.md); every other statement
// must filter by profile_id.
package sqlite

// profileIsolationException is one justified exception of the audit.
type profileIsolationException struct {
	file   string // file where the statement is written, relative to the module root
	table  string // the profile table the statement touches
	stmt   string // the normalized statement text, matched exactly
	reason string // one-sentence justification; must not be empty
}

// profileIsolationExceptions lists the exceptions, one per statement, reviewed
// against the contract of ISSUE-211 and documented in
// backlog/evidencias/issue-211/DESENHO.md.
var profileIsolationExceptions = []profileIsolationException{
	// Shared catalog: mappings, merges and planning work across profiles by design.
	{
		file:   "internal/db/sqlite/recording_identity.go",
		table:  "metadata_values",
		stmt:   `DELETE FROM metadata_values WHERE occurrence_id=? AND kind='mbid' AND value=?`,
		reason: "a corrected or separated shared-catalog occurrence (ISSUE-243) drops the replaced MBID declared by every profile's lookups, so it cannot become the next lookup key",
	},
	{
		file:   "internal/db/sqlite/recording_identity.go",
		table:  "ingest_events",
		stmt:   `SELECT o.id FROM occurrences o JOIN recordings r ON r.id=o.recording_id WHERE o.recording_id=?3 AND o.id<>?4 AND r.mbid_source='legacy_declared' AND (r.musicbrainz_id IS NULL OR r.musicbrainz_id=?5) AND EXISTS (SELECT 1 FROM ingest_events e WHERE e.occurrence_id=o.id AND json_extract(e.original_snapshot,'$.recording_mbid')=?5) AND NOT ((EXISTS (SELECT 1 FROM track_aliases t WHERE t.track_id=o.id AND t.alias=?1 AND (t.is_primary=1 OR t.source NOT LIKE 'ProfileImport:%')) OR (o.legacy_track_id IS NULL AND o.presented_title=?1)) AND NOT EXISTS ( SELECT 1 FROM json_each(?2) c WHERE NOT EXISTS ( SELECT 1 FROM artist_tracks t WHERE t.track_id=o.id AND ( t.artist_id=c.value->>'id' OR (c.value->>'id'=0 AND EXISTS ( SELECT 1 FROM artist_aliases a WHERE a.artist_id=t.artist_id AND a.alias=c.value->>'name' AND (a.is_primary=1 OR a.source NOT LIKE 'ProfileImport:%')))) UNION ALL SELECT 1 FROM occurrence_credits oc WHERE oc.occurrence_id=o.id AND (oc.artist_id=c.value->>'id' OR ((c.value->>'id'=0 OR oc.artist_id IS NULL) AND oc.name=c.value->>'name'))))) ORDER BY o.id`,
		reason: "rule R1 (ISSUE-243) reads which occurrences of a shared-catalog recording declared the proven MBID in any profile's receipts, before the promotion that affects every profile",
	},
	{
		file:   "internal/db/sqlite/recording_identity.go",
		table:  "ingest_events",
		stmt:   `UPDATE ingest_events SET recording_id=? WHERE occurrence_id=? AND recording_id=? AND state NOT IN ('accepted','duplicate')`,
		reason: "separating a shared-catalog occurrence (ISSUE-243) keeps the pending receipts of every profile consistent with its new recording",
	},
	{
		file:   "internal/db/sqlite/recording_identity.go",
		table:  "enrichment_absences",
		stmt:   `DELETE FROM enrichment_absences WHERE occurrence_id=?`,
		reason: "a corrected or separated shared-catalog occurrence (ISSUE-243) is asked again by every profile that heard it (decision-013)",
	},
	{
		file:   "internal/db/sqlite/recording_identity.go",
		table:  "identity_absences",
		stmt:   `DELETE FROM identity_absences WHERE occurrence_id=?`,
		reason: "a corrected or separated shared-catalog occurrence (ISSUE-243) is asked again by every profile that heard it (decision-013)",
	},
	{
		file:   "internal/db/sqlite/archive.go",
		table:  "archive_catalog",
		stmt:   `SELECT m.local_id FROM archive_catalog m JOIN t ON t.id=m.local_id WHERE m.namespace=? AND m.kind=? AND m.source_id=? AND m.trusted=1 LIMIT 1`,
		reason: "shared verified catalog mapping reused across destinations by administrator restores only; the per-profile path (ownMapping) filters by profile_id",
	},
	{
		file:   "internal/db/sqlite/metadata_merge.go",
		table:  "listens",
		stmt:   `DELETE FROM metadata_values WHERE artist_id=? AND event_id IN (SELECT event_id FROM listens WHERE track_id=?) AND NOT EXISTS (SELECT 1 FROM occurrence_credits WHERE occurrence_id=? AND artist_id=?)`,
		reason: "catalog edit removes the uncredited artist declarations of every profile that heard the track, the designed propagation of a merge",
	},
	{
		file:   "internal/db/sqlite/metadata_merge.go",
		table:  "metadata_values",
		stmt:   `DELETE FROM metadata_values WHERE artist_id=? AND event_id IN (SELECT event_id FROM listens WHERE track_id=?) AND NOT EXISTS (SELECT 1 FROM occurrence_credits WHERE occurrence_id=? AND artist_id=?)`,
		reason: "catalog edit removes the uncredited artist declarations of every profile that heard the track, the designed propagation of a merge",
	},
	{
		file:   "internal/db/sqlite/mutation_plan.go",
		table:  "listens",
		stmt:   `SELECT COUNT(*) FROM listens WHERE track_id IN (SELECT id FROM occurrences WHERE id=?)`,
		reason: "mutation planning counts listens across every profile to size the impact of a catalog merge before it runs",
	},
	{
		file:   "internal/db/sqlite/mutation_plan.go",
		table:  "listens",
		stmt:   `SELECT COUNT(*) FROM listens WHERE track_id IN (SELECT id FROM occurrences WHERE recording_id=(SELECT recording_id FROM occurrences WHERE id=?))`,
		reason: "mutation planning counts listens across every profile to size the impact of a catalog merge before it runs",
	},
	{
		file:   "internal/db/sqlite/mutation_plan.go",
		table:  "listens",
		stmt:   `SELECT COUNT(*) FROM listens WHERE track_id IN (SELECT id FROM tracks WHERE release_id=?)`,
		reason: "mutation planning counts listens across every profile to size the impact of a catalog merge before it runs",
	},
	{
		file:   "internal/db/sqlite/mutation_plan.go",
		table:  "listens",
		stmt:   `SELECT COUNT(*) FROM listens WHERE track_id IN (SELECT track_id FROM artist_tracks WHERE artist_id=? UNION SELECT occurrence_id FROM occurrence_credits WHERE artist_id=? UNION SELECT id FROM tracks WHERE release_id IN (SELECT release_id FROM artist_releases WHERE artist_id=?))`,
		reason: "mutation planning counts listens across every profile to size the impact of a catalog merge before it runs",
	},

	// Administration: root-only global operations.
	{
		file:   "internal/db/sqlite/sqlite.go",
		table:  "listens",
		stmt:   `DELETE FROM listens`,
		reason: "root-only PurgeAllData wipes the whole database; authorization (ManageServer) sits in admin.PurgeData",
	},
	{
		file:   "internal/db/sqlite/sqlite.go",
		table:  "ingest_events",
		stmt:   `DELETE FROM ingest_events`,
		reason: "root-only PurgeAllData wipes the whole database; authorization (ManageServer) sits in admin.PurgeData",
	},
	{
		file:   "internal/db/sqlite/sqlite.go",
		table:  "ingest_discards",
		stmt:   `DELETE FROM ingest_discards`,
		reason: "root-only PurgeAllData wipes the whole database; authorization (ManageServer) sits in admin.PurgeData",
	},

	// Retention and health routines: global repair, policy and workers.
	{
		file:   "internal/db/sqlite/enrichment_instance_repair.go",
		table:  "descriptive_metadata",
		stmt:   `DELETE FROM descriptive_metadata WHERE id=?`,
		reason: "startup repair of legacy MusicBrainz instances drops only rows its own global scan proved to be exact duplicates, regardless of profile",
	},
	{
		file:   "internal/db/sqlite/enrichment_instance_repair.go",
		table:  "descriptive_metadata",
		stmt:   `UPDATE descriptive_metadata SET source_id=? WHERE id=?`,
		reason: "startup repair of legacy MusicBrainz instances repoints rows its own global scan selected, regardless of profile",
	},
	{
		file:   "internal/db/sqlite/enrichment_instance_repair.go",
		table:  "enrichment_absences",
		stmt:   `UPDATE enrichment_absences SET source_id=? WHERE id=?`,
		reason: "startup repair of legacy MusicBrainz instances repoints rows its own global scan selected, regardless of profile",
	},
	{
		file:   "internal/db/sqlite/enrichment_instance_repair.go",
		table:  "enrichment_absences",
		stmt:   `UPDATE enrichment_absences SET partial=?,mbid=?,group_mbid=? WHERE id=?`,
		reason: "startup repair of legacy MusicBrainz instances merges rows its own global scan proved duplicates, regardless of profile",
	},
	{
		file:   "internal/db/sqlite/enrichment_instance_repair.go",
		table:  "enrichment_absences",
		stmt:   `DELETE FROM enrichment_absences WHERE id=?`,
		reason: "startup repair of legacy MusicBrainz instances drops only rows its own global scan proved to be exact duplicates, regardless of profile",
	},
	{
		file:   "internal/db/sqlite/enrichment_instance_repair.go",
		table:  "metadata_values",
		stmt:   `UPDATE metadata_values SET instance=? WHERE id=?`,
		reason: "startup repair of legacy MusicBrainz instances rewrites rows its own global scan selected, regardless of profile",
	},
	{
		file:   "internal/db/sqlite/enrichment_instance_repair.go",
		table:  "metadata_values",
		stmt:   `UPDATE metadata_values SET observed_at=? WHERE id=?`,
		reason: "startup repair of legacy MusicBrainz instances keeps the earliest observation of rows its own global scan merged, regardless of profile",
	},
	{
		file:   "internal/db/sqlite/enrichment_instance_repair.go",
		table:  "metadata_values",
		stmt:   `DELETE FROM metadata_values WHERE id=?`,
		reason: "startup repair of legacy MusicBrainz instances drops only rows its own global scan proved to be exact duplicates, regardless of profile",
	},
	{
		file:   "internal/db/sqlite/relay_schema.go",
		table:  "relay_destinations",
		stmt:   `UPDATE relay_destinations SET pause_class='transient:dns_resolution_failed:',paused_until=unixepoch()+30 WHERE pause_class LIKE 'policy_blocked:dns_resolution_failed:%'`,
		reason: "startup relay health routine recovers every destination from a legacy pause state, a global policy repair",
	},
	{
		file:   "internal/db/sqlite/relay_schema.go",
		table:  "relay_destinations",
		stmt:   `UPDATE relay_destinations SET awaiting_approval=0 WHERE awaiting_approval=1 AND pause_class IS NOT 'disabled'`,
		reason: "startup relay health routine turns on drafts left by earlier versions on every profile, a global state repair (ISSUE-268)",
	},
	{
		file:   "internal/db/sqlite/relay_schema.go",
		table:  "relay_destinations",
		stmt:   `UPDATE relay_destinations SET pause_class=NULL,paused_until=NULL,config_version=config_version+1 WHERE pause_class='policy_blocked' OR (? AND (pause_class LIKE 'policy_blocked:http_not_allowed:%' OR pause_class='policy_blocked:seed_skipped_non_admin:')) OR (? AND pause_class LIKE 'policy_blocked:private_network_not_allowed:%')`,
		reason: "startup relay health routine lifts policy pauses on every destination whose network policy the server now allows, a global state repair",
	},
	{
		file:   "internal/db/sqlite/enrichment_history.go",
		table:  "relay_destinations",
		stmt:   `SELECT EXISTS(SELECT 1 FROM enrichment_providers WHERE enabled=1 AND available=1 AND (eligibility='configured' OR eligibility='profile-relay' AND EXISTS(SELECT 1 FROM relay_destinations WHERE awaiting_approval=0 AND token<>'' AND url=? AND (pause_class IS NULL OR paused_until<=unixepoch()))))`,
		reason: "site-wide capability probe that gates the worker, while the eligibility recheck under the writer lock filters by profile_id",
	},
	{
		file:   "internal/db/sqlite/enrichment_history.go",
		table:  "ingest_events",
		stmt:   `SELECT EXISTS(SELECT 1 FROM enrichment_jobs j JOIN ingest_events e USING(receipt_id) WHERE j.state='pending' AND e.source_type='enrichment-history')`,
		reason: "site-wide probe asking whether any history job is waiting, which gates the global history worker and reads no profile data",
	},
	{
		file:   "internal/db/sqlite/enrichment.go",
		table:  "ingest_events",
		stmt:   `SELECT receipt_id FROM enrichment_jobs WHERE ((state='found' AND lease='metadata-retry' AND lease_until<=?2 AND attempts<6) OR state='pending' OR (state='working' AND lease_until<=?1) OR (?2>0 AND state IN ('failed','found') AND attempts<6 AND (lease_until IS NULL OR lease_until<=?2) AND EXISTS(SELECT 1 FROM enrichment_provider_runs r WHERE r.receipt_id=enrichment_jobs.receipt_id AND r.state='failed' AND r.finished_at<=?2-CASE WHEN attempts<=1 THEN 60 WHEN attempts=2 THEN 300 WHEN attempts=3 THEN 1800 WHEN attempts=4 THEN 7200 ELSE 43200 END))) AND EXISTS (SELECT 1 FROM ingest_events e WHERE e.receipt_id=enrichment_jobs.receipt_id AND e.source_type<>'enrichment-history') ORDER BY state IN ('failed','found'), rowid LIMIT 1`,
		reason: "global enrichment worker claims jobs by receipt_id (the unique key of ingest_events) and loads the profile only after the claim",
	},
	{
		file:   "internal/db/sqlite/enrichment.go",
		table:  "ingest_events",
		stmt:   `SELECT receipt_id FROM enrichment_jobs WHERE ((state='found' AND lease='metadata-retry' AND lease_until<=?2 AND attempts<6) OR state='pending' OR (state='working' AND lease_until<=?1) OR (?2>0 AND state IN ('failed','found') AND attempts<6 AND (lease_until IS NULL OR lease_until<=?2) AND EXISTS(SELECT 1 FROM enrichment_provider_runs r WHERE r.receipt_id=enrichment_jobs.receipt_id AND r.state='failed' AND r.finished_at<=?2-CASE WHEN attempts<=1 THEN 60 WHEN attempts=2 THEN 300 WHEN attempts=3 THEN 1800 WHEN attempts=4 THEN 7200 ELSE 43200 END))) AND EXISTS (SELECT 1 FROM ingest_events e WHERE e.receipt_id=enrichment_jobs.receipt_id AND e.source_type='enrichment-history') ORDER BY state IN ('failed','found'), rowid LIMIT 1`,
		reason: "global enrichment worker claims jobs by receipt_id (the unique key of ingest_events) and loads the profile only after the claim",
	},
	{
		file:   "internal/db/sqlite/ingest_resolve.go",
		table:  "ingest_events",
		stmt:   `SELECT receipt_id FROM ingest_events INDEXED BY idx_ingest_resolver_queue WHERE parked_at IS NULL AND state IN ('received','retryable') AND coalesce(next_attempt_at,0)<=? AND coalesce(lease_until,0)<=? ORDER BY received_at,receipt_id LIMIT 1`,
		reason: "global resolver queue claims the next due receipt across profiles; the claimed row is revalidated under the writer lock with its profile",
	},
}
