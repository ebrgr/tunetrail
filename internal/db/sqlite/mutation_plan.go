package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/ebrgr/tunetrail/internal/db"
	sqlite3 "modernc.org/sqlite"
)

// catalogFingerprint covers both stored credits and the tracks underlying derived participation.
// It conservatively covers the complete catalog and listening history.
// This may cause an unrelated concurrent change to require a fresh confirmation.
func catalogFingerprint(ctx context.Context, tx *sql.Tx, p db.CatalogPlan) (string, error) {
	h := sha256.New()
	enc := json.NewEncoder(h)
	// The cleanup side is part of the reviewed operation, not an editable confirmation field.
	if err := enc.Encode([]any{p.Action, p.Kind, p.From, p.To, p.ReplaceImage, p.ClearSourceMBID, p.ClearDestinationMBID}); err != nil {
		return "", err
	}
	for _, q := range []string{
		`SELECT id,musicbrainz_id,image,image_source FROM artists ORDER BY id`,
		`SELECT artist_id,alias,source,is_primary FROM artist_aliases ORDER BY artist_id,alias`,
		`SELECT id,musicbrainz_id,image,image_source,various_artists FROM releases ORDER BY id`,
		`SELECT release_id,alias,source,is_primary FROM release_aliases ORDER BY release_id,alias`,
		`SELECT artist_id,release_id,is_primary FROM artist_releases ORDER BY artist_id,release_id`,
		`SELECT id,musicbrainz_id,release_id,duration FROM tracks ORDER BY id`,
		`SELECT track_id,alias,source,is_primary FROM track_aliases ORDER BY track_id,alias`,
		`SELECT artist_id,track_id,is_primary FROM artist_tracks ORDER BY artist_id,track_id`,
		`SELECT occurrence_id,position,artist_id,name FROM occurrence_credits ORDER BY occurrence_id,position`,
		`SELECT profile_id,event_id,track_id,listened_at,client FROM listens ORDER BY profile_id,event_id`,
		`SELECT id,recording_id,release_id,presented_title FROM occurrences ORDER BY id`,
		`SELECT id,musicbrainz_id FROM recordings ORDER BY id`,
		`SELECT id,slug,display_name FROM listening_profiles ORDER BY id`,
	} {
		if err := enc.Encode(q); err != nil {
			return "", err
		}
		rows, err := tx.QueryContext(ctx, q)
		if err != nil {
			return "", err
		}
		cols, err := rows.Columns()
		if err != nil {
			rows.Close()
			return "", err
		}
		for rows.Next() {
			vals := make([]any, len(cols))
			ptr := make([]any, len(cols))
			for i := range vals {
				ptr[i] = &vals[i]
			}
			if err = rows.Scan(ptr...); err != nil {
				rows.Close()
				return "", err
			}
			if err = enc.Encode(vals); err != nil {
				rows.Close()
				return "", err
			}
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return "", err
		}
		if err = rows.Close(); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// planCatalogIn probes source/destination credits directly before counting shared catalog impact.
func planCatalogIn(ctx context.Context, tx *sql.Tx, p db.CatalogPlan) (db.CatalogPlan, error) {
	// Only merge and split can be reviewed; legacy global deletes are rejected before any lookup.
	if p.From <= 0 || (p.Action != "merge" && p.Action != "split") || (p.Action == "merge" && (p.To <= 0 || p.From == p.To)) ||
		(p.Action == "split" && (p.Kind != "track" || p.To != 0 || p.ReplaceImage)) || ((p.ClearSourceMBID || p.ClearDestinationMBID) && (p.Kind != "track" || p.Action != "merge")) || (p.ClearSourceMBID && p.ClearDestinationMBID) {
		return p, db.ErrInvalidInput
	}
	p.Profiles = nil
	p.DestinationProfiles = nil
	p.AffectedTrackIDs = nil
	p.DuplicateListens = 0
	p.SourceAliases = nil
	p.DestinationAliases = nil
	p.SourceArtists = nil
	p.DestinationArtists = nil
	var table, aliases, foreign string
	switch p.Kind {
	case "artist":
		table, aliases, foreign = "artists", "artist_aliases", "artist_id"
	case "album":
		table, aliases, foreign = "releases", "release_aliases", "release_id"
	case "track":
		table, aliases, foreign = "tracks", "track_aliases", "track_id"
		if p.ReplaceImage {
			return p, db.ErrInvalidInput
		}
	default:
		return p, db.ErrInvalidInput
	}
	name := func(id int32) (string, string, string, error) {
		q := `SELECT COALESCE((SELECT alias FROM ` + aliases + ` WHERE ` + foreign + `=x.id AND is_primary=1 LIMIT 1),''),`
		if p.Kind == "track" {
			// An occurrence can have its own title and no release or legacy bridge.
			q = `SELECT COALESCE(x.presented_title,(SELECT alias FROM track_aliases WHERE track_id=x.legacy_track_id AND is_primary=1 LIMIT 1),''),
				COALESCE(r.image,''),COALESCE(rec.musicbrainz_id,'') FROM occurrences x
				JOIN recordings rec ON rec.id=x.recording_id LEFT JOIN releases r ON r.id=x.release_id WHERE x.id=?`
		} else {
			q += `COALESCE(x.image,''),COALESCE(x.musicbrainz_id,'') FROM ` + table + ` x WHERE x.id=?`
		}
		var n, img, mbid string
		e := tx.QueryRowContext(ctx, q, id).Scan(&n, &img, &mbid)
		if errors.Is(e, sql.ErrNoRows) {
			return "", "", "", db.ErrNotFound
		}
		return n, img, mbid, e
	}
	var err error
	p.SourceName, p.SourceImage, p.SourceMBID, err = name(p.From)
	if err != nil {
		return p, err
	}
	if p.Action == "split" || p.ClearSourceMBID || p.ClearDestinationMBID {
		// Cleanup is limited to the explicitly reviewed standalone occurrence on either side.
		clearID := p.From
		if p.ClearDestinationMBID {
			clearID = p.To
		}
		// Only standalone occurrences own a recording identity apart from the legacy track bridge.
		var standalone bool
		var siblings int64
		if err = tx.QueryRowContext(ctx, `SELECT o.legacy_track_id IS NULL,(SELECT count(*) FROM occurrences x
			WHERE x.recording_id=o.recording_id AND x.id<>o.id) FROM occurrences o WHERE o.id=?`, clearID).Scan(&standalone, &siblings); err != nil {
			return p, err
		}
		if !standalone {
			return p, db.ErrInvalidInput
		}
		if p.Action == "split" && siblings == 0 {
			return p, db.ErrConflict
		}
	}
	if p.Action == "merge" {
		p.DestinationName, p.DestinationImage, p.DestinationMBID, err = name(p.To)
		if err != nil {
			return p, err
		}
	}
	getAliases := func(id int32) ([]string, error) {
		rows, e := tx.QueryContext(ctx, `SELECT alias FROM `+aliases+` WHERE `+foreign+`=? ORDER BY is_primary DESC,alias`, id) //nolint:gosec // aliases and foreign are constants chosen by the switch
		if e != nil {
			return nil, e
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var a string
			if e = rows.Scan(&a); e != nil {
				return nil, e
			}
			out = append(out, a)
		}
		return out, rows.Err()
	}
	p.SourceAliases, err = getAliases(p.From)
	if err != nil {
		return p, err
	}
	if p.Action == "merge" {
		p.DestinationAliases, err = getAliases(p.To)
		if err != nil {
			return p, err
		}
	}
	getArtists := func(id int32) ([]db.CatalogImpactArtist, error) {
		var rel, col string
		if p.Kind == "album" {
			rel, col = albumArtistRelations, "release_id"
		} else if p.Kind == "track" {
			rel, col = occurrenceArtistRelations, "track_id"
		} else {
			return nil, nil
		}
		query := `SELECT r.artist_id,COALESCE((SELECT alias FROM artist_aliases WHERE artist_id=r.artist_id AND is_primary=1 LIMIT 1),''),r.is_primary FROM ` + rel + ` r WHERE r.` + col + `=? ORDER BY r.artist_id` //nolint:gosec // rel and col are constants chosen by the kind
		args := []any{id}
		if p.Kind == "track" {
			query = occurrenceArtistCredits
			args = append(args, id)
		}
		rows, e := tx.QueryContext(ctx, query, args...)
		if e != nil {
			return nil, e
		}
		defer rows.Close()
		var out []db.CatalogImpactArtist
		for rows.Next() {
			var a db.CatalogImpactArtist
			if e = rows.Scan(&a.ID, &a.Name, &a.Primary); e != nil {
				return nil, e
			}
			out = append(out, a)
		}
		return out, rows.Err()
	}
	p.SourceArtists, err = getArtists(p.From)
	if err != nil {
		return p, err
	}
	if p.Action == "merge" {
		p.DestinationArtists, err = getArtists(p.To)
		if err != nil {
			return p, err
		}
	}

	// Source-linked tracks determine the personal histories affected by merge or split.
	var tracks string
	var args []any
	switch p.Kind {
	case "track":
		tracks = `SELECT id FROM occurrences WHERE id=?`
		if p.Action == "merge" {
			tracks = `SELECT id FROM occurrences WHERE recording_id=(SELECT recording_id FROM occurrences WHERE id=?)`
		}
		args = []any{p.From}
	case "album":
		tracks = `SELECT id FROM tracks WHERE release_id=?`
		args = []any{p.From}
	case "artist":
		// Album-level artist relationships also affect listeners of those tracks.
		tracks = `SELECT track_id FROM artist_tracks WHERE artist_id=? UNION SELECT occurrence_id FROM occurrence_credits WHERE artist_id=? UNION SELECT id FROM tracks WHERE release_id IN (SELECT release_id FROM artist_releases WHERE artist_id=?)`
		args = []any{p.From, p.From, p.From}
		// The merge also changes exact unresolved credits made unique by removing the source.
		if p.Action == "merge" {
			tracks += ` UNION SELECT occurrence_id FROM (` + mergedStandaloneCredits() + `)`
			args = append(args, p.From, p.To, p.From, p.To)
		}

	}
	count := func(q string, a ...any) (int64, error) {
		var n int64
		e := tx.QueryRowContext(ctx, q, a...).Scan(&n)
		return n, e
	}
	trackRows, e := tx.QueryContext(ctx, `SELECT id FROM occurrences WHERE id IN (`+tracks+`) ORDER BY id`, args...) //nolint:gosec // tracks is constant text chosen by the kind
	if e != nil {
		return p, e
	}
	for trackRows.Next() {
		var id int32
		if e = trackRows.Scan(&id); e != nil {
			trackRows.Close()
			return p, e
		}
		p.AffectedTrackIDs = append(p.AffectedTrackIDs, id)
	}
	if e = trackRows.Err(); e != nil {
		trackRows.Close()
		return p, e
	}
	trackRows.Close()
	p.SourceTracks, err = count(`SELECT COUNT(*) FROM (`+tracks+`)`, args...)
	if err != nil {
		return p, err
	}
	p.SourceListens, err = count(`SELECT COUNT(*) FROM listens WHERE track_id IN (`+tracks+`)`, args...)
	if err != nil {
		return p, err
	}
	switch p.Kind {
	case "artist":
		p.SourceAlbums, err = count(`SELECT COUNT(*) FROM `+albumArtistRelations+` WHERE artist_id=?`, p.From)
	case "album":
		p.SourceAlbums = 1
	case "track":
		p.SourceAlbums = 1
	}
	if err != nil {
		return p, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT p.id,p.display_name,COUNT(*) FROM listens l JOIN listening_profiles p ON p.id=l.profile_id WHERE l.track_id IN (`+tracks+`) GROUP BY p.id,p.display_name ORDER BY p.id`, args...) //nolint:gosec // tracks is constant text chosen by the kind
	if err != nil {
		return p, err
	}
	for rows.Next() {
		var x db.CatalogImpactProfile
		if err = rows.Scan(&x.ID, &x.Name, &x.Listens); err != nil {
			rows.Close()
			return p, err
		}
		p.Profiles = append(p.Profiles, x)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return p, err
	}
	rows.Close()
	if p.Action == "merge" || p.Action == "split" {
		var destinationTracks string
		var destArgs []any
		switch p.Kind {
		case "artist":
			destinationTracks = `SELECT track_id FROM artist_tracks WHERE artist_id=? UNION SELECT occurrence_id FROM occurrence_credits WHERE artist_id=? UNION SELECT id FROM tracks WHERE release_id IN (SELECT release_id FROM artist_releases WHERE artist_id=?)`
			destArgs = []any{p.To, p.To, p.To}
		case "album":
			destinationTracks = `SELECT id FROM tracks WHERE release_id=?`
			destArgs = []any{p.To}
		case "track":
			destinationTracks = `SELECT id FROM occurrences WHERE recording_id=(SELECT recording_id FROM occurrences WHERE id=?)`
			destArgs = []any{p.To}
			if p.Action == "split" {
				// A split lists the occurrences that keep the recording.
				destinationTracks += ` AND id<>?`
				destArgs = []any{p.From, p.From}
			}
		}
		destRows, e := tx.QueryContext(ctx, `SELECT p.id,p.display_name,COUNT(*) FROM listens l JOIN listening_profiles p ON p.id=l.profile_id WHERE l.track_id IN (`+destinationTracks+`) GROUP BY p.id,p.display_name ORDER BY p.id`, destArgs...) //nolint:gosec // destinationTracks is constant text chosen by the kind
		if e != nil {
			return p, e
		}
		for destRows.Next() {
			var x db.CatalogImpactProfile
			if e = destRows.Scan(&x.ID, &x.Name, &x.Listens); e != nil {
				destRows.Close()
				return p, e
			}
			p.DestinationProfiles = append(p.DestinationProfiles, x)
		}
		if e = destRows.Err(); e != nil {
			destRows.Close()
			return p, e
		}
		destRows.Close()
	}
	// The release guard protects any source occurrence linked to a receipt, across all profiles.
	p.AlbumMergeLinkedReceipts, p.AlbumMergeReversible = false, false
	if p.Kind == "album" && p.Action == "merge" {
		if p.AlbumMergeLinkedReceipts, err = albumHasLinkedReceipts(ctx, tx, p.From); err != nil {
			return p, fmt.Errorf("check source album receipts: %w", err)
		}
		// Only the album that disappears is guarded, so the other direction may still work.
		if p.AlbumMergeLinkedReceipts {
			linked, err := albumHasLinkedReceipts(ctx, tx, p.To)
			if err != nil {
				return p, fmt.Errorf("check destination album receipts: %w", err)
			}
			p.AlbumMergeReversible = !linked
		}
	}
	p.Fingerprint, err = catalogFingerprint(ctx, tx, p)
	return p, err
}

// PreviewCatalogMutation reads review information in one SQLite transaction.
func (s *Sqlite) PreviewCatalogMutation(ctx context.Context, p db.CatalogPlan) (db.CatalogPlan, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return p, err
	}
	defer tx.Rollback()
	p, err = planCatalogIn(ctx, tx, p)
	if err != nil {
		return p, err
	}
	if err = tx.Commit(); err != nil {
		return p, err
	}
	return p, nil
}

// staleWriteConflict maps SQLite snapshot/write-lock races to an explicit re-review.
func staleWriteConflict(err error) error {
	var sqliteErr *sqlite3.Error
	if errors.As(err, &sqliteErr) && (sqliteErr.Code()&255 == 5 || sqliteErr.Code()&255 == 6) {
		return fmt.Errorf("%w: concurrent catalog change", db.ErrConflict)
	}
	return err
}

// albumHasLinkedReceipts reports whether moving the album's tracks would hit the release guard.
func albumHasLinkedReceipts(ctx context.Context, tx *sql.Tx, album int32) (bool, error) {
	var linked bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM occurrences o
		JOIN listens l ON l.track_id=o.id
		JOIN ingest_events e ON (e.profile_id,e.event_id)=(l.profile_id,l.event_id)
		WHERE o.release_id=? AND o.legacy_track_id IS NOT NULL
	)`, album).Scan(&linked)
	return linked, err
}

// ApplyCatalogMutation recalculates the review and changes the catalog inside the same transaction.
func (s *Sqlite) ApplyCatalogMutation(ctx context.Context, p db.CatalogPlan) error {
	if len(p.Fingerprint) != 64 || strings.TrimSpace(p.Fingerprint) != p.Fingerprint {
		return db.ErrInvalidInput
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Acquire the writer before the comparison, so that only a change of the reviewed data asks for a
	// new review. A busy database here says nothing about that data and is reported as it is (#164).
	if _, err := tx.ExecContext(ctx, `UPDATE recordings SET id=id WHERE 0`); err != nil {
		return fmt.Errorf("catalog operation: acquire writer: %w", err)
	}
	current, err := planCatalogIn(ctx, tx, p)
	if errors.Is(err, db.ErrNotFound) {
		return db.ErrConflict
	}
	if err != nil {
		return err
	}
	// A newly linked source listen explains why another review cannot make this merge possible.
	if current.AlbumMergeLinkedReceipts {
		return db.ErrAlbumMergeLinkedReceipts
	}
	if current.Fingerprint != p.Fingerprint {
		return db.ErrConflict
	}
	if p.Action == "merge" {
		switch p.Kind {
		case "artist":
			err = mergeArtistsIn(ctx, tx, p.From, p.To, p.ReplaceImage)
		case "album":
			err = mergeAlbumsIn(ctx, tx, p.From, p.To, p.ReplaceImage)
		case "track":
			if p.ClearSourceMBID || p.ClearDestinationMBID {
				// Reuse the recording cleanup without changing the requested merge direction.
				clearID, replaced := p.From, p.SourceMBID
				if p.ClearDestinationMBID {
					clearID, replaced = p.To, p.DestinationMBID
				}
				err = clearOccurrenceMBIDIn(ctx, tx, int64(clearID))
				if err == nil {
					err = s.forgetOccurrenceAnswers(ctx, tx, int64(clearID), replaced)
				}
			}
			if err == nil {
				err = mergeTracksIn(ctx, tx, p.From, p.To)
			}
		}
	} else if p.Action == "split" {
		err = splitOccurrenceIn(ctx, tx, int64(p.From))
		if err == nil {
			err = s.forgetOccurrenceAnswers(ctx, tx, int64(p.From), p.SourceMBID)
		}
	} else {
		return db.ErrInvalidInput
	}
	if err != nil {
		return staleWriteConflict(fmt.Errorf("catalog operation: %w", err))
	}
	return staleWriteConflict(tx.Commit())
}
