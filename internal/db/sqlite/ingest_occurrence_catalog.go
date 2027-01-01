package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/google/uuid"
)

type identifiedOccurrenceCredit struct {
	Name string `json:"name"`
	ID   int64  `json:"id"`
}

// occurrenceArtistDeclarations keeps slot alignment in the preferred source list.
func occurrenceArtistDeclarations(snapshot ingest.Snapshot) map[string]uuid.UUID {
	result := make(map[string]uuid.UUID)
	for _, ids := range [][]string{snapshot.ArtistMBIDs, snapshot.MappedArtistMBIDs} {
		if !slices.ContainsFunc(ids, func(id string) bool { return uuidFromSnapshot(id) != uuid.Nil }) {
			continue
		}
		// A compacted historical list cannot establish an artist's position.
		for _, credit := range snapshot.PositionalArtistMappings(ids) {
			if id := uuidFromSnapshot(credit.MBID); id != uuid.Nil {
				result[credit.Name] = id
			}
		}
		break
	}
	return result
}

// fileArtistDeclarations keeps named credits usable when only some have an ID.
func fileArtistDeclarations(snapshot ingest.Snapshot) map[string]uuid.UUID {
	result := make(map[string]uuid.UUID)
	for _, credit := range snapshot.ArtistMbidMappings {
		if id := uuidFromSnapshot(credit.MBID); id != uuid.Nil {
			result[credit.Name] = id
		}
	}
	maps.Copy(result, occurrenceArtistDeclarations(snapshot))
	return result
}

// identifyOccurrenceArtists applies ISSUE-170 before falling back to catalog names.
func identifyOccurrenceArtists(ctx context.Context, tx catalogConn, profile int32, snapshot ingest.Snapshot, fileDeclared bool) (map[string]int64, []string, error) {
	names := observedCredits(snapshot)
	declared := occurrenceArtistDeclarations(snapshot)
	if fileDeclared {
		declared = fileArtistDeclarations(snapshot)
	}
	identified := make(map[string]int64)
	owner := fmt.Sprintf("%s%d", db.ImportedAliasPrefix, profile)
	for _, name := range names {
		id := declared[name]
		if id == uuid.Nil {
			continue
		}
		var first, last, count int64
		err := tx.QueryRowContext(ctx, `SELECT coalesce(min(a.id),0),coalesce(max(a.id),0),count(*)
			FROM artists a WHERE a.musicbrainz_id=? COLLATE NOCASE
			AND (NOT EXISTS (SELECT 1 FROM artist_aliases WHERE artist_id=a.id AND is_primary=1 AND source LIKE 'ProfileImport:%')
				OR EXISTS (SELECT 1 FROM artist_aliases WHERE artist_id=a.id AND is_primary=1 AND (source=? OR source NOT LIKE 'ProfileImport:%')))`,
			id.String(), owner).Scan(&first, &last, &count)
		if err != nil {
			return nil, nil, err
		}
		if count > 1 {
			return nil, []string{"artist:" + strconv.FormatInt(first, 10), "artist:" + strconv.FormatInt(last, 10)}, nil
		}
		if count == 1 {
			identified[name] = first
		}
	}
	// Standalone identity uses only aliases visible to the destination profile.
	if snapshot.Release == "" {
		for _, name := range names {
			if identified[name] != 0 {
				continue
			}
			artist, err := standaloneArtist(ctx, tx, profile, name, "", "", false)
			if err != nil {
				return nil, nil, err
			}
			identified[name] = artist
		}
	}
	return identified, nil, nil
}

// occurrenceCreditJSON keeps artist identity separate from the spelling in a receipt.
func occurrenceCreditJSON(snapshot ingest.Snapshot, identified map[string]int64) ([]byte, error) {
	var credits []identifiedOccurrenceCredit
	for _, name := range observedCredits(snapshot) {
		credits = append(credits, identifiedOccurrenceCredit{Name: name, ID: identified[name]})
	}
	return json.Marshal(credits)
}

// resolveOccurrence ranks complete candidate sets under the same lock used to write.
// Secondary aliases added by a profile import are display and export data.
func resolveOccurrence(ctx context.Context, tx catalogConn, snapshot ingest.Snapshot, proof occurrenceProof) (occurrenceMatch, []string, error) {
	// Release-less presentations are matched without track position or release proof.
	if snapshot.Release == "" {
		return resolveStandaloneOccurrence(ctx, tx, snapshot, proof.artists, proof.profile, proof.titles)
	}
	var match occurrenceMatch
	if proof.evidence != nil && proof.evidence.ReleaseTitleDiffers {
		// Match tracks by the presented metadata when the release title differs.
		snapshot.TrackMBID, snapshot.Recording, snapshot.MappedRecording = "", "", ""
	}
	credits, err := occurrenceCreditJSON(snapshot, proof.artists)
	if err != nil {
		return match, nil, err
	}
	track := snapshot.TrackMBID
	if proof.track != "" {
		track = proof.track
	}
	releases, err := occurrenceReleaseCandidates(ctx, tx, snapshot.Release, string(credits), proof, track)
	if err != nil {
		return match, nil, err
	}
	if len(releases) > 1 {
		for i := range releases {
			releases[i] = "release:" + releases[i]
		}
		return match, releases, nil
	}
	if len(releases) == 1 {
		match.release, err = strconv.ParseInt(releases[0], 10, 64)
		if err != nil {
			return match, nil, err
		}
	}
	declaredID := uuidFromSnapshot(snapshot.Recording, snapshot.MappedRecording)
	if proof.ignoreDeclaredRecording {
		declaredID = uuid.Nil
	}
	declared := declaredID.String()
	if proof.recording != "" {
		declared = proof.recording
	}
	if proof.fileDeclared && declaredID != uuid.Nil {
		err = tx.QueryRowContext(ctx, `SELECT id FROM recordings WHERE musicbrainz_id=?`, declared).Scan(&match.recording)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return match, nil, err
		}
	} else if proof.recording != "" || (declaredID != uuid.Nil && snapshot.MBIDSource == "") {
		err = tx.QueryRowContext(ctx, `SELECT r.id FROM recordings r WHERE r.musicbrainz_id=? AND
			(?<>'' OR (r.mbid_source='validated' AND EXISTS (
				SELECT 1 FROM occurrences o JOIN track_aliases t ON t.track_id=o.id
				WHERE o.recording_id=r.id AND t.alias=? AND (t.is_primary=1 OR t.source NOT LIKE 'ProfileImport:%')
				  AND NOT EXISTS (SELECT 1 FROM json_each(?) c WHERE NOT EXISTS (
				    SELECT 1 FROM artist_tracks at WHERE at.track_id=o.id AND (
						at.artist_id=c.value->>'id' OR (c.value->>'id'=0 AND EXISTS (
							SELECT 1 FROM artist_aliases a WHERE a.artist_id=at.artist_id
							AND a.alias=c.value->>'name' AND (a.is_primary=1 OR a.source NOT LIKE 'ProfileImport:%')))))))))
			`, declared, proof.recording, snapshot.Title, string(credits)).Scan(&match.recording)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return match, nil, err
		}
	}

	rows, err := tx.QueryContext(ctx, `SELECT o.id,o.recording_id,coalesce(o.release_id,0),coalesce(o.track_mbid,''),
		coalesce(r.musicbrainz_id,''),coalesce(o.disc_number,0),coalesce(o.track_number,0),r.mbid_source='validated',
		EXISTS (SELECT 1 FROM track_aliases t WHERE t.track_id=o.id AND t.alias=? AND t.is_primary=1),
		(EXISTS (SELECT 1 FROM track_aliases t WHERE t.track_id=o.id AND t.alias=? AND (t.is_primary=1 OR t.source NOT LIKE 'ProfileImport:%'))
		 OR (o.legacy_track_id IS NULL AND o.presented_title=?))
		AND NOT EXISTS (
		  SELECT 1 FROM json_each(?) c WHERE NOT EXISTS (
		    SELECT 1 FROM artist_tracks t WHERE t.track_id=o.id AND (
				t.artist_id=c.value->>'id' OR (c.value->>'id'=0 AND EXISTS (
					SELECT 1 FROM artist_aliases a WHERE a.artist_id=t.artist_id AND a.alias=c.value->>'name'
					AND (a.is_primary=1 OR a.source NOT LIKE 'ProfileImport:%'))))
		    UNION ALL SELECT 1 FROM occurrence_credits oc WHERE oc.occurrence_id=o.id
				AND (oc.artist_id=c.value->>'id' OR (c.value->>'id'=0 AND oc.name=c.value->>'name'))))
		FROM occurrences o JOIN recordings r ON r.id=o.recording_id
		WHERE o.release_id=? OR o.track_mbid=?
		ORDER BY o.id`, snapshot.Title, snapshot.Title, snapshot.Title, string(credits), match.release, track)
	if err != nil {
		return match, nil, err
	}
	defer rows.Close()
	var tiers [5][]occurrenceMatch
	var textConflicts []string
	for rows.Next() {
		var c occurrenceMatch
		var primary bool
		if err := rows.Scan(&c.id, &c.recording, &c.release, &c.trackMBID, &c.recordingMBID, &c.disc, &c.position, &c.validated, &primary, &c.text); err != nil {
			return match, nil, err
		}
		differentPosition := snapshot.DiscNumber > 0 && c.disc > 0 && snapshot.DiscNumber != c.disc ||
			snapshot.TrackNumber > 0 && c.position > 0 && snapshot.TrackNumber != c.position
		differentRecording := match.recording != 0 && match.recording != c.recording ||
			c.validated && snapshot.MBIDSource == "" && declaredID != uuid.Nil && c.recordingMBID != declared ||
			proof.recording != "" && c.recordingMBID != "" && c.recordingMBID != proof.recording
		byTrack := track != "" && track == c.trackMBID
		byPosition := snapshot.DiscNumber > 0 && snapshot.TrackNumber > 0 && c.disc == snapshot.DiscNumber && c.position == snapshot.TrackNumber
		switch {
		case byTrack:
			if c.release != match.release || differentPosition || differentRecording || !c.text {
				return match, []string{"occurrence:" + strconv.FormatInt(c.id, 10)}, nil
			}
			tiers[0] = append(tiers[0], c)
		case byPosition:
			if differentRecording || (proof.track != "" && c.trackMBID != "" && c.trackMBID != proof.track) || !c.text {
				return match, []string{"occurrence:" + strconv.FormatInt(c.id, 10)}, nil
			}
			tiers[1] = append(tiers[1], c)
		case differentPosition || (proof.track != "" && c.trackMBID != "" && c.trackMBID != proof.track):
			continue
		case match.recording != 0 && match.recording == c.recording:
			tiers[2] = append(tiers[2], c)
		case c.text:
			if differentRecording || (snapshot.TrackMBID != "" && c.trackMBID != "" && snapshot.TrackMBID != c.trackMBID) {
				if len(textConflicts) < 33 {
					textConflicts = append(textConflicts, "occurrence:"+strconv.FormatInt(c.id, 10))
				}
			} else if primary {
				tiers[3] = append(tiers[3], c)
			} else {
				tiers[4] = append(tiers[4], c)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return match, nil, err
	}
	// Primary titles break ties only at the text tier, after ID and position evidence.
	for i, tier := range tiers {
		if i == 3 && len(textConflicts) > 0 {
			return match, textConflicts, nil
		}
		switch len(tier) {
		case 0:
			continue
		case 1:
			// Tiers 0 and 2 come from a track or recording identifier (ISSUE-193).
			chosen := tier[0]
			chosen.identified = i == 0 || i == 2
			return chosen, nil, nil
		default:
			ids := make([]string, 0, min(len(tier), 33))
			for _, candidate := range tier[:min(len(tier), 33)] {
				ids = append(ids, "occurrence:"+strconv.FormatInt(candidate.id, 10))
			}
			return match, ids, nil
		}
	}
	return match, nil, nil
}

// resolveStandaloneOccurrence matches only release-less presentations with exact,
// ordered credits, using linked identities or exact unresolved slots rather than foreign homonyms.
// Common names share occurrences across profiles; imported identities remain scoped.
// Matching occurrences already heard by this profile take precedence.
// A recording MBID supplies no album.
func resolveStandaloneOccurrence(ctx context.Context, tx catalogConn, snapshot ingest.Snapshot, identified map[string]int64, profile int32, titles *standaloneTitles) (occurrenceMatch, []string, error) {
	var match occurrenceMatch
	credits, err := occurrenceCreditJSON(snapshot, identified)
	if err != nil {
		return match, nil, err
	}
	mbid := standaloneRecordingMBID(snapshot)
	if mbid != "" {
		err := tx.QueryRowContext(ctx, `SELECT id FROM recordings WHERE musicbrainz_id=?`, mbid).Scan(&match.recording)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return match, nil, err
		}
	}
	candidate, candidates, err := standaloneCandidates(ctx, tx, string(credits), profile, mbid, match.recording, snapshot.Title, "", titles)
	if err != nil {
		return match, nil, err
	}
	// ISSUE-243: an exact title and credit match outranks a declared MBID whose existing recording
	// has no such presentation, so a corrected occurrence keeps receiving a player's stale
	// declaration. An MBID unknown to the catalog still creates its own recording, so a new
	// version (live, remaster) with the same title is not folded into another recording.
	if mbid != "" && len(candidates) == 0 {
		// Without a recording for the MBID, only an occurrence whose own receipts declared it
		// (one corrected or cleared by an administrator) may take the listen.
		declaredBy := ""
		if match.recording == 0 {
			declaredBy = mbid
		}
		candidate, candidates, err = standaloneCandidates(ctx, tx, string(credits), profile, "", 0, snapshot.Title, declaredBy, titles)
		if err != nil {
			return match, nil, err
		}
	}
	if len(candidates) == 1 {
		return candidate, nil, nil
	}
	return match, candidates, nil
}

// standaloneCandidates lists release-less occurrences presenting the title with the exact ordered
// credits, limited to one recording when mbid is set and, when declaredBy is set, to occurrences
// whose own receipts declared that recording MBID (ISSUE-243). With titles, which only the reconciliation
// preview has, the query checks the songs with that title instead of every song without album (#165).
func standaloneCandidates(ctx context.Context, tx catalogConn, credits string, profile int32, mbid string, recording int64, title, declaredBy string, titles *standaloneTitles) (occurrenceMatch, []string, error) {
	var match occurrenceMatch
	args := []any{credits, profile, title, title, mbid, recording, declaredBy, declaredBy, title, title, profile, profile, profile, profile}
	onlyTitled := ""
	found, ready, err := titles.find(ctx, tx, title)
	if err != nil {
		return match, nil, err
	}
	if ready {
		ids, err := exactTitleIDs(found, title)
		if err != nil || ids == "" {
			return match, nil, err
		}
		onlyTitled = ` AND o.id IN (SELECT value FROM json_each(?))`
		args = append(args, ids)
	}
	//nolint:gosec // the condition is built from constants
	rows, err := tx.QueryContext(ctx, `
		WITH credits AS (SELECT key AS position,value->>'name' AS name,value->>'id' AS artist_id FROM json_each(?))
		SELECT o.id,o.recording_id,EXISTS(SELECT 1 FROM listens own WHERE own.track_id=o.id AND own.profile_id=?) AS heard,
			(o.presented_title IS ? OR EXISTS (
				SELECT 1 FROM track_aliases t WHERE t.track_id=o.id AND t.alias=? AND t.is_primary=1)) AS primary_match
		FROM occurrences o
		WHERE o.release_id IS NULL AND (?='' OR o.recording_id=?)
		  AND (?='' OR EXISTS (SELECT 1 FROM ingest_events e WHERE e.occurrence_id=o.id
		      AND json_extract(e.original_snapshot,'$.recording_mbid')=?))
		  AND (o.presented_title=? OR EXISTS (
		    SELECT 1 FROM track_aliases t WHERE t.track_id=o.id AND t.alias=? AND (t.is_primary=1 OR t.source NOT LIKE 'ProfileImport:%')))
		  AND (SELECT count(*) FROM occurrence_credits oc WHERE oc.occurrence_id=o.id)=(SELECT count(*) FROM credits)
		  AND NOT EXISTS (
		    SELECT 1 FROM credits c WHERE NOT EXISTS (
		      SELECT 1 FROM occurrence_credits oc WHERE oc.occurrence_id=o.id AND oc.position=c.position
		      AND ((c.artist_id<>0 AND oc.artist_id=c.artist_id) OR (oc.artist_id IS NULL AND oc.name=c.name COLLATE BINARY
		        AND (NOT EXISTS (SELECT 1 FROM listens l WHERE l.track_id=o.id AND l.profile_id<>?)
                     OR NOT EXISTS (SELECT 1 FROM artist_aliases a WHERE a.alias=c.name COLLATE BINARY AND a.is_primary=1 AND a.source LIKE 'ProfileImport:%')))
                OR (c.artist_id=0 AND oc.artist_id IS NOT NULL
                    AND (EXISTS (SELECT 1 FROM listens l WHERE l.track_id=o.id AND l.profile_id=?)
                         OR NOT EXISTS (SELECT 1 FROM artist_aliases a WHERE a.artist_id=oc.artist_id AND a.is_primary=1 AND a.source LIKE 'ProfileImport:%'))
                    AND `+standaloneArtistVisible("oc.artist_id", "?")+`
                    AND EXISTS (SELECT 1 FROM artist_aliases a WHERE a.artist_id=oc.artist_id AND a.alias=c.name COLLATE BINARY
                        AND (a.is_primary=1 OR a.source NOT LIKE 'ProfileImport:%')
                        AND (a.source NOT LIKE 'ProfileImport:%' OR a.source='ProfileImport:'||?))))))`+onlyTitled+`
		ORDER BY heard DESC,primary_match DESC,o.id LIMIT 33`, args...)
	if err != nil {
		return match, nil, err
	}
	defer rows.Close()
	var candidate, primaryCandidate occurrenceMatch
	var candidates []string
	var preferOwn bool
	primaryCount := 0
	for rows.Next() {
		var heard, primary bool
		var row occurrenceMatch
		if err := rows.Scan(&row.id, &row.recording, &heard, &primary); err != nil {
			return match, nil, err
		}
		// Own matches are ordered first; rank aliases only within that profile tier.
		if len(candidates) == 0 {
			preferOwn = heard
		}
		if preferOwn && !heard {
			break
		}
		if primary {
			primaryCount++
			primaryCandidate = row
		}
		candidate = row
		candidates = append(candidates, "occurrence:"+strconv.FormatInt(candidate.id, 10))
	}
	if err := rows.Err(); err != nil {
		return match, nil, err
	}
	if primaryCount == 1 {
		return primaryCandidate, []string{"occurrence:" + strconv.FormatInt(primaryCandidate.id, 10)}, nil
	}
	return candidate, candidates, nil
}

// A mapped MBID remains a hint. A source declaration can identify a recording
// without release proof, but retains the schema's unvalidated provenance.
func standaloneRecordingMBID(snapshot ingest.Snapshot) string {
	id := uuidFromSnapshot(snapshot.Recording)
	if id == uuid.Nil {
		return ""
	}
	return id.String()
}

// occurrenceReleaseCandidates prefers known IDs and then a unique primary title.
func occurrenceReleaseCandidates(ctx context.Context, tx catalogConn, title, credits string, proof occurrenceProof, trackMBID string) ([]string, error) {
	if title == "" {
		return nil, nil
	}
	mbid := proof.release
	if proof.fileDeclared && mbid != "" {
		var first, last string
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT coalesce(min(id),0),coalesce(max(id),0),count(*)
			FROM releases WHERE musicbrainz_id=? COLLATE NOCASE`, mbid).Scan(&first, &last, &count); err != nil {
			return nil, err
		}
		switch {
		case count > 1:
			return preferOccurrenceTrackRelease(ctx, tx, []string{first, last}, trackMBID)
		case count == 1:
			return []string{first}, nil
		}
	} else if mbid != "" {
		releases, err := storedOccurrenceRelease(ctx, tx, mbid)
		if len(releases) > 0 || err != nil {
			return releases, err
		}
	}
	// An offline declaration must not split an existing name match with a different ID.
	if proof.fileDeclared {
		mbid = ""
	}
	rows, err := tx.QueryContext(ctx, `SELECT r.id,ra.is_primary FROM release_aliases ra JOIN releases r ON r.id=ra.release_id
		WHERE ra.alias=? AND (ra.is_primary=1 OR ra.source NOT LIKE 'ProfileImport:%') AND (?='' OR r.musicbrainz_id IS NULL)
			AND EXISTS (SELECT 1 FROM json_each(?) c
				JOIN (SELECT release_id,artist_id FROM artist_releases
					UNION ALL SELECT t.release_id,at.artist_id FROM tracks t JOIN artist_tracks at ON at.track_id=t.id) credit
				ON credit.release_id=r.id
				WHERE credit.artist_id=c.value->>'id' OR (c.value->>'id'=0 AND EXISTS (
					SELECT 1 FROM artist_aliases a WHERE a.artist_id=credit.artist_id AND a.alias=c.value->>'name'
						AND (a.is_primary=1 OR a.source NOT LIKE 'ProfileImport:%'))))
		ORDER BY ra.is_primary DESC,r.id`, title, mbid, credits)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var releases []string
	primaryCount := 0
	for rows.Next() {
		var id string
		var primary bool
		if err := rows.Scan(&id, &primary); err != nil {
			return nil, err
		}
		if primary {
			primaryCount++
		}
		releases = append(releases, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// A verified redirect can reuse an existing album after the submitted name misses.
	if evidence := proof.evidence; len(releases) == 0 && proof.release == "" &&
		evidence != nil && evidence.ReleaseTitleDiffers && evidence.ReleaseReturned != evidence.ReleaseRequested {
		return storedOccurrenceRelease(ctx, tx, evidence.ReleaseReturned)
	}
	releases, err = preferOccurrenceTrackRelease(ctx, tx, releases, trackMBID)
	if err != nil {
		return nil, err
	}
	if primaryCount == 1 {
		return releases[:1], nil
	}
	return releases, nil
}

// storedOccurrenceRelease only returns a release already present under the given MBID.
func storedOccurrenceRelease(ctx context.Context, tx catalogConn, mbid string) ([]string, error) {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM releases WHERE musicbrainz_id=?`, mbid).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return []string{id}, nil
}

// preferOccurrenceTrackRelease lets a stored release-track identity resolve a release tie.
func preferOccurrenceTrackRelease(ctx context.Context, tx catalogConn, releases []string, trackMBID string) ([]string, error) {
	if len(releases) < 2 || trackMBID == "" {
		return releases, nil
	}
	var release string
	err := tx.QueryRowContext(ctx, `SELECT coalesce(release_id,0) FROM occurrences WHERE track_mbid=?`, trackMBID).Scan(&release)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if slices.Contains(releases, release) {
		return []string{release}, nil
	}
	return releases, nil
}

// createOccurrence installs presentation and the compatibility bridge before linking a listen.
func createOccurrence(ctx context.Context, tx *sql.Conn, snapshot ingest.Snapshot, proof occurrenceProof, match occurrenceMatch) (occurrenceMatch, error) {
	if snapshot.Release == "" {
		// The legacy writer falls back to the track title as the album name.
		// Keep the same listen count with a NULL release, which readers expose as
		// unknown and the archive preserves. Inbox completeness uses the snapshot.
		if match.recording == 0 {
			err := tx.QueryRowContext(ctx, `INSERT INTO recordings(musicbrainz_id) VALUES(nullif(?,'')) RETURNING id`, standaloneRecordingMBID(snapshot)).Scan(&match.recording)
			if err != nil {
				return match, err
			}
		}
		err := tx.QueryRowContext(ctx, `INSERT INTO occurrences(recording_id,presented_title,disc_number,track_number)
			VALUES(?,?,nullif(?,0),nullif(?,0)) RETURNING id`, match.recording, snapshot.Title, snapshot.DiscNumber, snapshot.TrackNumber).Scan(&match.id)
		if err != nil {
			return match, err
		}
		// Unknown exact names create artists; homonyms keep the received name without a link.
		for position, name := range observedCredits(snapshot) {
			artist := proof.artists[name]
			if artist == 0 {
				artist, err = standaloneArtist(ctx, tx, proof.profile, name, proof.aliasSource, snapshot.NativeArtistImages[name], true)
				if err != nil {
					return match, err
				}
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO occurrence_credits(occurrence_id,position,name,artist_id)
				VALUES(?,?,?,nullif(?,0))`, match.id, position, name, artist); err != nil {
				return match, err
			}
		}
		return match, nil
	}
	artists, err := ensureOccurrenceArtists(ctx, tx, observedCredits(snapshot), proof.artists, proof.aliasSource, snapshot.NativeArtistImages)
	if err != nil {
		return match, err
	}
	if match.release == 0 {
		err = tx.QueryRowContext(ctx, `INSERT INTO releases(musicbrainz_id,image,image_source,various_artists)
			VALUES(nullif(?,''),?,nullif(?,''),?) RETURNING id`,
			proof.release, nativeImageID(snapshot.NativeReleaseImage), snapshot.NativeReleaseImage, snapshot.NativeVariousArtists).Scan(&match.release)
		if err != nil {
			return match, err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO release_aliases VALUES(?,?,?,1)`, match.release, snapshot.Release, proof.aliasSource); err != nil {
			return match, err
		}
		for i, id := range artists {
			if _, err = tx.ExecContext(ctx, `INSERT INTO artist_releases VALUES(?,?,?)`, id, match.release, i == 0); err != nil {
				return match, err
			}
		}
	}
	var primaryMBID any
	if match.recording == 0 {
		if proof.recording != "" {
			primaryMBID = proof.recording
		} else if proof.fileDeclared {
			if declared := uuidFromSnapshot(snapshot.Recording, snapshot.MappedRecording); declared != uuid.Nil {
				primaryMBID = declared.String()
			}
		}
	}
	if err = tx.QueryRowContext(ctx, insertBridgedTrackSQL, primaryMBID, match.release, snapshot.DurationMS/1000).Scan(&match.id); err != nil {
		return match, fmt.Errorf("insert occurrence bridge: %w", err)
	}
	if match.recording != 0 {
		if err = attachBridgedRecording(ctx, tx, match.id, match.recording); err != nil {
			return match, err
		}
	} else if err = tx.QueryRowContext(ctx, `SELECT recording_id FROM occurrences WHERE id=?`, match.id).Scan(&match.recording); err != nil {
		return match, err
	}
	if proof.recording != "" {
		// R1 (ISSUE-243): siblings that are not this track leave before the promotion.
		credits, err := occurrenceCreditJSON(snapshot, proof.artists)
		if err != nil {
			return match, err
		}
		if err = separateUnprovenSiblings(ctx, tx, match.recording, match.id, proof.recording, snapshot.Title, credits); err != nil {
			return match, err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE recordings SET mbid_source='validated' WHERE id=? AND musicbrainz_id=?`, match.recording, proof.recording); err != nil {
			return match, err
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE occurrences SET track_mbid=nullif(?,''),disc_number=nullif(?,0),track_number=nullif(?,0) WHERE id=?`,
		proof.track, snapshot.DiscNumber, snapshot.TrackNumber, match.id); err != nil {
		return match, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO track_aliases VALUES(?,?,?,1)`, match.id, snapshot.Title, proof.aliasSource); err != nil {
		return match, err
	}
	for i, id := range artists {
		if _, err = tx.ExecContext(ctx, `INSERT INTO artist_tracks VALUES(?,?,?)`, id, match.id, i == 0); err != nil {
			return match, err
		}
	}
	return match, nil
}

// occurrenceCreditConflicts keeps new associations from picking a homonymous artist by row order.
func occurrenceCreditConflicts(ctx context.Context, tx catalogConn, names []string) ([]string, error) {
	credits, err := json.Marshal(names)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `WITH ambiguous AS (
		SELECT a.alias FROM artist_aliases a JOIN json_each(?) c ON a.alias=c.value COLLATE BINARY
		WHERE a.is_primary=1 OR a.source NOT LIKE 'ProfileImport:%'
		GROUP BY a.alias HAVING count(DISTINCT a.artist_id)>1
	) SELECT DISTINCT a.artist_id FROM artist_aliases a JOIN ambiguous b USING(alias)
	WHERE a.is_primary=1 OR a.source NOT LIKE 'ProfileImport:%'
	ORDER BY a.artist_id`, string(credits))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, "artist:"+strconv.FormatInt(id, 10))
		if len(ids) == 33 {
			break
		}
	}
	return ids, rows.Err()
}

// ensureOccurrenceArtists reuses exact known names and keeps the observed order.
func ensureOccurrenceArtists(ctx context.Context, tx *sql.Conn, names []string, identified map[string]int64, aliasSource string, images map[string]string) ([]int64, error) {
	var result []int64
	for _, name := range names {
		if id := identified[name]; id != 0 {
			if !slices.Contains(result, id) {
				result = append(result, id)
			}
			continue
		}
		var id int64
		var matches int
		err := tx.QueryRowContext(ctx, `SELECT coalesce(min(artist_id),0),count(DISTINCT artist_id)
			FROM artist_aliases WHERE alias=? COLLATE BINARY AND (is_primary=1 OR source NOT LIKE 'ProfileImport:%')`, name).Scan(&id, &matches)
		if err != nil {
			return nil, err
		}
		// The receipt resolver routes homonyms to pending_identity before
		// creation under the same writer lock. Reject any ambiguous write here too.
		if matches > 1 {
			return nil, fmt.Errorf("ambiguous occurrence artist alias %q", name)
		}
		if matches == 0 {
			if err = tx.QueryRowContext(ctx, `INSERT INTO artists(image,image_source) VALUES(?,nullif(?,'')) RETURNING id`, nativeImageID(images[name]), images[name]).Scan(&id); err != nil {
				return nil, err
			}
			if _, err = tx.ExecContext(ctx, `INSERT INTO artist_aliases VALUES(?,?,?,1)`, id, name, aliasSource); err != nil {
				return nil, err
			}
		}
		// Distinct aliases can resolve to the same artist; the first credit stays primary.
		if !slices.Contains(result, id) {
			result = append(result, id)
		}
	}
	return result, nil
}

// bindFileMBIDs attaches offline declarations without overwriting catalog identity.
func bindFileMBIDs(ctx context.Context, tx *sql.Conn, snapshot ingest.Snapshot, match occurrenceMatch, proof occurrenceProof) (int, error) {
	conflicts := 0
	if proof.release != "" && match.release != 0 {
		var current string
		if err := tx.QueryRowContext(ctx, `SELECT coalesce(musicbrainz_id,'') FROM releases WHERE id=?`, match.release).Scan(&current); err != nil {
			return 0, err
		}
		switch {
		case current == "":
			if _, err := tx.ExecContext(ctx, `UPDATE releases SET musicbrainz_id=? WHERE id=?`, proof.release, match.release); err != nil {
				return 0, err
			}
		case !strings.EqualFold(current, proof.release):
			conflicts++
		}
	}
	for name, declaration := range fileArtistDeclarations(snapshot) {
		var artist int64
		var current string
		err := tx.QueryRowContext(ctx, `SELECT a.id,coalesce(a.musicbrainz_id,'') FROM artists a
			WHERE a.id=? OR (EXISTS(SELECT 1 FROM artist_aliases WHERE artist_id=a.id AND alias=?)
			AND (EXISTS(SELECT 1 FROM artist_tracks WHERE artist_id=a.id AND track_id=?)
			OR EXISTS(SELECT 1 FROM occurrence_credits WHERE artist_id=a.id AND occurrence_id=?)))`,
			proof.artists[name], name, match.id, match.id).Scan(&artist, &current)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return 0, err
		}
		switch {
		case current == "":
			result, err := tx.ExecContext(ctx, `UPDATE artists SET musicbrainz_id=? WHERE id=?
				AND NOT EXISTS(SELECT 1 FROM artists WHERE musicbrainz_id=? COLLATE NOCASE)`, declaration.String(), artist, declaration.String())
			if err != nil {
				return 0, err
			}
			changed, err := result.RowsAffected()
			if err != nil {
				return 0, err
			}
			if changed == 0 {
				conflicts++
			}
		case !strings.EqualFold(current, declaration.String()):
			conflicts++
		}
	}
	return conflicts, nil
}

// nativeImageID registers a lazy image reference without issuing a network request.
func nativeImageID(source string) any {
	if source == "" {
		return nil
	}
	return uuid.NewString()
}
