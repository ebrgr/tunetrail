package sqlite

// occurrenceArtistRelations gives each linked artist one contribution per occurrence,
// even when a legacy relation and repeated occurrence credits coexist.
// This is a statement-local expression; it does not change the schema or link artists.
const occurrenceArtistRelations = `(SELECT artist_id,track_id FROM artist_tracks
 UNION SELECT artist_id,occurrence_id AS track_id FROM occurrence_credits WHERE artist_id IS NOT NULL)`

// occurrenceArtistCredits groups one occurrence before looking up its catalog names.
// Point lookups avoid materializing every artist alias for each history row.
const occurrenceArtistCreditLegacy = `WITH credits AS (
 SELECT artist_id,NULL AS name,is_primary,0 AS position FROM artist_tracks WHERE track_id=`

//nolint:gosec // SQL text about artist credits, not a credential
const occurrenceArtistCreditReceived = `
 UNION ALL
 SELECT artist_id,name,position=0,position FROM occurrence_credits WHERE occurrence_id=`

//nolint:gosec // SQL text about artist credits, not a credential
const occurrenceArtistCreditGroups = `
), grouped AS (
 SELECT artist_id,MIN(name) AS received_name,MAX(is_primary) AS is_primary,MIN(position) AS position
 FROM credits GROUP BY artist_id,CASE WHEN artist_id IS NULL THEN name ELSE '' END
), named AS (
 SELECT COALESCE(artist_id,0) AS id,
 COALESCE((SELECT alias FROM artist_aliases WHERE artist_id=grouped.artist_id AND is_primary=1 ORDER BY alias LIMIT 1),received_name) AS name,
 is_primary,position FROM grouped
)`

const occurrenceArtistCreditCTE = occurrenceArtistCreditLegacy + "?" + occurrenceArtistCreditReceived + "?" + occurrenceArtistCreditGroups

// occurrenceArtistCredits is shared by simple credit reads and mutation previews.
const occurrenceArtistCredits = occurrenceArtistCreditCTE + `
SELECT id,name,is_primary FROM named WHERE name IS NOT NULL
ORDER BY is_primary DESC,position,name`

// occurrenceArtistNamesFor restricts both sources before comparing the full credit set.
// occurrence is an internal SQL expression or placeholder, never request text.
func occurrenceArtistNamesFor(occurrence string) string {
	return `(SELECT a.artist_id,n.alias AS name FROM artist_tracks a
 JOIN artist_aliases n ON n.artist_id=a.artist_id AND n.is_primary=1 WHERE a.track_id=` + occurrence + `
 UNION SELECT c.artist_id,COALESCE((SELECT alias FROM artist_aliases
 WHERE artist_id=c.artist_id AND is_primary=1 ORDER BY alias LIMIT 1),c.name)
 FROM occurrence_credits c WHERE c.occurrence_id=` + occurrence + `)`
}

// occurrenceTitles resolves legacy titles by occurrence instead of building the entire title view.
const occurrenceTitles = `(SELECT o.id,COALESCE(o.presented_title,(SELECT alias FROM track_aliases
 WHERE track_id=o.legacy_track_id AND is_primary=1 ORDER BY alias LIMIT 1),'') AS title FROM occurrences o)`
