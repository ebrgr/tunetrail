package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/imageurl"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/ebrgr/tunetrail/internal/utils"
	"github.com/google/uuid"
	sqlitecodes "modernc.org/sqlite/lib"
)

// GetArtist excludes other profiles' imported aliases from implicit identity resolution.
func (s *Sqlite) GetArtist(ctx context.Context, opts db.GetArtistOpts) (*models.Artist, error) {
	// Linked occurrence credits contribute once alongside legacy track relations.
	if opts.MusicBrainzID != uuid.Nil {
		var id int32
		err := s.queryRowContext(ctx,
			`SELECT id FROM artists WHERE musicbrainz_id = ? LIMIT 1`, opts.MusicBrainzID.String()).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("GetArtist: by MbzID: %w", db.ErrNotFound)
		}
		if err != nil {
			return nil, fmt.Errorf("GetArtist: by MbzID: %w", err)
		}
		opts.ID = id
	} else if opts.Name != "" {
		var id int32
		err := s.queryRowContext(ctx,
			`SELECT artist_id FROM artist_aliases WHERE alias = ? AND (source NOT LIKE 'ProfileImport:%' OR source=?) LIMIT 1`, opts.Name, db.CatalogAliasSource(ctx)).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("GetArtist: by name: %w", db.ErrNotFound)
		}
		if err != nil {
			return nil, fmt.Errorf("GetArtist: by name: %w", err)
		}
		opts.ID = id
	}

	if err := s.requireRelated(ctx, "artist", opts.ID); err != nil {
		return nil, err
	}

	var mbzID, image, imageSrc sql.NullString
	var name, aliasesConcat sql.NullString
	err := s.queryRowContext(ctx, `
		SELECT a.id, a.musicbrainz_id, a.image, a.image_source, awn.name,
		       group_concat(aa.alias, '||') AS aliases
		FROM artists_with_name awn
		JOIN artists a ON a.id = awn.id
		LEFT JOIN artist_aliases aa ON aa.artist_id = a.id
		WHERE a.id = ?
		GROUP BY a.id`,
		opts.ID,
	).Scan(&opts.ID, &mbzID, &image, &imageSrc, &name, &aliasesConcat)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("GetArtist: %w", db.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("GetArtist: %w", err)
	}
	// Only the requesting profile may see an unambiguous external declaration.
	if !mbzID.Valid && db.ProfileID(ctx) > 0 {
		var claim sql.NullString
		err := s.db.QueryRowContext(ctx, scopedArtistClaim, db.ProfileID(ctx), opts.ID).Scan(&claim)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if err == nil {
			mbzID = claim
		}
	}

	var aliases []string
	if aliasesConcat.Valid && aliasesConcat.String != "" {
		aliases = strings.Split(aliasesConcat.String, "||")
		utils.Unique(&aliases)
	}

	var listenCount int64
	if err := s.queryRowContext(ctx,
		`SELECT COUNT(*) FROM listens l JOIN `+occurrenceArtistRelations+` at2 ON l.track_id = at2.track_id WHERE at2.artist_id = ?`,
		opts.ID).Scan(&listenCount); err != nil {
		return nil, fmt.Errorf("GetArtist: count listens: %w", err)
	}

	// Sum measured playback with a catalog fallback for older listens.
	var timeListened int64
	if err := s.queryRowContext(ctx, `
		SELECT COALESCE(SUM(COALESCE(l.duration_played, t.duration)), 0)
		FROM listens l LEFT JOIN tracks t ON l.track_id = t.id
		JOIN `+occurrenceArtistRelations+` at2 ON l.track_id = at2.track_id
		WHERE at2.artist_id = ?`,
		opts.ID).Scan(&timeListened); err != nil {
		return nil, fmt.Errorf("GetArtist: time listened: %w", err)
	}

	var firstListenUnix int64
	err = s.queryRowContext(ctx, `
		SELECT l.listened_at FROM listens l
		JOIN `+occurrenceArtistRelations+` at2 ON l.track_id = at2.track_id
		WHERE at2.artist_id = ? ORDER BY l.listened_at ASC LIMIT 1`,
		opts.ID).Scan(&firstListenUnix)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("GetArtist: first listen: %w", err)
	}

	var rank int64
	// Count each occurrence once before attributing its events to distinct artists.
	if err := s.queryRowContext(ctx, `WITH OccurrenceCounts AS MATERIALIZED (
        SELECT track_id,COUNT(*) AS listen_count FROM listens GROUP BY track_id
    ), ArtistCounts AS (
        SELECT a.artist_id,SUM(l.listen_count) AS listen_count
        FROM OccurrenceCounts l JOIN `+occurrenceArtistRelations+` a ON a.track_id=l.track_id
        GROUP BY a.artist_id
    ) SELECT rank FROM (
        SELECT artist_id,RANK() OVER (ORDER BY listen_count DESC) AS rank FROM ArtistCounts
    ) WHERE artist_id=?`,
		opts.ID).Scan(&rank); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("GetArtist: rank: %w", err)
	}

	return &models.Artist{
		ID:           opts.ID,
		MbzID:        parseNullableUUID(mbzID),
		Name:         name.String,
		Aliases:      aliases,
		Image:        imageurl.List(ctx, parseNullableUUID(image)),
		ListenCount:  listenCount,
		TimeListened: timeListened,
		FirstListen:  firstListenUnix,
		AllTimeRank:  rank,
	}, nil
}

// SaveArtist keeps owner-import identities out of the global MBID namespace.
// OnlyIfAbsent never creates an artist that another writer added after the caller's lookup (#102).
func (s *Sqlite) SaveArtist(ctx context.Context, opts db.SaveArtistOpts) (*models.Artist, error) {
	if db.ImportedCatalogProfile(ctx) > 0 {
		opts.MusicBrainzID = uuid.Nil
	}
	names := append([]string{opts.Name}, opts.Aliases...) // As the caller looked them up.
	opts.Name = strings.TrimSpace(opts.Name)
	if opts.Name == "" {
		return nil, errors.New("SaveArtist: name must not be blank")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("SaveArtist: BeginTx: %w", err)
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx,
		`INSERT INTO artists (musicbrainz_id, image, image_source) VALUES (?,?,?)`,
		nullableUUID(&opts.MusicBrainzID), nullableUUID(&opts.Image),
		sql.NullString{String: opts.ImageSrc, Valid: opts.ImageSrc != ""},
	)
	if err != nil {
		if opts.OnlyIfAbsent && matchesSQLiteError(err, sqlitecodes.SQLITE_CONSTRAINT_UNIQUE, "artists.musicbrainz_id") {
			return nil, fmt.Errorf("SaveArtist: %w", db.ErrCatalogChanged)
		}
		return nil, fmt.Errorf("SaveArtist: insert: %w", err)
	}
	// The insert took the write lock and the new row has no alias yet, so a match is another artist.
	if opts.OnlyIfAbsent {
		changed, err := artistAppeared(ctx, tx, names, opts.MusicBrainzID != uuid.Nil)
		if err != nil {
			return nil, fmt.Errorf("SaveArtist: repeat lookup: %w", err)
		}
		if changed {
			return nil, fmt.Errorf("SaveArtist: %w", db.ErrCatalogChanged)
		}
	}
	id64, _ := res.LastInsertId()
	id := int32(id64)

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO artist_aliases (artist_id, alias, source, is_primary) VALUES (?,?,?,1)`,
		id, opts.Name, db.ImportedAliasSource(ctx, "Canonical")); err != nil {
		return nil, fmt.Errorf("SaveArtist: canonical alias: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("SaveArtist: commit: %w", err)
	}

	artist := &models.Artist{
		ID:      id,
		Name:    opts.Name,
		Aliases: []string{opts.Name},
	}
	if opts.MusicBrainzID != uuid.Nil {
		u := opts.MusicBrainzID
		artist.MbzID = &u
	}

	if len(opts.Aliases) > 0 {
		if err := s.SaveArtistAliases(ctx, id, opts.Aliases, "MusicBrainz"); err != nil {
			return nil, fmt.Errorf("SaveArtist: SaveArtistAliases: %w", err)
		}
		artist.Aliases = opts.Aliases
	}
	return artist, nil
}

// artistAppeared repeats GetArtist's name lookup for every name of a new artist. As in the
// MusicBrainz alias match, a named artist bound to another MBID does not stop one with its own (#102).
func artistAppeared(ctx context.Context, tx *sql.Tx, names []string, identified bool) (bool, error) {
	for _, name := range names {
		var bound bool
		err := tx.QueryRowContext(ctx, `SELECT musicbrainz_id IS NOT NULL FROM artists WHERE id=(
			SELECT artist_id FROM artist_aliases WHERE alias = ? AND (source NOT LIKE 'ProfileImport:%' OR source=?) LIMIT 1)`,
			name, db.CatalogAliasSource(ctx)).Scan(&bound)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return false, err
		}
		if !bound || !identified {
			return true, nil
		}
	}
	return false, nil
}

// SaveArtistAliases retains owner-import provenance for every alias.
// A failed read of the existing aliases stops before anything is written (#86).
func (s *Sqlite) SaveArtistAliases(ctx context.Context, id int32, aliases []string, source string) error {
	source = db.ImportedAliasSource(ctx, source)
	if id == 0 {
		return errors.New("SaveArtistAliases: artist id not specified")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("SaveArtistAliases: BeginTx: %w", err)
	}
	defer tx.Rollback()
	// Automatic enrichment must not turn an imported alias into a global resolver input.
	if !db.CatalogEditorial(ctx) {
		var provenance string
		err := tx.QueryRowContext(ctx, `SELECT source FROM artist_aliases WHERE artist_id=? AND is_primary=1 AND source LIKE 'ProfileImport:%' LIMIT 1`, id).Scan(&provenance)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil {
			source = provenance
		}
	}

	rows, err := tx.QueryContext(ctx, `SELECT alias FROM artist_aliases WHERE artist_id = ?`, id)
	if err != nil {
		return fmt.Errorf("SaveArtistAliases: fetch existing: %w", err)
	}
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			rows.Close()
			return fmt.Errorf("SaveArtistAliases: scan existing: %w", err)
		}
		aliases = append(aliases, a)
	}
	// Close before writing on the same transaction.
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("SaveArtistAliases: read existing: %w", err)
	}

	utils.Unique(&aliases)
	for _, alias := range aliases {
		alias = strings.TrimSpace(alias)
		if alias == "" {
			return errors.New("SaveArtistAliases: aliases cannot be blank")
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO artist_aliases (artist_id, alias, source, is_primary) VALUES (?,?,?,0)`,
			id, alias, source); err != nil {
			return fmt.Errorf("SaveArtistAliases: insert: %w", err)
		}
	}
	return tx.Commit()
}

// UpdateArtist reserves promotion of an imported identity into global MBID resolution for root edits.
func (s *Sqlite) UpdateArtist(ctx context.Context, opts db.UpdateArtistOpts) error {
	if opts.ID == 0 {
		return errors.New("UpdateArtist: artist id not specified")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("UpdateArtist: BeginTx: %w", err)
	}
	defer tx.Rollback()
	var present int
	err = tx.QueryRowContext(ctx, `SELECT 1 FROM artists WHERE id=?`, opts.ID).Scan(&present)
	if errors.Is(err, sql.ErrNoRows) {
		return db.ErrNotFound
	}
	if err != nil {
		return err
	}

	if opts.MusicBrainzID != uuid.Nil {
		allowed, err := importedMBIDAllowed(ctx, tx, "artist_aliases", "artist_id", opts.ID)
		if err != nil {
			return err
		}
		if !allowed {
			opts.MusicBrainzID = uuid.Nil
		}
	}

	if opts.MusicBrainzID != uuid.Nil {
		if _, err := tx.ExecContext(ctx,
			`UPDATE artists SET musicbrainz_id = ? WHERE id = ?`,
			opts.MusicBrainzID.String(), opts.ID); err != nil {
			return fmt.Errorf("UpdateArtist: mbzid: %w", err)
		}
	}
	if opts.Image != uuid.Nil {
		if opts.ImageSrc == "" {
			return errors.New("UpdateArtist: image source must be provided when updating an image")
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE artists SET image = ?, image_source = ? WHERE id = ?`,
			opts.Image.String(), opts.ImageSrc, opts.ID); err != nil {
			return fmt.Errorf("UpdateArtist: image: %w", err)
		}
	}
	return tx.Commit()
}

func (s *Sqlite) DeleteArtist(ctx context.Context, id int32) error {
	if id <= 0 {
		return db.ErrInvalidInput
	}
	// Retire empty historical identities atomically with the catalog cascades.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `DELETE FROM artists WHERE id=?`, id)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return db.ErrNotFound
	}
	if err := deleteHistoricalIntegrations(ctx, tx, 0); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteArtistAlias never removes a primary alias or reports success for a missing alias.
func (s *Sqlite) DeleteArtistAlias(ctx context.Context, id int32, alias string) error {
	if id <= 0 || strings.TrimSpace(alias) == "" {
		return db.ErrInvalidInput
	}
	result, err := s.db.ExecContext(ctx, `DELETE FROM artist_aliases WHERE artist_id=? AND alias=? AND is_primary=0`, id, alias)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	var primary int
	err = s.db.QueryRowContext(ctx, `SELECT is_primary FROM artist_aliases WHERE artist_id=? AND alias=?`, id, alias).Scan(&primary)
	if errors.Is(err, sql.ErrNoRows) {
		return db.ErrNotFound
	}
	if err != nil {
		return err
	}
	return db.ErrConflict
}

func (s *Sqlite) GetAllArtistAliases(ctx context.Context, id int32) ([]models.Alias, error) {
	if err := s.requireRelated(ctx, "artist", id); err != nil {
		return nil, err
	}

	rows, err := s.queryContext(ctx,
		`SELECT alias, source, is_primary FROM artist_aliases WHERE artist_id = ?`, id)
	if err != nil {
		return nil, fmt.Errorf("GetAllArtistAliases: %w", err)
	}
	defer rows.Close()
	var aliases []models.Alias
	for rows.Next() {
		var a models.Alias
		var isPrimary int
		if err := rows.Scan(&a.Alias, &a.Source, &isPrimary); err != nil {
			return nil, err
		}
		a.ID = id
		a.Primary = isPrimary == 1
		aliases = append(aliases, a)
	}
	return aliases, rows.Err()
}

func (s *Sqlite) SetPrimaryArtistAlias(ctx context.Context, id int32, alias string) error {
	if id == 0 {
		return errors.New("SetPrimaryArtistAlias: artist id not specified")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("SetPrimaryArtistAlias: BeginTx: %w", err)
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx,
		`SELECT alias, is_primary FROM artist_aliases WHERE artist_id = ?`, id)
	if err != nil {
		return fmt.Errorf("SetPrimaryArtistAlias: fetch: %w", err)
	}
	var primary, exists string
	for rows.Next() {
		var a string
		var isPrimary int
		if err := rows.Scan(&a, &isPrimary); err != nil {
			rows.Close()
			return err
		}
		if isPrimary == 1 {
			primary = a
		}
		if a == alias {
			exists = a
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	if primary == alias {
		return nil
	}
	if exists == "" {
		return db.ErrNotFound
	}

	if _, err := tx.ExecContext(ctx,
		`UPDATE artist_aliases SET is_primary = 1 WHERE artist_id = ? AND alias = ?`, id, alias); err != nil {
		return fmt.Errorf("SetPrimaryArtistAlias: set new: %w", err)
	}
	if primary != "" {
		if _, err := tx.ExecContext(ctx,
			`UPDATE artist_aliases SET is_primary = 0 WHERE artist_id = ? AND alias = ?`, id, primary); err != nil {
			return fmt.Errorf("SetPrimaryArtistAlias: clear old: %w", err)
		}
	}
	return tx.Commit()
}

func (s *Sqlite) GetArtistsForAlbum(ctx context.Context, id int32) ([]*models.Artist, error) {
	if err := s.requireRelated(ctx, "album", id); err != nil {
		return nil, err
	}

	rows, err := s.queryContext(ctx, `
		SELECT a.id, awn.name, a.musicbrainz_id, a.image, ar.is_primary
		FROM `+albumArtistRelations+` ar
		JOIN artists_with_name awn ON awn.id = ar.artist_id
		JOIN artists a ON a.id = ar.artist_id
		WHERE ar.release_id = ?
		ORDER BY ar.is_primary DESC, awn.name`,
		id)
	if err != nil {
		return nil, fmt.Errorf("GetArtistsForAlbum: %w", err)
	}
	defer rows.Close()
	var artists []*models.Artist
	for rows.Next() {
		var a models.Artist
		var mbzID, image sql.NullString
		var isPrimary int
		if err := rows.Scan(&a.ID, &a.Name, &mbzID, &image, &isPrimary); err != nil {
			return nil, err
		}
		a.MbzID = parseNullableUUID(mbzID)
		a.Image = imageurl.List(ctx, parseNullableUUID(image))
		a.IsPrimary = isPrimary == 1
		artists = append(artists, &a)
	}
	return artists, rows.Err()
}

func (s *Sqlite) GetArtistsForTrack(ctx context.Context, id int32) ([]*models.Artist, error) {
	if err := s.requireRelated(ctx, "track", id); err != nil {
		return nil, err
	}

	// Resolve images only for linked credits; preserve unlinked names for display.
	rows, err := s.queryContext(ctx, occurrenceArtistCreditCTE+` SELECT c.id,c.name,a.musicbrainz_id,a.image,c.is_primary
 FROM named c LEFT JOIN artists a ON a.id=c.id WHERE c.name IS NOT NULL
 ORDER BY c.is_primary DESC,c.position,c.name`, id, id)
	if err != nil {
		return nil, fmt.Errorf("GetArtistsForTrack: %w", err)
	}
	defer rows.Close()
	var artists []*models.Artist
	for rows.Next() {
		var a models.Artist
		var mbzID, image sql.NullString
		var isPrimary int
		if err := rows.Scan(&a.ID, &a.Name, &mbzID, &image, &isPrimary); err != nil {
			return nil, err
		}
		a.MbzID = parseNullableUUID(mbzID)
		a.Image = imageurl.List(ctx, parseNullableUUID(image))
		a.IsPrimary = isPrimary == 1
		artists = append(artists, &a)
	}
	return artists, rows.Err()
}

// artistCountsCTE is shared by the paginated ranking and position comparison
// (ISSUE-093). It aggregates events before the credit join; deferred catalog
// joins preserve tied ranks.
const artistCountsCTE = `OccurrenceCounts AS MATERIALIZED (
            SELECT track_id,COUNT(*) AS listen_count FROM listens
            WHERE listened_at BETWEEN ? AND ? GROUP BY track_id
        ), ArtistCounts AS (
            SELECT at2.artist_id,SUM(l.listen_count) AS listen_count
            FROM OccurrenceCounts l JOIN ` + occurrenceArtistRelations + ` at2 ON l.track_id=at2.track_id
            GROUP BY at2.artist_id
        )`

// readTopArtists runs the query behind GetTopArtistsPaginated (#56).
func (s *Sqlite) readTopArtists(ctx context.Context, opts db.GetItemsOpts) (*db.PaginatedResponse[db.RankedItem[*models.Artist]], error) {
	// Linked occurrence credits contribute once alongside legacy track relations.
	if opts.Limit == 0 {
		opts.Limit = defaultItemsPerPage
	}
	offset := (opts.Page - 1) * opts.Limit
	// Explicit offsets preserve ListenBrainz pagination independently of page size.
	if opts.Offset != nil {
		offset = *opts.Offset
	}
	// Calendar aggregates exclude undated events; all-time totals retain them.
	t1, t2 := db.StatisticsTimeRange(opts.Timeframe)

	query := `
		WITH ` + artistCountsCTE + `,
		RankedArtists AS (
			SELECT artist_id,
			       listen_count,
			       RANK() OVER (ORDER BY listen_count DESC) AS rank,
			       COUNT(*) OVER () AS total_count
			FROM ArtistCounts
			ORDER BY listen_count DESC, artist_id
			LIMIT ? OFFSET ?
		)
		SELECT r.artist_id, awn.name, a.musicbrainz_id, a.image, r.listen_count, r.rank, r.total_count
		FROM RankedArtists r
		JOIN artists a ON a.id = r.artist_id
		JOIN artists_with_name awn ON awn.id = r.artist_id
		ORDER BY r.rank, r.artist_id`

	rows, err := s.queryContext(ctx, query, t1.Unix(), t2.Unix(), opts.Limit, offset)
	if err != nil {
		return nil, fmt.Errorf("GetTopArtistsPaginated: %w", err)
	}
	defer rows.Close()

	// Pre-allocate slice to prevent dynamic resizing overhead
	artists := make([]db.RankedItem[*models.Artist], 0, opts.Limit)
	var totalCount int64

	for rows.Next() {
		var a models.Artist
		var mbzID, image sql.NullString
		var item db.RankedItem[*models.Artist]

		// Scan totalCount alongside the row data
		if err := rows.Scan(&a.ID, &a.Name, &mbzID, &image, &a.ListenCount, &item.Rank, &totalCount); err != nil {
			return nil, err
		}

		a.MbzID = parseNullableUUID(mbzID)
		a.Image = imageurl.List(ctx, parseNullableUUID(image))
		item.Item = &a
		artists = append(artists, item)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return &db.PaginatedResponse[db.RankedItem[*models.Artist]]{
		Items:        artists,
		TotalCount:   totalCount, // Extracted from the window function
		ItemsPerPage: int32(opts.Limit),
		HasNextPage:  int64(offset+len(artists)) < totalCount,
		CurrentPage:  int32(opts.Page),
	}, nil
}

func (s *Sqlite) ArtistsWithoutImages(ctx context.Context, from int32) ([]*models.Artist, error) {
	rows, err := s.queryContext(ctx, `
		SELECT id, musicbrainz_id, image, image_source, name
		FROM artists_with_name
		WHERE image IS NULL AND id > ?
		ORDER BY id ASC LIMIT 20`,
		from)
	if err != nil {
		return nil, fmt.Errorf("ArtistsWithoutImages: %w", err)
	}
	defer rows.Close()
	var artists []*models.Artist
	for rows.Next() {
		var a models.Artist
		var mbzID, image, imageSrc sql.NullString
		if err := rows.Scan(&a.ID, &mbzID, &image, &imageSrc, &a.Name); err != nil {
			return nil, err
		}
		a.MbzID = parseNullableUUID(mbzID)
		a.Image = imageurl.List(ctx, parseNullableUUID(image))
		artists = append(artists, &a)
	}
	return artists, rows.Err()
}

// setPrimaryRelation changes only an existing artist relation in one transaction.
func (s *Sqlite) setPrimaryRelation(ctx context.Context, table, target string, id, artistID int32, value bool) error {
	if id <= 0 || artistID <= 0 {
		return db.ErrInvalidInput
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Acquire the writer before transactional reads to avoid stale WAL snapshots.
	if _, err := tx.ExecContext(ctx, `UPDATE `+table+` SET is_primary=is_primary WHERE 0`); err != nil { //nolint:gosec // table is a constant of the two callers
		return err
	}
	// An explicit album-primary selection turns existing track participation into an independent credit.
	if table == "artist_releases" && value {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO artist_releases(artist_id,release_id,is_primary)
    SELECT ?,?,0 WHERE EXISTS(SELECT 1 FROM artist_tracks a JOIN tracks t ON t.id=a.track_id WHERE a.artist_id=? AND t.release_id=?)`, artistID, id, artistID, id); err != nil {
			return err
		}
	}
	var current int
	err = tx.QueryRowContext(ctx, `SELECT is_primary FROM `+table+` WHERE `+target+`=? AND artist_id=?`, id, artistID).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		return db.ErrNotFound
	}
	if err != nil {
		return err
	}
	if value && current != 1 {
		if _, err = tx.ExecContext(ctx, `UPDATE `+table+` SET is_primary=0 WHERE `+target+`=? AND is_primary=1`, id); err != nil { //nolint:gosec // table and target are constants of the two callers
			return err
		}
	}
	primary := 0
	if value {
		primary = 1
	}
	if _, err = tx.ExecContext(ctx, `UPDATE `+table+` SET is_primary=? WHERE `+target+`=? AND artist_id=?`, primary, id, artistID); err != nil { //nolint:gosec // table and target are constants of the two callers
		return err
	}
	return tx.Commit()
}

// SetPrimaryAlbumArtist modifies only an artist already associated with the album.
func (s *Sqlite) SetPrimaryAlbumArtist(ctx context.Context, id, artistID int32, value bool) error {
	return s.setPrimaryRelation(ctx, "artist_releases", "release_id", id, artistID, value)
}

// SetPrimaryTrackArtist modifies only an artist already associated with the track.
func (s *Sqlite) SetPrimaryTrackArtist(ctx context.Context, id, artistID int32, value bool) error {
	return s.setPrimaryRelation(ctx, "artist_tracks", "track_id", id, artistID, value)
}

func (s *Sqlite) CountArtists(ctx context.Context, timeframe db.Timeframe) (int64, error) {
	// Reduce the selected events to occurrences before counting distinct credited artists.
	// Calendar aggregates exclude undated events; all-time totals retain them.
	t1, t2 := db.StatisticsTimeRange(timeframe)
	var count int64
	err := s.queryRowContext(ctx, `
		SELECT COUNT(DISTINCT at2.artist_id)
		FROM `+occurrenceArtistRelations+` at2
        JOIN (SELECT DISTINCT track_id FROM listens WHERE listened_at BETWEEN ? AND ?) heard ON heard.track_id=at2.track_id`,
		t1.Unix(), t2.Unix()).Scan(&count)
	return count, err
}

// CountNewArtists finds the first heard credited occurrence within the profile.
func (s *Sqlite) CountNewArtists(ctx context.Context, timeframe db.Timeframe) (int64, error) {
	// Candidate bounds exclude undated events; prior evidence still uses the whole profile history.
	result, err := s.NewArtistDiscovery(ctx, timeframe)
	return result.Count, err
}

// MergeArtists validates catalog identities before changing any relationships.
func (s *Sqlite) MergeArtists(ctx context.Context, fromId, toId int32, replaceImage bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("MergeArtists: BeginTx: %w", err)
	}
	defer tx.Rollback()
	if err := mergeArtistsIn(ctx, tx, fromId, toId, replaceImage); err != nil {
		return err
	}
	return tx.Commit()
}

// mergeArtistsIn transfers catalog relations and resolves credits made unique by this merge.
func mergeArtistsIn(ctx context.Context, tx *sql.Tx, fromId, toId int32, replaceImage bool) error {
	if err := requireMergeRows(ctx, tx, "artists", fromId, toId); err != nil {
		return err
	}

	if replaceImage {
		var image, imageSrc sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT image, image_source FROM artists WHERE id = ?`, fromId).
			Scan(&image, &imageSrc); err != nil {
			return fmt.Errorf("merge image: %w", err)
		}
		if image.Valid {
			if _, err := tx.ExecContext(ctx,
				`UPDATE artists SET image = ?, image_source = ? WHERE id = ?`,
				image, imageSrc, toId); err != nil {
				return fmt.Errorf("MergeArtists: update image: %w", err)
			}
		}
	}

	if _, err := tx.ExecContext(ctx, `
		DELETE FROM artist_tracks WHERE artist_id = ? AND track_id IN (
			SELECT track_id FROM artist_tracks WHERE artist_id = ?
		)`, fromId, toId); err != nil {
		return fmt.Errorf("MergeArtists: delete conflicting tracks: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM artist_releases WHERE artist_id = ? AND release_id IN (
			SELECT release_id FROM artist_releases WHERE artist_id = ?
		)`, fromId, toId); err != nil {
		return fmt.Errorf("MergeArtists: delete conflicting releases: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE artist_tracks SET artist_id = ? WHERE artist_id = ?`, toId, fromId); err != nil {
		return fmt.Errorf("MergeArtists: update tracks: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE artist_releases SET artist_id = ? WHERE artist_id = ?`, toId, fromId); err != nil {
		return fmt.Errorf("MergeArtists: update releases: %w", err)
	}
	// Preserve scoped values and the supporting occurrence credits across a merge.
	if err := mergeMetadataArtist(ctx, tx, fromId, toId); err != nil {
		return fmt.Errorf("MergeArtists: preserve metadata: %w", err)
	}
	if err := relinkMergedStandaloneCredits(ctx, tx, fromId, toId); err != nil {
		return fmt.Errorf("MergeArtists: link exact credits: %w", err)
	}
	// Copy aliases after relinking so the update matches the reviewed credit changes.
	// The confirmed merge shares imported primary names while keeping secondary aliases scoped.
	if _, err := tx.ExecContext(ctx, `
		WITH imported_primary AS (
			SELECT alias FROM artist_aliases
			WHERE artist_id = ? AND is_primary = 1 AND source LIKE 'ProfileImport:%'
		)
		INSERT INTO artist_aliases (artist_id, alias, source, is_primary)
		SELECT ?, alias, CASE WHEN alias IN (SELECT alias FROM imported_primary) THEN 'Canonical' ELSE source END, 0
		FROM artist_aliases WHERE artist_id = ?
		ON CONFLICT (artist_id, alias) DO UPDATE SET source = excluded.source
		WHERE artist_aliases.is_primary = 0 AND artist_aliases.source LIKE 'ProfileImport:%'
		  AND excluded.alias IN (SELECT alias FROM imported_primary)`, fromId, toId, fromId); err != nil {
		return fmt.Errorf("MergeArtists: preserve aliases: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM artists WHERE id = ?`, fromId); err != nil {
		return fmt.Errorf("MergeArtists: delete from: %w", err)
	}
	return nil
}

// SetArtistImageIfMissing stores an automatically found image only while there is none, so a
// slower lookup never replaces an upload or a restored cover (ISSUE-307).
func (s *Sqlite) SetArtistImageIfMissing(ctx context.Context, id int32, image uuid.UUID, source string) (bool, error) {
	if id <= 0 || image == uuid.Nil || source == "" {
		return false, db.ErrInvalidInput
	}
	result, err := s.db.ExecContext(ctx,
		`UPDATE artists SET image = ?, image_source = ? WHERE id = ? AND image IS NULL`, image.String(), source, id)
	if err != nil {
		return false, fmt.Errorf("SetArtistImageIfMissing: %w", err)
	}
	rows, err := result.RowsAffected()
	return rows > 0, err
}

// RandomArtistWithoutImage returns one pending ID with equal chance for each, or 0 (ISSUE-307).
func (s *Sqlite) RandomArtistWithoutImage(ctx context.Context) (int32, error) {
	var id int32
	err := s.queryRowContext(ctx,
		`SELECT id FROM artists WHERE image IS NULL ORDER BY random() LIMIT 1`).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("RandomArtistWithoutImage: %w", err)
	}
	return id, nil
}
