package sqlite

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	enrichtypes "github.com/ebrgr/tunetrail/internal/enrichment/types"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/google/uuid"
)

type enrichmentClaim struct {
	receipt, lease, snapshot string
	// stored is the received snapshot as persisted; snapshot carries the recorded correction (ISSUE-193).
	stored                         string
	catalog                        string
	profile                        int32
	occurrence, recording, version int64
	artists                        map[string]int64
	reconsult                      map[reconsultKey]uint64
	// attempts counts this pass among those spent on the receipt.
	attempts int
}

// enrichmentLease is how long one step may hold the receipt. Every finished step renews it, so a
// chain of slow sources never loses the lease between providers. The lease exceeds the maximum
// configured lookup timeout so a healthy response can be committed.
const enrichmentLease = 120

// enrichmentMaxAttempts bounds the passes over one receipt: the first one and five retries, spread
// over about fifteen hours (ISSUE-397). A reconsult or a reopened job starts again from zero.
const enrichmentMaxAttempts = 6

// enrichmentRetryDelay is the wait, in seconds, after the pass counted by attempts (ISSUE-397).
const enrichmentRetryDelay = `CASE WHEN attempts<=1 THEN 60 WHEN attempts=2 THEN 300 WHEN attempts=3 THEN 1800 WHEN attempts=4 THEN 7200 ELSE 43200 END`

// The claimCandidate parts find the next due receipt of one worker class; the class condition goes
// between them. ISSUE-403: the single statement used before visited every finished job to look for
// failed lookups. Each kind of work now has its own bounded search, in two groups: new and recovered
// work, then retries, oldest first in each. COALESCE evaluates the retry group only when the first
// one is empty, so a queue with new work never pays for the retry search. The inner LIMIT 1 keeps
// SQLite from flattening the subquery, which would evaluate both groups twice. The failed-lookup search starts
// from the provider runs, which hold only failed and ambiguous answers (CROSS JOIN fixes that
// order), and skips runs younger than the shortest retry delay before reading the job. ?1 is the
// current time and ?2 the same time, or zero while retries are paused (ISSUE-402). The conditions
// mirror the due condition that claimEnrichment rechecks under the writer lock. Pending work
// without a lease is read in index order, which is rowid order, so the search stops at the first
// row; a pending row that kept a lease is not written by any current path, but the schema allows
// it, so it has its own search and the oldest rowid still wins.
const (
	claimCandidateOpen = `SELECT receipt_id FROM (SELECT coalesce((SELECT receipt_id FROM (
 SELECT * FROM (SELECT j.receipt_id,j.rowid AS seq FROM enrichment_jobs j WHERE j.state='pending' AND j.lease_until IS NULL`
	claimCandidateLeased = ` ORDER BY j.rowid LIMIT 1)
 UNION ALL SELECT * FROM (SELECT j.receipt_id,j.rowid FROM enrichment_jobs j WHERE j.state='pending' AND j.lease_until IS NOT NULL`
	claimCandidateWorking = ` ORDER BY j.rowid LIMIT 1)
 UNION ALL SELECT * FROM (SELECT j.receipt_id,j.rowid FROM enrichment_jobs j WHERE j.state='working' AND j.lease_until<=?1`
	claimCandidateMetadata = ` ORDER BY j.rowid LIMIT 1)) ORDER BY seq LIMIT 1),(SELECT receipt_id FROM (
 SELECT * FROM (SELECT j.receipt_id,j.rowid AS seq FROM enrichment_jobs j WHERE j.state='found' AND j.lease_until<=?2 AND j.lease='metadata-retry' AND j.attempts<6`
	claimCandidateFailed = ` ORDER BY j.rowid LIMIT 1)
 UNION ALL SELECT * FROM (SELECT j.receipt_id,j.rowid FROM enrichment_provider_runs r CROSS JOIN enrichment_jobs j ON j.receipt_id=r.receipt_id
  WHERE ?2>0 AND r.state='failed' AND r.finished_at<=?2-60 AND j.state IN ('failed','found') AND j.attempts<6 AND (j.lease_until IS NULL OR j.lease_until<=?2)
  AND r.finished_at<=?2-CASE WHEN j.attempts<=1 THEN 60 WHEN j.attempts=2 THEN 300 WHEN j.attempts=3 THEN 1800 WHEN j.attempts=4 THEN 7200 ELSE 43200 END`
	claimCandidateClose = ` ORDER BY j.rowid LIMIT 1)) ORDER BY seq LIMIT 1)) AS receipt_id LIMIT 1) WHERE receipt_id IS NOT NULL`
)

// The two worker classes never share a receipt: the history worker takes the receipts it admitted
// and the live worker every other one.
const (
	claimClassLive    = ` AND EXISTS (SELECT 1 FROM ingest_events e WHERE e.receipt_id=j.receipt_id AND e.source_type<>'enrichment-history')`
	claimClassHistory = ` AND EXISTS (SELECT 1 FROM ingest_events e WHERE e.receipt_id=j.receipt_id AND e.source_type='enrichment-history')`
	// Complete statements, so the profile isolation audit sees exactly these two.
	claimCandidateLive    = claimCandidateOpen + claimClassLive + claimCandidateLeased + claimClassLive + claimCandidateWorking + claimClassLive + claimCandidateMetadata + claimClassLive + claimCandidateFailed + claimClassLive + claimCandidateClose
	claimCandidateHistory = claimCandidateOpen + claimClassHistory + claimCandidateLeased + claimClassHistory + claimCandidateWorking + claimClassHistory + claimCandidateMetadata + claimClassHistory + claimCandidateFailed + claimClassHistory + claimCandidateClose
)

// enrichmentCatalogFingerprint captures the catalog fields used to bind a lookup.
const enrichmentCatalogFingerprint = `SELECT json_object(
	'title',o.presented_title,'release',o.release_id,'release_mbid',(SELECT musicbrainz_id FROM releases WHERE id=o.release_id),'disc',o.disc_number,'track',o.track_number,
	'duration',t.duration,'recording',r.musicbrainz_id,
	'titles',(SELECT json_group_array(json_array(alias,source,is_primary)) FROM (SELECT alias,source,is_primary FROM track_aliases WHERE track_id=o.id ORDER BY alias,source)),
	'releases',(SELECT json_group_array(json_array(alias,source,is_primary)) FROM (SELECT alias,source,is_primary FROM release_aliases WHERE release_id=o.release_id ORDER BY alias,source)),
	'credits',(SELECT json_group_array(json_array(position,name,artist_id)) FROM (SELECT position,name,artist_id FROM occurrence_credits WHERE occurrence_id=o.id ORDER BY position)),
	'artists',(SELECT json_group_array(json_array(id,musicbrainz_id,aliases)) FROM (
	 SELECT a.id,a.musicbrainz_id,(SELECT json_group_array(json_array(alias,source,is_primary)) FROM (SELECT alias,source,is_primary FROM artist_aliases WHERE artist_id=a.id ORDER BY alias,source)) AS aliases
	 FROM artists a WHERE a.id IN (SELECT artist_id FROM artist_tracks WHERE track_id=o.id UNION SELECT artist_id FROM occurrence_credits WHERE occurrence_id=o.id) ORDER BY a.id)))
	FROM occurrences o JOIN recordings r ON r.id=o.recording_id LEFT JOIN tracks t ON t.id=o.legacy_track_id WHERE o.id=?`

// ResolveNextEnrichmentChain reserves one receipt and walks the identity chain and then the
// metadata chain, in the stored order, with one fenced write per provider. It makes independent,
// bounded attempts outside the writer lock; every source decides for itself which fields are still
// missing, so a later source is only asked for what earlier ones did not resolve.
func (s *Sqlite) ResolveNextEnrichmentChain(ctx context.Context, registry *enrichtypes.Registry) (bool, error) {
	claim, err := s.claimEnrichment(ctx)
	if err != nil || claim.receipt == "" {
		return false, err
	}
	if claim.lease == "" {
		return true, nil
	}
	if err := s.snapshotReconsult(ctx, &claim); err != nil {
		return true, err
	}
	var original ingest.Snapshot
	if err := json.Unmarshal([]byte(claim.snapshot), &original); err != nil {
		return true, err
	}
	var answers []enrichmentAnswer
	metadataCollected := make(map[string]bool)
	for _, chain := range enrichtypes.Chains {
		order, err := s.enrichmentOrder(ctx, registry, chain)
		if err != nil {
			return true, err
		}
		for _, descriptor := range order {
			if ingest.IsHistoricalEnrichment(ctx) && !s.enrichmentHistory.Load() {
				return true, nil
			}
			provider, _ := registry.Provider(descriptor.ID)
			// Subsonic obtains the same metadata while resolving identity, so avoid a second
			// network lookup in this pass. Recovered legacy runs must still get a metadata pass.
			_, subsonic := provider.(enrichtypes.IdentityCarriesMetadata)
			if chain == enrichtypes.ChainMetadata && subsonic && metadataCollected[descriptor.ID] {
				continue
			}
			answer, closed, err := s.runEnrichmentStep(ctx, &claim, descriptor, provider, chain)
			if err != nil || closed {
				return true, err
			}
			answers = append(answers, answer)
			if chain == enrichtypes.ChainIdentity && subsonic && !answer.recovered && answer.status != enrichtypes.Failed {
				metadataCollected[descriptor.ID] = true
			}
		}
	}
	// A canceled process leaves a finite lease for recovery rather than writing with a canceled context.
	if ctx.Err() != nil {
		return true, ctx.Err()
	}
	return true, s.closeEnrichment(ctx, claim, answers)
}

// enrichmentAnswer is what one provider said about a receipt in this pass.
type enrichmentAnswer struct {
	status    enrichtypes.Status
	instance  string
	recovered bool
	// failed marks an incomplete answer, and busy one caused only by an overloaded source (ISSUE-402).
	failed, busy bool
}

// enrichmentBinding prepares one provider's request from local evidence and rechecks that evidence
// under the writer lock. Token-bound sources need more than the snapshot, so they bind specially.
type enrichmentBinding interface {
	prepare(ctx context.Context, c *enrichmentClaim, d enrichtypes.Descriptor, p enrichtypes.Provider, chain enrichtypes.Chain) (enrichmentTarget, error)
	// current reports whether the evidence behind the call still holds when the result is written.
	current(ctx context.Context, q enrichmentReader, c enrichmentClaim, t enrichmentTarget) (bool, error)
}

type enrichmentTarget struct {
	request enrichtypes.Request
	timeout time.Duration
	// metadataEvidence fences identifiers read from per-profile declarations.
	metadataEvidence string
	// identityEvidence fences identifiers and ISRCs read during identity preparation.
	identityEvidence string
	// identityFingerprint binds identity misses to the exact query.
	identityFingerprint []byte
	// listenBrainz holds the evidence that fences a token-bound lookup.
	listenBrainz listenBrainzTarget
}

// bindingFor picks how a provider's request is prepared. Today the only source that needs a profile
// relay credential is ListenBrainz, so that eligibility selects its binding; a second relay-bound
// source needs its own binding before it can reuse the eligibility.
func (s *Sqlite) bindingFor(d enrichtypes.Descriptor) enrichmentBinding {
	if d.Eligibility == enrichtypes.EligibleProfileRelay {
		return listenBrainzBinding{s}
	}
	return snapshotBinding{s}
}

// snapshotBinding sends the receipt snapshot with the identifiers already known to the catalog.
type snapshotBinding struct{ s *Sqlite }

func (b snapshotBinding) prepare(ctx context.Context, c *enrichmentClaim, d enrichtypes.Descriptor, p enrichtypes.Provider, chain enrichtypes.Chain) (enrichmentTarget, error) {
	var snapshot ingest.Snapshot
	if err := json.Unmarshal([]byte(c.snapshot), &snapshot); err != nil {
		return enrichmentTarget{}, err
	}
	var evidence string
	var err error
	if d.ID == enrichtypes.MusicBrainzDescriptor.ID && chain == enrichtypes.ChainMetadata {
		evidence, err = metadataIdentityEvidence(ctx, b.s.db, *c)
		if err != nil {
			return enrichmentTarget{}, err
		}
	}
	// Legacy rows may carry the raw configured URL as the instance; the key maps them onto the
	// validated endpoint so the same instance keeps matching without a migration (ISSUE-226).
	instance := enrichtypes.InstanceKey(p.Instance())
	// Skip external work for identifiers already known in this profile's catalog.
	if err := b.s.enrichmentKnownIDs(ctx, c, &snapshot, instance); err != nil {
		return enrichmentTarget{}, err
	}
	excludeSource := d.Source
	if d.ID == enrichtypes.MusicBrainzDescriptor.ID && chain == enrichtypes.ChainMetadata {
		// Metadata lookup needs identifiers from every source, including previous instances.
		excludeSource = ""
	}
	prior, err := b.s.enrichmentPrior(ctx, *c, excludeSource)
	if err != nil {
		return enrichmentTarget{}, err
	}
	var metadataPresent bool
	if err := b.s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM descriptive_metadata m
 JOIN metadata_sources s ON s.id=m.source_id WHERE m.profile_id=? AND m.occurrence_id=? AND s.source=? AND instance_key(s.instance)=?
 AND NOT EXISTS (SELECT 1 FROM metadata_retries r WHERE r.profile_id=m.profile_id AND r.occurrence_id=m.occurrence_id AND r.source_id=m.source_id))`, c.profile, c.occurrence, d.Source, instance).Scan(&metadataPresent); err != nil {
		return enrichmentTarget{}, err
	}
	request := enrichtypes.Request{ProfileID: c.profile, Snapshot: snapshot, Chain: chain, Prior: prior, MetadataPresent: metadataPresent}
	// #85: every source may use the album ID already known; only the history is resolved by album.
	if _, release, err := b.s.knownRelease(ctx, *c, snapshot); err != nil {
		return enrichmentTarget{}, err
	} else if release != uuid.Nil {
		request.ReleaseMBID = release.String()
	}
	request.ByAlbum = chain == enrichtypes.ChainIdentity && ingest.IsHistoricalEnrichment(ctx)
	if request.ByAlbum {
		// The occurrence keeps the ID of its catalog track, which has the length in seconds.
		var seconds int64
		if err := b.s.db.QueryRowContext(ctx, `SELECT coalesce((SELECT duration FROM tracks WHERE id=?),0)`, c.occurrence).Scan(&seconds); err != nil {
			return enrichmentTarget{}, err
		}
		request.TrackDurationMS = seconds * 1000
	}
	if d.ID == enrichtypes.MusicBrainzDescriptor.ID && chain == enrichtypes.ChainMetadata {
		request.MetadataTargets, err = b.s.metadataTargets(ctx, *c, snapshot, prior, d.Source, instance)
		if err != nil {
			return enrichmentTarget{}, err
		}
		current, err := metadataIdentityEvidence(ctx, b.s.db, *c)
		if err != nil {
			return enrichmentTarget{}, err
		}
		if current != evidence {
			return enrichmentTarget{}, errors.New("metadata identity changed during lookup preparation")
		}
	}
	return enrichmentTarget{request: request, timeout: 60 * time.Second, metadataEvidence: evidence}, nil
}

// current rejects metadata from a lookup whose declared identifiers changed in flight.
func (snapshotBinding) current(ctx context.Context, q enrichmentReader, c enrichmentClaim, t enrichmentTarget) (bool, error) {
	if t.metadataEvidence == "" {
		return true, nil
	}
	current, err := metadataIdentityEvidence(ctx, q, c)
	return current == t.metadataEvidence, err
}

// runEnrichmentStep asks one provider and stores its answer. It reports closed when the receipt
// can no longer be worked, so the caller stops the chain.
func (s *Sqlite) runEnrichmentStep(ctx context.Context, c *enrichmentClaim, d enrichtypes.Descriptor, p enrichtypes.Provider, chain enrichtypes.Chain) (enrichmentAnswer, bool, error) {
	// Recheck the mirror before a call selected by an earlier chain snapshot.
	var enabled bool
	if err := s.db.QueryRowContext(ctx, `SELECT enabled AND available FROM enrichment_providers WHERE id=?`, d.ID).Scan(&enabled); err != nil {
		return enrichmentAnswer{}, false, err
	}
	if !enabled {
		return enrichmentAnswer{status: enrichtypes.Disabled}, false, nil
	}
	// A Navidrome marker covers occurrence and release values for this profile and instance.
	if d.ID == enrichtypes.SubsonicDescriptor.ID && chain == enrichtypes.ChainMetadata {
		var absent bool
		if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM enrichment_absences a JOIN metadata_sources s ON s.id=a.source_id WHERE a.profile_id=? AND a.occurrence_id=? AND s.source=? AND s.instance=? AND (a.partial=0 OR EXISTS(SELECT 1 FROM descriptive_metadata m WHERE m.profile_id=a.profile_id AND m.source_id=a.source_id AND (m.occurrence_id=a.occurrence_id OR m.release_id=(SELECT release_id FROM occurrences WHERE id=a.occurrence_id)))))`, c.profile, c.occurrence, d.Source, p.Instance()).Scan(&absent); err != nil {
			return enrichmentAnswer{}, false, err
		}
		if absent {
			return enrichmentAnswer{status: enrichtypes.Absent, instance: p.Instance()}, false, nil
		}
	}
	var state, instance string
	err := s.db.QueryRowContext(ctx, `SELECT state,coalesce(instance,'') FROM enrichment_provider_runs WHERE receipt_id=? AND provider=? AND chain=?`,
		c.receipt, d.ID, string(chain)).Scan(&state, &instance)
	if err == nil && state != string(enrichtypes.Failed) {
		// A recovered job keeps the answers that were already final instead of repeating their calls.
		// MusicBrainz rows from earlier versions may carry the raw URL; map them onto the key before
		// the instance is folded back into the job, so no raw URL is re-copied (ISSUE-226).
		if d.ID == enrichtypes.MusicBrainzDescriptor.ID {
			instance = enrichtypes.InstanceKey(instance)
		}
		return enrichmentAnswer{status: enrichtypes.Status(state), instance: instance, recovered: true}, false, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return enrichmentAnswer{}, false, err
	}
	binding := s.bindingFor(d)
	var identityEvidence string
	if chain == enrichtypes.ChainIdentity {
		identityEvidence, err = identityLookupEvidence(ctx, s.db, *c)
		if err != nil {
			return enrichmentAnswer{}, false, err
		}
	}
	target, err := binding.prepare(ctx, c, d, p, chain)
	if err != nil {
		return enrichmentAnswer{}, false, err
	}
	if chain == enrichtypes.ChainIdentity {
		current, err := identityLookupEvidence(ctx, s.db, *c)
		if err != nil {
			return enrichmentAnswer{}, false, err
		}
		if current != identityEvidence {
			return enrichmentAnswer{}, false, errors.New("identity evidence changed during lookup preparation")
		}
		target.identityEvidence = identityEvidence
	}
	// A user-requested reconsult reaches the external source: skip the provider's in-memory
	// answer for the entities the user selected. The fresh answer still replaces the cached one.
	target.request.BypassCache, err = s.reconsultBypassFor(ctx, *c)
	if err != nil {
		return enrichmentAnswer{}, false, err
	}
	if chain == enrichtypes.ChainIdentity && d.ID == enrichtypes.SubsonicDescriptor.ID {
		// A completed identity does not require repeating Navidrome's metadata lookup.
		snapshot := target.request.Snapshot
		recording := uuidFromSnapshot(snapshot.Recording, snapshot.MappedRecording) != uuid.Nil
		artists := enrichtypes.MissingArtistNames(snapshot)
		for _, prior := range target.request.Prior {
			if prior.Field != "musicbrainz_id" || uuidFromSnapshot(prior.Value) == uuid.Nil {
				continue
			}
			if prior.Entity == "recording" {
				recording = true
			}
			if prior.Entity == "artist" {
				artists = slices.DeleteFunc(artists, func(name string) bool { return strings.EqualFold(name, prior.Name) })
			}
		}
		if recording && len(artists) == 0 {
			var metadataAbsent bool
			if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM enrichment_absences a JOIN metadata_sources src ON src.id=a.source_id WHERE a.profile_id=? AND a.occurrence_id=? AND src.source=? AND instance_key(src.instance)=? AND a.partial=0)`, c.profile, c.occurrence, d.Source, enrichtypes.InstanceKey(p.Instance())).Scan(&metadataAbsent); err != nil {
				return enrichmentAnswer{}, false, err
			}
			if metadataAbsent {
				return enrichmentAnswer{status: enrichtypes.Absent, instance: p.Instance(), recovered: true}, false, nil
			}
		}
	}
	if chain == enrichtypes.ChainIdentity {
		target.identityFingerprint, err = identityFingerprint(*c, target.request, d.ID)
		if err != nil {
			return enrichmentAnswer{}, false, err
		}
		if !target.request.BypassCache {
			marked, err := s.identityMarked(ctx, *c, d.Source, p.Instance(), target.identityFingerprint)
			if err != nil {
				return enrichmentAnswer{}, false, err
			}
			if marked {
				return enrichmentAnswer{status: enrichtypes.Absent, instance: p.Instance(), recovered: true}, false, nil
			}
		}
	}
	attempt, cancel := context.WithTimeout(ctx, target.timeout)
	waiting := false
	observe := func(value bool) {
		s.enrichmentMu.Lock()
		defer s.enrichmentMu.Unlock()
		if waiting == value {
			return
		}
		waiting = value
		if s.enrichmentWaiting == nil {
			s.enrichmentWaiting = make(map[int32]map[string]int)
		}
		if s.enrichmentWaiting[c.profile] == nil {
			s.enrichmentWaiting[c.profile] = make(map[string]int)
		}
		if value {
			s.enrichmentWaiting[c.profile][d.ID]++
		} else {
			s.enrichmentWaiting[c.profile][d.ID]--
		}
	}
	result := p.Lookup(ingest.WithWaitObserver(attempt, observe), target.request)
	observe(false)
	attemptErr := attempt.Err()
	cancel()
	if attemptErr != nil {
		// A provider that returned after its deadline cannot establish any durable answer.
		result = enrichtypes.Result{Status: enrichtypes.Failed, Failure: "timeout"}
	}
	if ctx.Err() != nil {
		return enrichmentAnswer{}, false, ctx.Err()
	}
	return s.finishEnrichmentStep(ctx, *c, d, p, binding, target, chain, result)
}

// enrichmentKnownIDs augments only the transient lookup request, never the receipt.
// The instance parameter is the comparison key; instance_key maps legacy raw URLs onto it.
func (s *Sqlite) enrichmentKnownIDs(ctx context.Context, c *enrichmentClaim, snapshot *ingest.Snapshot, instance string) error {
	instance = enrichtypes.InstanceKey(instance)
	var catalog, recording sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT r.musicbrainz_id,(SELECT min(value) FROM metadata_values
		WHERE profile_id=? AND recording_id=? AND kind='mbid' AND instance_key(instance)=? HAVING count(DISTINCT value)=1)
		FROM recordings r WHERE r.id=?`, c.profile, c.recording, instance, c.recording).Scan(&catalog, &recording)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	switch {
	case catalog.Valid:
		// ISSUE-243: the catalog recording MBID, validated or corrected by an administrator,
		// outranks a declaration the receipt carried when it was received.
		snapshot.Recording, snapshot.MappedRecording = catalog.String, ""
	case uuidFromSnapshot(snapshot.Recording, snapshot.MappedRecording) == uuid.Nil && recording.Valid:
		snapshot.Recording = recording.String
	}
	c.artists = make(map[string]int64)
	missing := enrichtypes.MissingArtistNames(*snapshot)
	for _, name := range snapshot.ArtistCreditNames() {
		var mbid sql.NullString
		var artistID, count int64
		err := s.db.QueryRowContext(ctx, `SELECT count(DISTINCT a.id),coalesce(min(a.id),0),CASE WHEN count(DISTINCT a.id)=1 THEN min(coalesce(a.musicbrainz_id,
			(SELECT min(value) FROM metadata_values WHERE profile_id=? AND artist_id=a.id AND kind='mbid' AND instance_key(instance)=? HAVING count(DISTINCT value)=1))) END
			FROM artists a WHERE a.id IN (SELECT artist_id FROM occurrence_credits WHERE occurrence_id=? AND name=? AND artist_id IS NOT NULL
			UNION SELECT at.artist_id FROM artist_tracks at JOIN artist_aliases aa ON aa.artist_id=at.artist_id WHERE at.track_id=? AND aa.alias=? COLLATE BINARY)`,
			c.profile, instance, c.occurrence, name, c.occurrence, name).Scan(&count, &artistID, &mbid)
		if err != nil {
			return err
		}
		if count == 1 {
			c.artists[name] = artistID
		}
		if mbid.Valid && slices.Contains(missing, name) {
			snapshot.ArtistMbidMappings = append(snapshot.ArtistMbidMappings, ingest.ArtistMapping{Name: name, MBID: mbid.String})
		}
	}
	return nil
}

// enrichmentPrior lists the IDs that other sources already stored for this receipt's recording and
// linked artists, so a later source leaves those fields alone. Names come from the linked credits.
func (s *Sqlite) enrichmentPrior(ctx context.Context, c enrichmentClaim, exceptSource string) ([]enrichtypes.Declaration, error) {
	var prior []enrichtypes.Declaration
	collect := func(entity, name, query string, args ...any) error {
		rows, err := s.db.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var value, source string
			if err := rows.Scan(&value, &source); err != nil {
				return err
			}
			prior = append(prior, enrichtypes.Declaration{Entity: entity, Name: name, Field: "musicbrainz_id", Value: value, Source: source})
		}
		return rows.Err()
	}
	if err := collect("recording", "", `SELECT value,source FROM metadata_values WHERE profile_id=? AND recording_id=? AND kind='mbid'
		AND source<>? ORDER BY value,source`, c.profile, c.recording, exceptSource); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(c.artists))
	for name := range c.artists {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if err := collect("artist", name, `SELECT value,source FROM metadata_values WHERE profile_id=? AND artist_id=? AND kind='mbid'
			AND source<>? ORDER BY value,source`, c.profile, c.artists[name], exceptSource); err != nil {
			return nil, err
		}
	}
	rows, err := s.db.QueryContext(ctx, `SELECT m.value,s.source FROM descriptive_metadata m
 JOIN metadata_sources s ON s.id=m.source_id WHERE m.profile_id=? AND m.occurrence_id=? AND m.kind='isrc' AND s.source<>? ORDER BY m.value`, c.profile, c.occurrence, exceptSource)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var value, source string
		if err := rows.Scan(&value, &source); err != nil {
			return nil, err
		}
		prior = append(prior, enrichtypes.Declaration{Entity: "recording", Field: "isrc", Value: value, Source: source})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return prior, nil
}

// pauseRetries keeps the latest end asked for by an overloaded source (ISSUE-402).
func (s *Sqlite) pauseRetries(until time.Time) {
	s.enrichmentMu.Lock()
	defer s.enrichmentMu.Unlock()
	if until.After(s.enrichmentPause) {
		s.enrichmentPause = until
	}
}

// retryPause returns when retries may resume; a past or zero time means they are not paused.
func (s *Sqlite) retryPause() time.Time {
	s.enrichmentMu.RLock()
	defer s.enrichmentMu.RUnlock()
	return s.enrichmentPause
}

// claimEnrichment bounds failed lookups to enrichmentMaxAttempts passes with a growing delay. New
// and recovered work is claimed before retries, so a source that keeps failing cannot hold the
// queue. Crash recovery has its own budget: an expired lease is taken over once, marked in the
// lease value without spending an attempt, and a pass that dies again is closed as failed
// (ISSUE-397).
func (s *Sqlite) claimEnrichment(ctx context.Context) (enrichmentClaim, error) {
	var c enrichmentClaim
	// See the commits that woke this worker before looking for work (ISSUE-400).
	if err := s.settleWork(ctx, enrichmentTopic); err != nil {
		return c, err
	}
	now := time.Now().Unix()
	// ISSUE-402: while an overloaded source asks for a pause no retry is due, but new and recovered
	// work still is.
	retryAt := now
	if s.retryPause().After(time.Now()) {
		retryAt = 0
	}
	// enrichmentMaxAttempts is written as a literal to keep the statement a constant for the audit.
	const due = `((state='found' AND lease='metadata-retry' AND lease_until<=?2 AND attempts<6) OR state='pending' OR (state='working' AND lease_until<=?1) OR (?2>0 AND state IN ('failed','found') AND attempts<6 AND (lease_until IS NULL OR lease_until<=?2) AND EXISTS(SELECT 1 FROM enrichment_provider_runs r WHERE r.receipt_id=enrichment_jobs.receipt_id AND r.state='failed' AND r.finished_at<=?2-` + enrichmentRetryDelay + `)))`
	candidate := claimCandidateHistory
	if !ingest.IsHistoricalEnrichment(ctx) {
		candidate = claimCandidateLive
	}
	// An idle poll must not compete with application writers for the SQLite lock.
	var next string
	err := s.db.QueryRowContext(ctx, candidate, now, retryAt).Scan(&next)
	if errors.Is(err, sql.ErrNoRows) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	lease := uuid.NewString()
	err = s.withIngestWriter(ctx, func(tx *sql.Conn) error {
		err := tx.QueryRowContext(ctx, `UPDATE enrichment_jobs SET
        state=CASE WHEN state='working' AND lease LIKE '%:recovery' THEN 'failed' ELSE 'working' END,
        lease=CASE WHEN state<>'working' THEN ?3 WHEN lease LIKE '%:recovery' THEN NULL ELSE ?3||':recovery' END,
        lease_until=CASE WHEN state='working' AND lease LIKE '%:recovery' THEN NULL ELSE ?4 END,
        attempts=attempts+(state<>'working')
        WHERE receipt_id=?5 AND `+due+`
        RETURNING receipt_id,coalesce(lease,''),attempts`, now, retryAt, lease, now+enrichmentLease, next).Scan(&c.receipt, &c.lease, &c.attempts)
		if err != nil {
			return err
		}
		if c.lease == "" {
			return deleteSuccessfulRuns(ctx, tx, c.receipt)
		}
		return nil
	})
	if errors.Is(err, sql.ErrNoRows) {
		return c, nil
	}
	if err != nil || c.lease == "" {
		return c, err
	}
	err = s.db.QueryRowContext(ctx, `SELECT e.profile_id,e.original_snapshot,e.resolution_version,e.occurrence_id,e.recording_id
		FROM ingest_events e JOIN listens l ON (l.profile_id,l.event_id)=(e.profile_id,e.event_id)
		JOIN occurrences o ON o.id=l.track_id AND o.id=e.occurrence_id AND o.recording_id=e.recording_id
		WHERE e.receipt_id=? AND e.state IN ('accepted','duplicate')`, c.receipt).
		Scan(&c.profile, &c.stored, &c.version, &c.occurrence, &c.recording)
	if errors.Is(err, sql.ErrNoRows) {
		err = s.withIngestWriter(ctx, func(tx *sql.Conn) error {
			return finishClaimedEnrichment(ctx, tx, c, "failed", "")
		})
		c.lease = ""
	}
	if err == nil && c.lease != "" {
		c.snapshot, err = s.correctedSnapshot(ctx, c.receipt, c.stored)
	}
	if err == nil && c.lease != "" {
		err = s.db.QueryRowContext(ctx, enrichmentCatalogFingerprint, c.occurrence).Scan(&c.catalog)
	}
	return c, err
}

// correctedSnapshot gives metadata lookups the same text as the catalog: the stored snapshot, or the
// stored snapshot under the correction recorded for the receipt (ISSUE-193).
func (s *Sqlite) correctedSnapshot(ctx context.Context, receipt, stored string) (string, error) {
	correction, err := recordedNormalization(ctx, s.db, receipt)
	if err != nil || correction == nil {
		return stored, err
	}
	var received ingest.Snapshot
	if err := json.Unmarshal([]byte(stored), &received); err != nil {
		return "", err
	}
	data, err := json.Marshal(correction.Apply(received))
	return string(data), err
}

// finishEnrichmentStep revalidates ownership, links and existing identifiers under the writer lock,
// stores one provider's answer and renews the lease for the next step. It reports closed when the
// receipt changed underneath the lookup and the job was failed instead.
//
// Only an answer that changed something is stored (found, ambiguous or failed). "Nothing to add" is
// by far the most common answer for a listen that already carries its IDs, and keeping a row for it
// would cost roughly 260 bytes on every listen; a recovered job simply asks such a source again.
func (s *Sqlite) finishEnrichmentStep(ctx context.Context, c enrichmentClaim, d enrichtypes.Descriptor, p enrichtypes.Provider, binding enrichmentBinding,
	target enrichmentTarget, chain enrichtypes.Chain, result enrichtypes.Result) (enrichmentAnswer, bool, error) {
	var original ingest.Snapshot
	if err := json.Unmarshal([]byte(c.snapshot), &original); err != nil {
		return enrichmentAnswer{}, false, err
	}
	missingArtists := enrichtypes.MissingArtistNames(original)
	// Only the MusicBrainz source stores the credential-free key; the other sources keep recording
	// their own instance value, exactly as before ISSUE-226. The key still matches legacy rows
	// recorded with the raw URL in every comparison.
	instanceKey := p.Instance()
	if d.ID == enrichtypes.MusicBrainzDescriptor.ID {
		instanceKey = enrichtypes.InstanceKey(instanceKey)
	}
	closed := false
	answer := enrichmentAnswer{status: enrichtypes.Failed}
	failJob := func(tx *sql.Conn) error {
		closed = true
		return finishClaimedEnrichment(ctx, tx, c, "failed", "")
	}
	err := s.withIngestWriter(ctx, func(tx *sql.Conn) error {
		var event string
		err := tx.QueryRowContext(ctx, `SELECT l.event_id FROM enrichment_jobs j JOIN ingest_events e USING(receipt_id)
			JOIN listens l ON (l.profile_id,l.event_id)=(e.profile_id,e.event_id)
			JOIN occurrences o ON o.id=l.track_id AND o.id=e.occurrence_id AND o.recording_id=e.recording_id
			WHERE j.receipt_id=? AND j.state='working' AND j.lease=? AND j.lease_until>? AND e.profile_id=?
			AND e.resolution_version=? AND e.occurrence_id=? AND e.recording_id=? AND e.original_snapshot=?
			AND e.state IN ('accepted','duplicate')`, c.receipt, c.lease, time.Now().Unix(), c.profile, c.version, c.occurrence, c.recording, c.stored).Scan(&event)
		if errors.Is(err, sql.ErrNoRows) {
			return failJob(tx)
		}
		if err != nil {
			return err
		}
		// A new reconsult invalidates this pass and restarts every provider from a fresh cache.
		if s.reconsultChanged(c) {
			closed = true
			return restartReconsult(ctx, tx, c)
		}
		// Discard an in-flight response if the source was switched off before commit.
		var enabled bool
		if err := tx.QueryRowContext(ctx, `SELECT enabled AND available FROM enrichment_providers WHERE id=?`, d.ID).Scan(&enabled); err != nil {
			return err
		}
		if !enabled {
			answer.status = enrichtypes.Disabled
			return nil
		}
		var catalog string
		if err := tx.QueryRowContext(ctx, enrichmentCatalogFingerprint, c.occurrence).Scan(&catalog); err != nil {
			return err
		}
		if catalog != c.catalog {
			return failJob(tx)
		}
		status := result.Status
		declarations := result.Declarations
		if chain == enrichtypes.ChainIdentity {
			current, err := identityLookupEvidence(ctx, tx, c)
			if err != nil {
				return err
			}
			if current != target.identityEvidence {
				declarations, status = nil, enrichtypes.Ambiguous
				result.IdentityAbsent = false
			}
		}
		if len(declarations) > 0 || result.IdentityAbsent || (target.metadataEvidence != "" && len(result.MetadataOutcomes) > 0) {
			// A changed relay or catalog observation invalidates in-flight lookup evidence.
			holds, err := binding.current(ctx, tx, c, target)
			if err != nil {
				return err
			}
			if !holds {
				if target.metadataEvidence != "" {
					return failJob(tx)
				}
				declarations, status = nil, enrichtypes.Ambiguous
				result.IdentityAbsent = false
			}
		}
		wrote := false
		for _, declaration := range declarations {
			// A provider can only write under its own source, never under another provider's.
			if declaration.Source != d.Source {
				continue
			}
			wrote = true
			if err := writeDescriptiveDeclaration(ctx, tx, c, instanceKey, declaration); err != nil {
				return err
			}
			if err := writeMBIDDeclaration(ctx, tx, c, event, original, missingArtists, instanceKey, declaration); err != nil {
				return err
			}
		}
		// Retain identity misses only for completed calls; successful identity claims clear stale marks.
		if chain == enrichtypes.ChainIdentity && !result.Retryable && status != enrichtypes.Failed && status != enrichtypes.Disabled && status != enrichtypes.Ambiguous {
			identityFound := false
			for _, declaration := range declarations {
				// An album ID is not one of the fields an identity miss is about (#85).
				if declaration.Source == d.Source && declaration.Field == "musicbrainz_id" && declaration.Entity != "release" {
					identityFound = true
				}
			}
			if result.IdentityAbsent || identityFound {
				if err := writeIdentityAbsence(ctx, tx, c, d.Source, instanceKey, target.identityFingerprint, result.IdentityAbsent && !identityFound); err != nil {
					return err
				}
			}
		}
		// Persist only conclusive empty answers after checking the lease and catalog binding.
		if result.DefinitiveAbsent && !result.Retryable && d.ID == enrichtypes.SubsonicDescriptor.ID {
			if err := storeEnrichmentAbsence(ctx, tx, c, d.Source, instanceKey, enrichtypes.MetadataTarget{Entity: "recording"}, false); err != nil {
				return err
			}
		}
		if chain == enrichtypes.ChainMetadata && d.ID == enrichtypes.MusicBrainzDescriptor.ID {
			for _, outcome := range result.MetadataOutcomes {
				if !slices.Contains(target.request.MetadataTargets, outcome.Target) {
					continue
				}
				empty := outcome.Empty
				if !empty {
					var err error
					empty, err = metadataAnswerHasNoStoredValues(ctx, tx, c, d.Source, instanceKey, outcome.Target)
					if err != nil {
						return err
					}
				}
				if empty {
					if err := storeEnrichmentAbsence(ctx, tx, c, d.Source, instanceKey, outcome.Target, true); err != nil {
						return err
					}
				} else {
					// Keep the other release identifier when a later lookup supplies new evidence.
					kept, err := retainReleaseAbsence(ctx, tx, c, d.Source, instanceKey, outcome.Target)
					if err != nil {
						return err
					}
					if !kept {
						if err := clearEnrichmentAbsence(ctx, tx, c, d.Source, instanceKey, outcome.Target); err != nil {
							return err
						}
					}
				}
			}
		}
		// A partial lookup must be retried even if its useful track claims were saved.
		if result.Retryable && instanceKey != "" {
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO metadata_sources(source,instance) VALUES(?,?)`, d.Source, instanceKey); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO metadata_retries(profile_id,occurrence_id,source_id) SELECT ?,?,(SELECT id FROM metadata_sources WHERE source=? AND instance_key(instance)=? ORDER BY (instance=?) DESC, id LIMIT 1)`, c.profile, c.occurrence, d.Source, instanceKey, instanceKey); err != nil {
				return err
			}
		} else if status == enrichtypes.Found || status == enrichtypes.Absent || (status == enrichtypes.Ambiguous && result.Status == enrichtypes.Ambiguous) {
			if _, err := tx.ExecContext(ctx, `DELETE FROM metadata_retries WHERE profile_id=? AND occurrence_id=? AND source_id IN (SELECT id FROM metadata_sources WHERE source=? AND instance_key(instance)=?)`, c.profile, c.occurrence, d.Source, instanceKey); err != nil {
				return err
			}
		}
		switch status {
		case enrichtypes.Found, enrichtypes.Absent, enrichtypes.Ambiguous, enrichtypes.Disabled, enrichtypes.Failed:
		default:
			status = enrichtypes.Failed
		}
		// A source that needs a profile credential records its instance only when it contributed.
		instance := ""
		if d.Eligibility == enrichtypes.EligibleConfigured || wrote {
			instance = instanceKey
		}
		answer = enrichmentAnswer{status: status, instance: instance}
		if status == enrichtypes.Absent || status == enrichtypes.Disabled {
			// Drop a failure stored by an earlier pass, so the answer on file is always the latest.
			if _, err := tx.ExecContext(ctx, `DELETE FROM enrichment_provider_runs WHERE receipt_id=? AND provider=? AND chain=?`,
				c.receipt, d.ID, string(chain)); err != nil {
				return err
			}
		} else if _, err := tx.ExecContext(ctx, `INSERT INTO enrichment_provider_runs(receipt_id,provider,chain,state,instance,finished_at)
			VALUES(?,?,?,?,nullif(?,''),?) ON CONFLICT(receipt_id,provider,chain)
			DO UPDATE SET state=excluded.state,instance=excluded.instance,finished_at=excluded.finished_at`,
			c.receipt, d.ID, string(chain), string(status), instance, time.Now().Unix()); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `UPDATE enrichment_jobs SET lease_until=? WHERE receipt_id=? AND lease=? AND state='working'`,
			time.Now().Unix()+enrichmentLease, c.receipt, c.lease)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			closed = true
		}
		return err
	})
	// Log failures once committed. Only bounded codes are written: never the instance URL, the
	// request or a credential (ISSUE-397).
	if err == nil && !closed && (answer.status == enrichtypes.Failed || result.Retryable) {
		logEnrichmentFailure(ctx, c, d.ID, chain, result)
	}
	if err == nil && !closed {
		answer.failed = answer.status == enrichtypes.Failed || result.Retryable
		answer.busy = answer.failed && !result.BusyUntil.IsZero()
		if answer.busy {
			s.pauseRetries(result.BusyUntil)
		}
	}
	// Publish diagnostics only after the claim was committed successfully.
	if err == nil && !closed && result.Reason != "" {
		s.enrichmentMu.Lock()
		if s.enrichmentReasons == nil || len(s.enrichmentReasons) >= 4096 {
			s.enrichmentReasons = make(map[enrichmentReasonKey]string)
		}
		s.enrichmentReasons[enrichmentReasonKey{c.profile, c.occurrence, d.Source, instanceKey}] = result.Reason
		s.enrichmentMu.Unlock()
	}
	return answer, closed, err
}

// logEnrichmentFailure reports a failed or partial lookup; the last allowed pass is a warning.
func logEnrichmentFailure(ctx context.Context, c enrichmentClaim, provider string, chain enrichtypes.Chain, result enrichtypes.Result) {
	reason := cmp.Or(result.Failure, result.Reason, "provider_failed")
	event := logger.FromContext(ctx).Info()
	message := "Enrichment lookup failed"
	if c.attempts >= enrichmentMaxAttempts {
		event = logger.FromContext(ctx).Warn()
		message = "Enrichment lookup failed on the last attempt"
	}
	event.Str("provider", provider).Str("chain", string(chain)).Str("reason", reason).
		Int32("profile_id", c.profile).Int64("occurrence_id", c.occurrence).Int("attempt", c.attempts).Msg(message)
}

// writeDescriptiveDeclaration retains one observation per profile, entity, source and value.
// observed_at is the time the value was first observed; repeated observations do not overwrite it.
// The instance is stored as the caller passes it (the credential-free key for MusicBrainz, the
// service's own value otherwise); the key is used only for comparisons, which also match legacy
// rows kept under the raw URL (ISSUE-226).
func writeDescriptiveDeclaration(ctx context.Context, tx *sql.Conn, c enrichmentClaim, instance string, d enrichtypes.Declaration) error {
	if instance == "" || d.Source == "" || strings.TrimSpace(d.Value) == "" || d.ObservedAt.IsZero() {
		return nil
	}
	key := enrichtypes.InstanceKey(instance)
	allowed := false
	switch d.Entity {
	case "recording":
		allowed = slices.Contains([]string{"genre", "tag", "recording_year", "isrc", "bpm", "first_recording_date"}, d.Field)
	case "release":
		allowed = slices.Contains([]string{"genre", "tag", "release_date", "first_release_date"}, d.Field)
	case "artist":
		allowed = slices.Contains([]string{"genre", "tag", "artist_origin_country"}, d.Field) && c.artists[d.Name] != 0
	}
	if !allowed {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO metadata_sources(source,instance) VALUES(?,?)`, d.Source, instance); err != nil {
		return err
	}
	var artist, occurrence, release any
	switch d.Entity {
	case "recording":
		occurrence = c.occurrence
	case "release":
		var id sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT release_id FROM occurrences WHERE id=?`, c.occurrence).Scan(&id); err != nil {
			return err
		}
		if !id.Valid {
			return nil
		}
		release = id.Int64
	case "artist":
		artist = c.artists[d.Name]
	}
	// Resolve a single source row: prefer the row already keyed by the current instance and fall
	// back to a legacy row recorded with the raw URL, so one observation never fans out across
	// both (ISSUE-226).
	query := `INSERT OR IGNORE INTO descriptive_metadata(profile_id,artist_id,occurrence_id,release_id,source_id,kind,value,observed_at)
 SELECT ?,?,?,?,(SELECT id FROM metadata_sources WHERE source=? AND instance_key(instance)=? ORDER BY (instance=?) DESC, id LIMIT 1),?,?,?`
	args := []any{c.profile, artist, occurrence, release, d.Source, key, key, d.Field, strings.TrimSpace(d.Value), d.ObservedAt.UTC().Format(time.RFC3339Nano)}
	if d.Source == enrichtypes.MusicBrainzDescriptor.Source && (d.Field == "genre" || d.Field == "tag") {
		limit := 2
		column, entityID := "", any(nil)
		switch d.Entity {
		case "recording":
			if d.Field == "tag" {
				return nil
			}
			limit, column, entityID = 1, "occurrence_id", occurrence
		case "release":
			column, entityID = "release_id", release
		case "artist":
			column, entityID = "artist_id", artist
		}
		query += ` WHERE (SELECT count(*) FROM descriptive_metadata m JOIN metadata_sources existing ON existing.id=m.source_id WHERE m.profile_id=? AND existing.source=? AND m.kind=? AND m.` + column + `=?) < ?`
		args = append(args, c.profile, d.Source, d.Field, entityID, limit)
		query += ` AND NOT EXISTS (SELECT 1 FROM descriptive_metadata m JOIN metadata_sources existing ON existing.id=m.source_id WHERE m.profile_id=? AND existing.source=? AND m.kind=? AND m.` + column + `=? AND m.value=?)`
		args = append(args, c.profile, d.Source, d.Field, entityID, strings.TrimSpace(d.Value))
	} else if d.Source == enrichtypes.MusicBrainzDescriptor.Source {
		column, entityID := "", any(nil)
		switch d.Entity {
		case "recording":
			column, entityID = "occurrence_id", occurrence
		case "release":
			column, entityID = "release_id", release
		case "artist":
			column, entityID = "artist_id", artist
		}
		query += ` WHERE NOT EXISTS (SELECT 1 FROM descriptive_metadata m JOIN metadata_sources existing ON existing.id=m.source_id WHERE m.profile_id=? AND existing.source=? AND m.kind=? AND m.` + column + `=? AND m.value=?)` //nolint:gosec // column is a constant chosen by the switch
		args = append(args, c.profile, d.Source, d.Field, entityID, strings.TrimSpace(d.Value))
	}
	_, err := tx.ExecContext(ctx, query, args...)
	return err
}

// writeMBIDDeclaration stores one declared MusicBrainz ID for the recording, for exactly one
// linked artist or for the album. Descriptive fields are stored separately by writeDescriptiveDeclaration.
// An album ID (#85) is a declaration of this profile only: it is never written to the shared
// releases row, never stored when the catalog or the listen already has an album ID, and stored
// once per album, source and value, whichever track brought it.
// The instance is stored exactly as the caller passes it: the credential-free key for MusicBrainz,
// the service's own value for the other sources (ISSUE-226).
func writeMBIDDeclaration(ctx context.Context, tx *sql.Conn, c enrichmentClaim, event string, original ingest.Snapshot,
	missingArtists []string, instance string, declaration enrichtypes.Declaration) error {
	id, err := uuid.Parse(declaration.Value)
	if err != nil || id == uuid.Nil || declaration.Field != "musicbrainz_id" || declaration.ObservedAt.IsZero() || instance == "" {
		return nil
	}
	at := declaration.ObservedAt.UTC().Format(time.RFC3339Nano)
	switch declaration.Entity {
	case "recording":
		if uuidFromSnapshot(original.Recording, original.MappedRecording) != uuid.Nil {
			return nil
		}
		_, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO metadata_values(profile_id,recording_id,occurrence_id,event_id,kind,instance,value,source,observed_at)
			SELECT ?,r.id,o.id,?,'mbid',?,?,?,? FROM occurrences o JOIN recordings r ON r.id=o.recording_id
			WHERE o.id=? AND r.id=? AND r.musicbrainz_id IS NULL`, c.profile, event, instance, id.String(), declaration.Source, at, c.occurrence, c.recording)
	case "release":
		if uuidFromSnapshot(original.ReleaseMBID, original.MappedReleaseMBID) != uuid.Nil {
			return nil
		}
		_, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO metadata_values(profile_id,release_id,event_id,kind,instance,value,source,observed_at)
			SELECT ?1,o.release_id,?2,'mbid',?3,?4,?5,?6 FROM occurrences o JOIN releases r ON r.id=o.release_id
			WHERE o.id=?7 AND r.musicbrainz_id IS NULL AND NOT EXISTS(SELECT 1 FROM metadata_values m
			 WHERE m.profile_id=?1 AND m.release_id=o.release_id AND m.kind='mbid' AND m.instance=?3 AND m.value=?4 AND m.source=?5)`,
			c.profile, event, instance, id.String(), declaration.Source, at, c.occurrence)
	case "artist":
		if !slices.Contains(missingArtists, declaration.Name) {
			return nil
		}
		expected := c.artists[declaration.Name]
		if expected == 0 {
			return nil
		}
		// Match only one linked artist with the exact observed credit, never by list position.
		_, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO metadata_values(profile_id,artist_id,event_id,kind,instance,value,source,observed_at)
			SELECT ?,a.id,?,'mbid',?,?,?,? FROM artists a WHERE a.musicbrainz_id IS NULL AND a.id=? AND a.id IN (
			 SELECT artist_id FROM occurrence_credits WHERE occurrence_id=? AND name=? AND artist_id IS NOT NULL
			 UNION SELECT at.artist_id FROM artist_tracks at JOIN artist_aliases aa ON aa.artist_id=at.artist_id
			 WHERE at.track_id=? AND aa.alias=? COLLATE BINARY)
			AND 1=(SELECT count(DISTINCT artist_id) FROM (
			 SELECT artist_id FROM occurrence_credits WHERE occurrence_id=? AND name=? AND artist_id IS NOT NULL
			 UNION SELECT at.artist_id FROM artist_tracks at JOIN artist_aliases aa ON aa.artist_id=at.artist_id
			WHERE at.track_id=? AND aa.alias=? COLLATE BINARY))`, c.profile, event, instance, id.String(), declaration.Source, at, expected,
			c.occurrence, declaration.Name, c.occurrence, declaration.Name, c.occurrence, declaration.Name, c.occurrence, declaration.Name)
	}
	return err
}

// closeEnrichment folds the answers of this pass into the receipt job. The first recorded instance
// wins, as it did when a single provider owned the job.
func (s *Sqlite) closeEnrichment(ctx context.Context, c enrichmentClaim, answers []enrichmentAnswer) error {
	status, instance := enrichtypes.Disabled, ""
	refund, spent := false, false
	for _, answer := range answers {
		status = combinedEnrichmentStatus(status, answer.status)
		if instance == "" {
			instance = answer.instance
		}
		refund = refund || answer.busy
		spent = spent || (answer.failed && !answer.busy)
	}
	return s.withIngestWriter(ctx, func(tx *sql.Conn) error {
		if s.reconsultChanged(c) {
			return restartReconsult(ctx, tx, c)
		}
		// A recovered claim spent no attempt, so it has none to give back.
		if refund && !spent && !strings.HasSuffix(c.lease, ":recovery") {
			// The source was overloaded, which says nothing about this receipt (ISSUE-402).
			if _, err := tx.ExecContext(ctx, `UPDATE enrichment_jobs SET attempts=max(attempts-1,0) WHERE receipt_id=? AND state='working' AND lease=?`, c.receipt, c.lease); err != nil {
				return err
			}
		}
		if err := finishClaimedEnrichment(ctx, tx, c, string(status), instance); err != nil {
			return err
		}
		// Only release requests that this pass has observed while holding the writer lock.
		s.releaseReconsultBypass(c)
		return nil
	})
}

// deleteSuccessfulRuns keeps completed jobs compact; found declarations are already durable and
// these rows are needed only until the job finishes or is recovered.
func deleteSuccessfulRuns(ctx context.Context, tx *sql.Conn, receipt string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM enrichment_provider_runs WHERE receipt_id=? AND state='found'`, receipt)
	return err
}

// finishClaimedEnrichment removes successful runs only for the lease that actually closed the job.
func finishClaimedEnrichment(ctx context.Context, tx *sql.Conn, c enrichmentClaim, state, instance string) error {
	result, err := tx.ExecContext(ctx, `UPDATE enrichment_jobs SET state=?,instance=nullif(?,''),lease=NULL,lease_until=NULL WHERE receipt_id=? AND state='working' AND lease=? AND lease_until>?`, state, instance, c.receipt, c.lease, time.Now().Unix())
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil || n == 0 {
		return err
	}
	// Keep partial successes resumable; metadata_retries identifies unfinished source work. The
	// retry waits longer after each pass and stops at enrichmentMaxAttempts (ISSUE-397).
	if _, err := tx.ExecContext(ctx, `UPDATE enrichment_jobs SET lease='metadata-retry',lease_until=?+`+enrichmentRetryDelay+`
 WHERE receipt_id=? AND state='found' AND EXISTS(
 SELECT 1 FROM metadata_retries WHERE profile_id=? AND occurrence_id=?)`, time.Now().Unix(), c.receipt, c.profile, c.occurrence); err != nil {
		return err
	}
	return deleteSuccessfulRuns(ctx, tx, c.receipt)
}
