package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/google/uuid"
)

const occurrenceRuleVersion = "occurrence-v1"

type occurrenceReleaseCache struct {
	mu       sync.Mutex
	releases map[uuid.UUID]cachedOccurrenceRelease
}

type cachedOccurrenceRelease struct {
	expires time.Time
	release *mbz.MusicBrainzRelease
}

// occurrenceReleaseLookup shares successful release evidence across receipts.
func (c *occurrenceReleaseCache) occurrenceReleaseLookup(ctx context.Context, id uuid.UUID, lookup func(context.Context, uuid.UUID) (*mbz.MusicBrainzRelease, error)) (*mbz.MusicBrainzRelease, error) {
	c.mu.Lock()
	entry, ok := c.releases[id]
	c.mu.Unlock()
	if ok && time.Now().Before(entry.expires) {
		return entry.release, nil
	}
	release, err := lookup(ctx, id)
	if err != nil || release == nil {
		return release, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.releases == nil || len(c.releases) >= 256 {
		c.releases = make(map[uuid.UUID]cachedOccurrenceRelease)
	}
	c.releases[id] = cachedOccurrenceRelease{expires: time.Now().Add(10 * time.Minute), release: release}
	return release, nil
}

type occurrenceProof struct {
	strictReconciliation              bool
	profile                           int32
	aliasSource                       string
	fileDeclared                      bool
	artists                           map[string]int64
	release, recording, track         string
	conflict, ignoreDeclaredRecording bool
	evidence                          *occurrenceMBEvidence
}

type occurrenceMBEvidence struct {
	ReleaseRequested     string `json:"release_requested"`
	ReleaseReturned      string `json:"release_returned"`
	ReleaseTitle         string `json:"release_title"`
	DeclaredReleaseTitle string `json:"declared_release_title"`
	ReleaseTitleDiffers  bool   `json:"release_title_differs,omitempty"`
	RecordingDeclared    string `json:"recording_declared,omitempty"`
	RecordingReturned    string `json:"recording_returned,omitempty"`
	TrackRecording       string `json:"track_recording,omitempty"`
	TrackDeclared        string `json:"track_declared,omitempty"`
	TrackReturned        string `json:"track_returned,omitempty"`
	TrackTitle           string `json:"track_title,omitempty"`
}

type occurrenceMatch struct {
	id, recording, release   int64
	trackMBID, recordingMBID string
	disc, position           int
	text, validated          bool
	// identified reports a match chosen by a track or recording identifier (ISSUE-193).
	identified bool
}

// verifyOccurrence checks release-track membership before acquiring the SQLite writer.
func verifyOccurrence(ctx context.Context, snapshot ingest.Snapshot, client mbz.MusicBrainzCaller, caches ...*occurrenceReleaseCache) occurrenceProof {
	releaseID := uuidFromSnapshot(snapshot.ReleaseMBID, snapshot.MappedReleaseMBID)
	if client == nil || releaseID == uuid.Nil || snapshot.Release == "" {
		return occurrenceProof{}
	}
	getRelease := client.GetRelease
	if lookup, ok := client.(interface {
		GetReleaseTracks(context.Context, uuid.UUID) (*mbz.MusicBrainzRelease, error)
	}); ok {
		getRelease = lookup.GetReleaseTracks
	}
	var release *mbz.MusicBrainzRelease
	var err error
	if len(caches) > 0 {
		release, err = caches[0].occurrenceReleaseLookup(ctx, releaseID, getRelease)
	} else {
		release, err = getRelease(ctx, releaseID)
	}
	if err != nil || release == nil {
		return occurrenceProof{}
	}
	canonicalRelease := uuidFromSnapshot(release.ID)
	if canonicalRelease == uuid.Nil {
		return occurrenceProof{}
	}
	evidence := &occurrenceMBEvidence{
		ReleaseRequested: releaseID.String(), ReleaseReturned: canonicalRelease.String(),
		ReleaseTitle: release.Title, DeclaredReleaseTitle: snapshot.Release, TrackDeclared: snapshot.TrackMBID,
	}
	if release.Title != snapshot.Release {
		// Compare the presented title first and retain the redirect as fallback evidence.
		evidence.ReleaseTitleDiffers = true
		return occurrenceProof{evidence: evidence}
	}
	proof := occurrenceProof{release: canonicalRelease.String()}

	var matches []mbz.MusicBrainzReleaseTrack
	for _, medium := range release.Media {
		for _, track := range medium.Tracks {
			if snapshot.DiscNumber > 0 && snapshot.DiscNumber != medium.Position ||
				snapshot.TrackNumber > 0 && snapshot.TrackNumber != track.Position ||
				snapshot.TrackMBID != "" && snapshot.TrackMBID != track.ID {
				continue
			}
			if track.Title == snapshot.Title {
				matches = append(matches, track)
			}
		}
	}
	if len(matches) == 1 {
		track := matches[0]
		declared := uuidFromSnapshot(snapshot.Recording, snapshot.MappedRecording)
		recording := uuidFromSnapshot(track.Recording.ID)
		if snapshot.MBIDSource == "" && declared != uuid.Nil && recording != uuid.Nil && declared != recording {
			evidence.RecordingDeclared, evidence.TrackRecording = declared.String(), recording.String()
			evidence.TrackReturned, evidence.TrackTitle = track.ID, track.Title
			found, err := client.GetTrack(ctx, declared)
			if err != nil || found == nil || uuidFromSnapshot(found.ID) == uuid.Nil {
				// A failed canonical lookup provides no evidence against the declaration.
				return occurrenceProof{ignoreDeclaredRecording: true}
			}
			resolved := uuidFromSnapshot(found.ID)
			evidence.RecordingReturned = resolved.String()
			if resolved != recording {
				return occurrenceProof{conflict: true, evidence: evidence}
			}
		}

		if uuidFromSnapshot(track.Recording.ID) != uuid.Nil {
			proof.recording = track.Recording.ID
		}
		if uuidFromSnapshot(track.ID) != uuid.Nil {
			proof.track = track.ID
		}
	}
	return proof
}

// verifyReceipt checks identifiers against the received text and, for a corrected receipt, also against
// the corrected text. A correction can add proof and never removes what the received text proves (ISSUE-193).
func verifyReceipt(ctx context.Context, r claimedReceipt, client mbz.MusicBrainzCaller, cache *occurrenceReleaseCache) occurrenceProof {
	if r.received == nil {
		return verifyOccurrence(ctx, r.snapshot, client, cache)
	}
	proof := verifyOccurrence(ctx, *r.received, client, cache)
	if proof.conflict || proof.recording != "" {
		return proof
	}
	corrected := verifyOccurrence(ctx, r.snapshot, client, cache)
	if !corrected.conflict && corrected.release != "" && (proof.release == "" || corrected.recording != "") {
		// A declaration that failed its canonical lookup stays ignored.
		corrected.ignoreDeclaredRecording = corrected.ignoreDeclaredRecording || proof.ignoreDeclaredRecording
		return corrected
	}
	return proof
}

// occurrenceIdentity is the catalog association of one version of a receipt's text.
type occurrenceIdentity struct {
	// textCredits are resolved under the writer lock and reused when creating the occurrence.
	textCredits []string
	proof       occurrenceProof
	match       occurrenceMatch
	// reason leaves the receipt pending identification, with the competing entries.
	reason    string
	conflicts []string
	// folded is the snapshot rewritten to the catalog's existing spellings by the casefold-v1
	// second pass; nil when the exact pass decided (ISSUE-136).
	folded *ingest.Snapshot
}

// identifyOccurrence decides which catalog entry a snapshot belongs to, without writing. The resolver
// and the rule preview share it (ISSUE-193). When the exact pass would create a new occurrence, the
// case-insensitive second pass may join existing entities instead (ISSUE-136).
func identifyOccurrence(ctx context.Context, tx *sql.Conn, snapshot ingest.Snapshot, proof occurrenceProof) (occurrenceIdentity, error) {
	credits, err := featuredReceiptCredits(ctx, tx, snapshot, proof.profile)
	if err != nil {
		return occurrenceIdentity{}, err
	}
	if len(credits) > 0 {
		snapshot.ArtistNames = credits
	}
	result, err := identifyExactOccurrence(ctx, tx, snapshot, proof)
	if err == nil && result.reason == "" && result.match.id == 0 {
		result, err = foldOccurrence(ctx, tx, snapshot, proof, result)
	}
	result.textCredits = credits
	return result, err
}

// featuredReceiptCredits shares text parsing with live playback and leaves
// explicit name lists and valid artist declarations in their original slots.
func featuredReceiptCredits(ctx context.Context, tx *sql.Conn, snapshot ingest.Snapshot, profile int32) ([]string, error) {
	if len(snapshot.ArtistNames) > 0 {
		return nil, nil
	}
	for _, ids := range [][]string{snapshot.ArtistMBIDs, snapshot.MappedArtistMBIDs} {
		if slices.ContainsFunc(ids, func(id string) bool { return uuidFromSnapshot(id) != uuid.Nil }) {
			return nil, nil
		}
	}
	for _, mapping := range snapshot.ArtistMbidMappings {
		if uuidFromSnapshot(mapping.MBID) != uuid.Nil {
			return nil, nil
		}
	}
	return ingest.ParseFeaturedArtists(snapshot.Artist, snapshot.Title, cfg.ArtistSeparators(), func(names []string) (map[string]bool, error) {
		return knownFeaturedArtists(ctx, tx, profile, names)
	})
}

// identifyExactOccurrence matches spellings exactly.
func identifyExactOccurrence(ctx context.Context, tx *sql.Conn, snapshot ingest.Snapshot, proof occurrenceProof) (occurrenceIdentity, error) {
	result := occurrenceIdentity{proof: proof}
	artists, artistConflicts, err := identifyOccurrenceArtists(ctx, tx, proof.profile, snapshot, proof.fileDeclared)
	if err != nil {
		return result, err
	}
	result.proof.artists = artists
	if len(artistConflicts) != 0 {
		result.reason, result.conflicts = "ambiguous_artist_mbid", artistConflicts
		return result, nil
	}
	// Release-less listens use the usual duplicate decision and relay transaction.
	match, conflicts, err := resolveOccurrence(ctx, tx, snapshot, result.proof)
	if err != nil {
		return result, err
	}
	if len(conflicts) > 0 {
		result.reason, result.conflicts = "ambiguous_occurrence", conflicts
		return result, nil
	}
	result.match = match
	// Bridged tracks need catalog artists. Standalone credits can keep
	// the observed name without a link when the alias is ambiguous.
	if match.id == 0 && snapshot.Release != "" {
		names := observedCredits(snapshot)
		names = slices.DeleteFunc(names, func(name string) bool { return artists[name] != 0 })
		conflicts, err := occurrenceCreditConflicts(ctx, tx, names)
		if err != nil {
			return result, err
		}
		if len(conflicts) > 0 {
			result.match, result.reason, result.conflicts = occurrenceMatch{}, "ambiguous_artist_credit", conflicts
		}
	}
	return result, nil
}

// identifyReceipt associates the corrected text, and goes back to the received text when the correction
// would leave the receipt pending identification, or would miss the recording that its identifiers name
// (ISSUE-193). The boolean reports that the received text was chosen.
func identifyReceipt(ctx context.Context, tx *sql.Conn, r claimedReceipt, proof occurrenceProof) (occurrenceIdentity, bool, error) {
	chosen, err := identifyOccurrence(ctx, tx, r.snapshot, proof)
	if err != nil || r.received == nil {
		return chosen, false, err
	}
	received, err := identifyOccurrence(ctx, tx, *r.received, proof)
	if err != nil {
		return chosen, false, err
	}
	if chosen.reason != "" || received.reason == "" && received.match.identified && received.match.recording != chosen.match.recording {
		return received, true, nil
	}
	return chosen, false, nil
}

// occurrenceOrigin maps the persisted adapter, never the supplied client name.
func occurrenceOrigin(r claimedReceipt) string {
	if r.source == ingest.ShadowSourceListenBrainz && r.format == "" {
		return "listenbrainz_api"
	}
	if r.source != ingest.ShadowSourceFile {
		return ""
	}
	switch r.format {
	case "lastfm", "spotify", "maloja", "listenbrainz":
		return r.format + "_import"
	case "koito":
		return "native_import"
	default:
		return ""
	}
}

// finishOccurrence revalidates ownership before making any catalog writes.
// A recheck must still have the same ambiguous decision and must resolve to an existing album.
func (s *Sqlite) finishOccurrence(ctx context.Context, r claimedReceipt, proof occurrenceProof) error {
	return s.withIngestWriter(ctx, func(tx *sql.Conn) error {
		var precision, admissionReason string
		review, err := ingestReviewEnabled(ctx, tx, r.profile)
		// Historical reconciliation never auto-accepts a newly ambiguous candidate.
		review = review || r.snapshot.Reconciliation
		if err != nil {
			return err
		}
		err = tx.QueryRowContext(ctx, `SELECT e.time_precision,coalesce(json_extract(e.reason_codes,'$[0]'),'')
			FROM ingest_events e JOIN listening_profiles p ON p.id=e.profile_id
			WHERE e.receipt_id=? AND e.profile_id=?
			  AND e.resolution_version=? AND e.work_version=?
			  AND ((NOT ? AND e.state IN ('received','retryable') AND e.lease_owner=? AND e.lease_until>?)
			    OR (? AND `+ambiguousIdentityReceipt+`))`,
			r.id, r.profile, r.version, r.work, r.recheck, r.lease, s.ingestNow().Unix(), r.recheck).Scan(&precision, &admissionReason)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		origin := occurrenceOrigin(r)
		if proof.conflict {
			if r.recheck {
				return nil
			}
			return writeOccurrenceDecision(ctx, tx, r, occurrenceMatch{}, "pending_identity", "contradictory_musicbrainz_identity", precision, nil, "", proof.evidence)
		}
		if origin == "" || strings.TrimSpace(r.snapshot.Title) == "" || len(observedCredits(r.snapshot)) == 0 || r.snapshot.DiscNumber < 0 || r.snapshot.TrackNumber < 0 {
			if r.recheck {
				return nil
			}
			return writeOccurrenceDecision(ctx, tx, r, occurrenceMatch{}, "pending_identity", "unresolved_identity", precision, nil, "", proof.evidence)
		}
		if admissionReason == "client_batch_conflict" {
			return writeOccurrenceDecision(ctx, tx, r, occurrenceMatch{}, "pending_duplicate", admissionReason, precision, nil, "", proof.evidence)
		}
		proof.profile = r.profile
		proof.aliasSource = "Canonical"
		if r.snapshot.OwnerImport && proof.fileDeclared {
			proof.aliasSource = fmt.Sprintf("%s%d", db.ImportedAliasPrefix, r.profile)
		}
		identity, receivedUsed, err := identifyReceipt(ctx, tx, r, proof)
		if err != nil {
			return err
		}
		if r.recheck && (identity.reason != "" || identity.match.release == 0) {
			// A track may be created in the matched album. A tie or missing album keeps the original review.
			return nil
		}
		if receivedUsed || (r.recheck && r.received != nil) {
			if _, err := tx.ExecContext(ctx, `UPDATE ingest_normalizations SET received_used=? WHERE receipt_id=?`, receivedUsed, r.id); err != nil {
				return err
			}
		}
		if receivedUsed {
			// Everything after this point, metadata lookups included, reads the received text (ISSUE-193).
			r.snapshot = *r.received
		}
		if identity.reason != "" {
			return writeOccurrenceDecision(ctx, tx, r, occurrenceMatch{}, "pending_identity", identity.reason, precision, identity.conflicts, "", proof.evidence)
		}
		// Parsed credits affect catalog association while original_snapshot preserves the received text.
		if len(identity.textCredits) > 0 {
			r.snapshot.ArtistNames = identity.textCredits
		}
		if identity.folded != nil {
			// ISSUE-136: the catalog writes use the existing spellings; original_snapshot keeps the received one.
			r.snapshot, r.caseFolded = *identity.folded, true
		}
		proof, match := identity.proof, identity.match
		if proof.fileDeclared && match.id != 0 {
			r.ignoredMBIDConflicts, err = bindFileMBIDs(ctx, tx, r.snapshot, match, proof)
			if err != nil {
				return err
			}
		}
		// Explicit aliases belong to the identified catalog entity even if the delivery
		// still needs a separate duplicate decision.
		nativeAliases := r.snapshot.NativeAliases
		if origin == "native_import" && nativeAliases != nil && match.id != 0 {
			r.ignoredAliasConflicts, err = saveNativeOccurrenceAliases(ctx, tx, r.profile, match, nativeAliases)
			if err != nil {
				return err
			}
			nativeAliases = nil
		}
		// An exact repeat stays a single listen even when candidate review is disabled.
		candidates, exact, err := occurrenceListenCandidates(ctx, tx, r, match.id, "")
		if err != nil {
			return err
		}
		reason := "distinct_occurrence_event"
		if len(candidates) > 0 {
			if review {
				reason = "ambiguous_time_candidate"
				if exact != "" {
					reason = "legacy_identity_collision"
				}
				return writeOccurrenceDecision(ctx, tx, r, match, "pending_duplicate", reason, precision, candidates, "", proof.evidence)
			}
			reason = "review_deferred"
			if exact != "" {
				if err := writeOccurrenceDecision(ctx, tx, r, match, "duplicate", reason, precision, candidates, exact, proof.evidence); err != nil {
					return err
				}
				// A duplicate receipt can contain different source metadata for the same listen.
				return s.enqueueListenBrainzEnrichment(ctx, tx, r.id)
			}
		}
		if match.id == 0 {
			match, err = createOccurrence(ctx, tx, r.snapshot, proof, match)
			if err != nil {
				return err
			}
			if proof.fileDeclared {
				r.ignoredMBIDConflicts, err = bindFileMBIDs(ctx, tx, r.snapshot, match, proof)
				if err != nil {
					return err
				}
			}
		} else if r.snapshot.Release == "" {
			// Reusing an old unresolved occurrence must also create truly unknown artists.
			if err := createUnknownStandaloneCredits(ctx, tx, match.id, proof, r.snapshot.NativeArtistImages); err != nil {
				return err
			}
			if proof.fileDeclared {
				r.ignoredMBIDConflicts, err = bindFileMBIDs(ctx, tx, r.snapshot, match, proof)
				if err != nil {
					return err
				}
			}
		} else if proof.recording != "" {
			// Only independent proof can promote a provisional recording or add a track MBID.
			// R1 (ISSUE-243): siblings that are not this track leave before the promotion.
			credits, err := occurrenceCreditJSON(r.snapshot, proof.artists)
			if err != nil {
				return err
			}
			if err := separateUnprovenSiblings(ctx, tx, match.recording, match.id, proof.recording, r.snapshot.Title, credits); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE recordings SET musicbrainz_id=?,mbid_source='validated'
				WHERE id=? AND (musicbrainz_id IS NULL OR musicbrainz_id=?)`, proof.recording, match.recording, proof.recording); err != nil {
				return err
			}
			if proof.track != "" && match.trackMBID == "" {
				if _, err := tx.ExecContext(ctx, `UPDATE occurrences SET track_mbid=? WHERE id=?`, proof.track, match.id); err != nil {
					return err
				}
			}
		}
		if origin == "native_import" && nativeAliases != nil {
			r.ignoredAliasConflicts, err = saveNativeOccurrenceAliases(ctx, tx, r.profile, match, nativeAliases)
			if err != nil {
				return err
			}
		}
		// Keep the observed spelling as profile import data when it has no other owner.
		for name, artist := range proof.artists {
			if _, err := tx.ExecContext(ctx, `INSERT INTO artist_aliases(artist_id,alias,source,is_primary)
				SELECT ?,?,?,0 WHERE NOT EXISTS(SELECT 1 FROM artist_aliases WHERE alias=?)
				AND (EXISTS(SELECT 1 FROM artist_tracks WHERE track_id=? AND artist_id=?)
				  OR EXISTS(SELECT 1 FROM occurrence_credits WHERE occurrence_id=? AND artist_id=?))`,
				artist, name, fmt.Sprintf("ProfileImport:%d", r.profile), name, match.id, artist, match.id, artist); err != nil {
				return err
			}
		}
		event := uuid.NewString()
		// Bound the measured time using the resolved catalog track.
		if _, err := tx.ExecContext(ctx, `INSERT INTO listens(profile_id,track_id,listened_at,client,event_id,origin,duration_played)
			VALUES(?,?,?,?,?,?,`+boundedPlayedSeconds+`)`,
			r.profile, match.id, r.unix, r.client, event, origin, r.snapshot.DurationPlayed, match.id); err != nil {
			return fmt.Errorf("write occurrence listen: %w", err)
		}
		// Persist the acceptance before creating its relay intent.
		if err := writeOccurrenceDecision(ctx, tx, r, match, "accepted", reason, precision, candidates, event, proof.evidence); err != nil {
			return err
		}
		// A completed player receipt can need ListenBrainz even with Subsonic disabled.
		if err := s.enqueueListenBrainzEnrichment(ctx, tx, r.id); err != nil {
			return err
		}
		return insertRelayIntent(ctx, tx, r, event, time.Now().Unix())
	})
}

// The result of a normal acceptance. Migration 029 derives these literals for an accepted receipt
// that stores none, so they describe the schema and must not follow a later rule change (ISSUE-204).
const (
	derivedAcceptedReason = "distinct_occurrence_event"
	derivedAcceptedRule   = "occurrence-v1"
)

// writeOccurrenceDecision persists the final state. A receipt that is not accepted also gets its
// automatic revision in the same transaction. Rechecks hold the writer lock without a lease.
func writeOccurrenceDecision(ctx context.Context, tx *sql.Conn, r claimedReceipt, match occurrenceMatch, state, reason, precision string, candidates []string, event string, mbEvidence *occurrenceMBEvidence) error {
	status, decision := "pending", "review"
	now := time.Now().Unix()
	switch {
	case state == "accepted":
		status, decision = "resolved", "different"
	case state == "duplicate":
		status, decision = "resolved", "same"
	case state == "pending_duplicate" && match.id != 0:
		status = "resolved"
	}
	evidence, err := json.Marshal(struct {
		Candidates            []string              `json:"candidates,omitempty"`
		Precision             string                `json:"precision"`
		Truncated             bool                  `json:"truncated,omitempty"`
		MusicBrainz           *occurrenceMBEvidence `json:"musicbrainz,omitempty"`
		IgnoredAliasConflicts int                   `json:"ignored_alias_conflicts,omitempty"`
		IgnoredMBIDConflicts  int                   `json:"ignored_mbid_conflicts,omitempty"`
	}{candidates[:min(len(candidates), 32)], precision, len(candidates) > 32, mbEvidence, r.ignoredAliasConflicts, r.ignoredMBIDConflicts})
	if err != nil {
		return err
	}
	reasons := `["` + reason + `"]`
	rule := occurrenceRuleVersion
	if r.caseFolded {
		// ISSUE-136: a case-folded association is always stored, with its own rule version; the
		// received spelling stays in original_snapshot.
		reasons, rule = `["`+reason+`","`+caseFoldReason+`"]`, caseFoldRuleVersion
	}
	// An accepted receipt stores only what departs from the derived result.
	storedReasons, storedEvidence, storedRule := any(reasons), any(string(evidence)), any(rule)
	if state == "accepted" && !r.caseFolded {
		if reason == derivedAcceptedReason {
			storedReasons = nil
			if occurrenceRuleVersion == derivedAcceptedRule {
				storedRule = nil
			}
		}
		if string(evidence) == `{"precision":"`+precision+`"}` {
			storedEvidence = nil
		}
	}
	result, err := tx.ExecContext(ctx, `UPDATE ingest_events SET state=?,identity_status=?,duplicate_decision=?,stored_reason_codes=?,stored_evidence=?,
		stored_rule_version=?,resolution_version=resolution_version+1,resolved_at=?,event_id=nullif(?,''),occurrence_id=nullif(?,0),recording_id=nullif(?,0),
		next_attempt_at=NULL,lease_owner=NULL,lease_until=NULL
		WHERE receipt_id=? AND profile_id=? AND resolution_version=? AND work_version=? AND lease_owner IS nullif(?,'')`,
		state, status, decision, storedReasons, storedEvidence, storedRule, now, event, match.id, match.recording, r.id, r.profile, r.version, r.work, r.lease)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if changed != 1 {
		return errors.New("occurrence claim changed")
	}
	// The accepted receipt already holds this decision, so no automatic revision repeats it. User
	// decisions and catalog merges still append theirs.
	if state == "accepted" {
		return nil
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO ingest_revisions VALUES(?,?,?,'automatic',?,?,?,?,?)`,
		r.profile, r.id, r.version+1, decision, reasons, string(evidence), occurrenceRuleVersion, now)
	return err
}

// occurrenceListenCandidates returns the review window and the first exact match, if any.
// Evidence of distinct deliveries excludes a candidate even at the same second. own leaves out the listen
// a previewed receipt already created; the resolver passes none (ISSUE-193).
func occurrenceListenCandidates(ctx context.Context, tx *sql.Conn, r claimedReceipt, occurrence int64, own string) ([]string, string, error) {
	if occurrence == 0 {
		return nil, "", nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT l.event_id,l.listened_at FROM listens l
		WHERE l.profile_id=? AND l.track_id=? AND l.listened_at BETWEEN ? AND ? AND l.event_id<>?
		AND NOT EXISTS (
			SELECT 1 FROM ingest_events prior JOIN ingest_events incoming ON incoming.receipt_id=?
			WHERE (prior.profile_id,prior.event_id)=(l.profile_id,l.event_id) AND prior.state='accepted'
			  AND prior.source_instance_id=incoming.source_instance_id AND (
			    ((prior.external_id_trusted=1 OR json_type(prior.evidence,'$.trusted_replay')='true')
			      AND incoming.external_id_trusted=1 AND prior.external_namespace=incoming.external_namespace
			      AND prior.external_event_id<>incoming.external_event_id)
			    OR (prior.file_digest=incoming.file_digest AND prior.file_format=incoming.file_format
			      AND prior.format_version=incoming.format_version AND prior.item_ordinal<>incoming.item_ordinal)))
		ORDER BY (l.listened_at=?) DESC,l.listened_at,l.event_id LIMIT 33`, r.profile, occurrence, r.unix-2, r.unix+2, own, r.id, r.unix)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	var candidates []string
	var exact string
	for rows.Next() {
		var id string
		var stamp int64
		if err := rows.Scan(&id, &stamp); err != nil {
			return nil, "", err
		}
		if stamp == r.unix && exact == "" {
			exact = id
		}
		candidates = append(candidates, "event:"+id)
	}
	return candidates, exact, rows.Err()
}

// observedCredits preserves the source's ordered list and removes duplicate names.
func observedCredits(s ingest.Snapshot) []string {
	names := s.ArtistNames
	if len(names) == 0 {
		names = []string{s.Artist}
	}
	var credits []string
	for _, name := range names {
		if strings.TrimSpace(name) != "" && !slices.Contains(credits, name) {
			credits = append(credits, name)
		}
	}
	return credits
}
