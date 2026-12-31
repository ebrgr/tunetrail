package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/google/uuid"
)

// A playing-now notice reaches the catalog through the functions that resolve a listen, so both choose and
// create the same track (#152). A notice has no receipt: nothing here writes a listen, a receipt, a
// recorded normalization, enrichment work or a relay intent.

// playbackReceipt prepares a notice as the resolver prepares a player listen: the active server rules run
// on the received text, and their result is not stored.
func playbackReceipt(ctx context.Context, conn *sql.Conn, profile int32, snapshot ingest.Snapshot) (claimedReceipt, error) {
	r := claimedReceipt{profile: profile, source: ingest.ShadowSourceListenBrainz, client: snapshot.Client, snapshot: comparableSnapshot(snapshot)}
	rules, err := metadataRules(ctx, conn, " AND active=1")
	if err != nil {
		return r, err
	}
	if correction := ingest.Normalize(snapshot, rules).Result; correction != nil {
		received := r.snapshot
		r.received, r.snapshot = &received, correction.Apply(received)
	}
	return r, nil
}

// IdentifyPlayback returns the track that the history rules give to a notice, or zero when they find none,
// find several, or need MusicBrainz to choose. It only reads the local catalog and takes no writer lock.
func (s *Sqlite) IdentifyPlayback(ctx context.Context, profile int32, snapshot ingest.Snapshot) (int32, error) {
	var track int32
	err := s.withIngestReader(ctx, func(conn *sql.Conn) error {
		r, err := playbackReceipt(ctx, conn, profile, snapshot)
		if err != nil || unidentifiableSnapshot(r.snapshot) {
			return err
		}
		identity, _, err := identifyReceipt(ctx, conn, r, occurrenceProof{profile: profile, aliasSource: "Canonical"})
		if err != nil || identity.reason != "" || identity.match.id == 0 {
			return err
		}
		settled, err := releaseSettledLocally(ctx, conn, r.snapshot, identity.match.release)
		if settled {
			track = int32(identity.match.id) //nolint:gosec // catalog IDs are 32-bit in the public model
		}
		return err
	})
	return track, err
}

// releaseSettledLocally reports whether MusicBrainz could not move the match to another album. A declared
// release ID that the matched album does not hold may confirm another edition (#88), so it is left to
// ResolvePlayback, unless the album has no ID and the declared one is unknown to the catalog.
func releaseSettledLocally(ctx context.Context, conn *sql.Conn, snapshot ingest.Snapshot, release int64) (bool, error) {
	declared := uuidFromSnapshot(snapshot.ReleaseMBID, snapshot.MappedReleaseMBID)
	if declared == uuid.Nil || release == 0 {
		return true, nil
	}
	var settled bool
	err := conn.QueryRowContext(ctx, `SELECT CASE WHEN musicbrainz_id IS NULL
		THEN NOT EXISTS (SELECT 1 FROM releases WHERE musicbrainz_id=?1) ELSE musicbrainz_id=?1 END
		FROM releases WHERE id=?2`, declared.String(), release).Scan(&settled)
	return settled, err
}

// ResolvePlayback identifies a notice with the MusicBrainz proof that its listen would use, and creates the
// track when the history would. It reports db.ErrUncertainPlayback, writing nothing, when the history would
// leave the listen pending. No lock is held while MusicBrainz answers: the identification is repeated in the
// write transaction, so a listen or a notice that created the track meanwhile is joined.
func (s *Sqlite) ResolvePlayback(ctx context.Context, profile int32, snapshot ingest.Snapshot, client mbz.MusicBrainzCaller) (db.PlaybackResolution, error) {
	var result db.PlaybackResolution
	var r claimedReceipt
	err := s.withIngestReader(ctx, func(conn *sql.Conn) error {
		var err error
		r, err = playbackReceipt(ctx, conn, profile, snapshot)
		return err
	})
	if err != nil {
		return result, err
	}
	if unidentifiableSnapshot(r.snapshot) {
		return result, db.ErrUncertainPlayback
	}
	// The successful answer is cached for the listen that usually follows. An answer that does not come
	// in time proves nothing, like any other failed lookup.
	proofCtx, cancel := context.WithTimeout(ctx, occurrenceProofTimeout)
	proof := verifyReceipt(proofCtx, r, client, &s.occurrenceProofCache)
	cancel()
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if proof.conflict {
		return result, db.ErrUncertainPlayback
	}
	proof.profile, proof.aliasSource = profile, "Canonical"
	err = s.withIngestReader(ctx, func(conn *sql.Conn) error {
		result, err = resolvePlayback(ctx, conn, r, proof, false)
		return err
	})
	if err != nil || result.TrackID != 0 {
		return result, err
	}
	err = s.withIngestWriter(ctx, func(tx *sql.Conn) error {
		result, err = resolvePlayback(ctx, tx, r, proof, true)
		return err
	})
	if err != nil {
		return db.PlaybackResolution{}, err // A failed commit created nothing.
	}
	return result, nil
}

// resolvePlayback identifies the notice on the caller's transaction and, with create, adds an unknown track.
func resolvePlayback(ctx context.Context, tx *sql.Conn, r claimedReceipt, proof occurrenceProof, create bool) (db.PlaybackResolution, error) {
	var result db.PlaybackResolution
	identity, receivedUsed, err := identifyReceipt(ctx, tx, r, proof)
	if err != nil {
		return result, err
	}
	if identity.reason != "" {
		return result, db.ErrUncertainPlayback
	}
	match, chosen := identity.match, catalogSnapshot(r, identity, receivedUsed)
	if match.id == 0 {
		if !create {
			return result, nil
		}
		// A listen carries no such credit; the notice keeps the mark of the confirmed release.
		chosen.NativeVariousArtists = identity.proof.variousArtists
		newAlbum := chosen.Release != "" && match.release == 0
		var lastArtist int64
		if err := tx.QueryRowContext(ctx, `SELECT coalesce(max(id),0) FROM artists`).Scan(&lastArtist); err != nil {
			return result, err
		}
		if match, err = createOccurrence(ctx, tx, chosen, identity.proof, match); err != nil {
			return result, err
		}
		if newAlbum {
			result.NewAlbum, result.ReleaseConfirmed = int32(match.release), identity.proof.release != "" //nolint:gosec // catalog IDs are 32-bit in the public model
		}
		if result.NewArtists, err = artistsAfter(ctx, tx, lastArtist); err != nil {
			return result, err
		}
	}
	result.TrackID = int32(match.id) //nolint:gosec // catalog IDs are 32-bit in the public model
	result.UnconfirmedArtists, err = unconfirmedArtists(ctx, tx, chosen, match.id)
	return result, err
}

// artistsAfter lists the artists created since the given ID, on the transaction that created them.
func artistsAfter(ctx context.Context, tx *sql.Conn, last int64) ([]int32, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM artists WHERE id>? ORDER BY id`, last)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int32
	for rows.Next() {
		var id int32
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// identifiableArtist fences the artists that may receive a MusicBrainz ID: one without an ID, whose primary
// name no profile import owns, when no other artist holds the declared ID.
const identifiableArtist = `a.musicbrainz_id IS NULL
	AND NOT EXISTS (SELECT 1 FROM artist_aliases p WHERE p.artist_id=a.id AND p.is_primary=1 AND p.source LIKE 'ProfileImport:%')
	AND NOT EXISTS (SELECT 1 FROM artists o WHERE o.musicbrainz_id=?1)`

// unconfirmedArtists pairs the credits of the track that have no MusicBrainz ID with the ID declared for
// them, using the alignment rules of a listen.
func unconfirmedArtists(ctx context.Context, tx *sql.Conn, snapshot ingest.Snapshot, track int64) ([]db.UnconfirmedArtist, error) {
	declared := occurrenceArtistDeclarations(snapshot)
	var result []db.UnconfirmedArtist
	for _, name := range observedCredits(snapshot) {
		id, ok := declared[name]
		if !ok {
			continue
		}
		var artist int32
		err := tx.QueryRowContext(ctx, `SELECT a.id FROM artists a WHERE `+identifiableArtist+`
			AND EXISTS (SELECT 1 FROM artist_aliases n WHERE n.artist_id=a.id AND n.alias=?2)
			AND a.id IN (SELECT artist_id FROM artist_tracks WHERE track_id=?3 UNION ALL SELECT artist_id FROM occurrence_credits WHERE occurrence_id=?3)`,
			id.String(), name, track).Scan(&artist)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		result = append(result, db.UnconfirmedArtist{ID: artist, Name: name, MusicBrainzID: id})
	}
	return result, nil
}

// ConfirmArtist stores the MusicBrainz ID of an artist that still has none, with the other names MusicBrainz
// gives it. A name that another artist already has is left out, so it cannot make a later credit ambiguous.
// It reports whether the ID was stored.
func (s *Sqlite) ConfirmArtist(ctx context.Context, artist int32, id uuid.UUID, names []string) (bool, error) {
	confirmed := false
	err := s.withIngestWriter(ctx, func(tx *sql.Conn) error {
		result, err := tx.ExecContext(ctx, `UPDATE artists AS a SET musicbrainz_id=?1 WHERE a.id=?2 AND `+identifiableArtist, id.String(), artist)
		if err != nil {
			return err
		}
		changed, err := result.RowsAffected()
		if err != nil || changed == 0 {
			return err
		}
		names = slices.Clone(names)
		slices.Sort(names)
		for _, name := range slices.Compact(names) {
			if name = strings.TrimSpace(name); name == "" {
				continue
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO artist_aliases(artist_id,alias,source,is_primary)
				SELECT ?1,?2,'MusicBrainz',0 WHERE NOT EXISTS (SELECT 1 FROM artist_aliases WHERE alias=?2)`, artist, name); err != nil {
				return err
			}
		}
		confirmed = true
		return nil
	})
	return confirmed && err == nil, err
}
