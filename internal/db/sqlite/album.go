package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/imageurl"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/ebrgr/tunetrail/internal/utils"
	"github.com/google/uuid"
	sqlitecodes "modernc.org/sqlite/lib"
)

// GetAlbum resolves names only through trusted or destination-owned aliases.
func (s *Sqlite) GetAlbum(ctx context.Context, opts db.GetAlbumOpts) (*models.Album, error) {
	if opts.MusicBrainzID != uuid.Nil {
		var id int32
		err := s.queryRowContext(ctx,
			`SELECT id FROM releases WHERE musicbrainz_id = ? LIMIT 1`, opts.MusicBrainzID.String()).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("GetAlbum: by MbzID: %w", db.ErrNotFound)
		}
		if err != nil {
			return nil, fmt.Errorf("GetAlbum: by MbzID: %w", err)
		}
		opts.ID = id
	} else if len(opts.ArtistIDs) > 0 && len(opts.Titles) > 0 {
		// Live association uses aliases and detects ties. Legacy title and ID lookups keep their contract.
		id, err := releaseByAliasesAndCredits(ctx, s.db, opts.Titles, opts.ArtistIDs, opts.WithoutReleaseMBID)
		if err != nil {
			return nil, fmt.Errorf("GetAlbum: by aliases and credits: %w", err)
		}
		opts.ID = id
	} else if opts.ArtistID != 0 && opts.Title != "" {
		var id int32
		err := s.queryRowContext(ctx, `
			SELECT r.id FROM releases_with_title r
			JOIN `+albumArtistRelations+` ar ON r.id = ar.release_id
			WHERE r.title = ? AND ar.artist_id = ? AND EXISTS (SELECT 1 FROM release_aliases ra WHERE ra.release_id=r.id AND ra.alias=r.title AND (ra.source NOT LIKE 'ProfileImport:%' OR ra.source=?)) LIMIT 1`,
			opts.Title, opts.ArtistID, db.CatalogAliasSource(ctx)).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("GetAlbum: by artist+title: %w", db.ErrNotFound)
		}
		if err != nil {
			return nil, fmt.Errorf("GetAlbum: by artist+title: %w", err)
		}
		opts.ID = id
	} else if opts.ArtistID != 0 && len(opts.Titles) > 0 {
		id, err := s.releaseByArtistAndTitles(ctx, opts.ArtistID, opts.Titles, false)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("GetAlbum: by artist+titles: %w", db.ErrNotFound)
		}
		if err != nil {
			return nil, fmt.Errorf("GetAlbum: by artist+titles: %w", err)
		}
		opts.ID = id
	}

	return s.getAlbumByID(ctx, opts.ID)
}

func (s *Sqlite) getAlbumByID(ctx context.Context, id int32) (*models.Album, error) {
	if err := s.requireRelated(ctx, "album", id); err != nil {
		return nil, err
	}

	var ret models.Album
	var mbzID, image, imageSrc sql.NullString
	var variousArtists int
	err := s.queryRowContext(ctx, `
		SELECT id, musicbrainz_id, image, image_source, various_artists, title
		FROM releases_with_title WHERE id = ? LIMIT 1`, id).
		Scan(&ret.ID, &mbzID, &image, &imageSrc, &variousArtists, &ret.Title)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("getAlbumByID: %w", db.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("getAlbumByID: %w", err)
	}
	ret.MbzID = parseNullableUUID(mbzID)
	ret.Image = imageurl.List(ctx, parseNullableUUID(image))
	ret.VariousArtists = variousArtists == 1

	artists, err := s.artistsForRelease(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("getAlbumByID: artists: %w", err)
	}
	ret.Artists = artists

	var listenCount int64
	if err := s.queryRowContext(ctx, `
		SELECT COUNT(*) FROM listens l JOIN tracks t ON l.track_id = t.id WHERE t.release_id = ?`,
		id).Scan(&listenCount); err != nil {
		return nil, fmt.Errorf("getAlbumByID: count listens: %w", err)
	}
	ret.ListenCount = listenCount

	// Sum measured playback with a catalog fallback for older listens.
	var timeListened int64
	if err := s.queryRowContext(ctx, `
		SELECT COALESCE(SUM(COALESCE(l.duration_played, t.duration)), 0)
		FROM listens l JOIN tracks t ON l.track_id = t.id WHERE t.release_id = ?`,
		id).Scan(&timeListened); err != nil {
		return nil, fmt.Errorf("getAlbumByID: time listened: %w", err)
	}
	ret.TimeListened = timeListened

	var firstListenUnix int64
	err = s.queryRowContext(ctx, `
		SELECT l.listened_at FROM listens l JOIN tracks t ON l.track_id = t.id
		WHERE t.release_id = ? ORDER BY l.listened_at ASC LIMIT 1`, id).Scan(&firstListenUnix)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("getAlbumByID: first listen: %w", err)
	}
	ret.FirstListen = firstListenUnix

	var rank int64
	if err := s.queryRowContext(ctx, `
		SELECT rank FROM (
			SELECT t.release_id,
			       RANK() OVER (ORDER BY COUNT(*) DESC) AS rank
			FROM listens l JOIN tracks t ON l.track_id = t.id
			GROUP BY t.release_id
		) WHERE release_id = ?`, id).Scan(&rank); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("getAlbumByID: rank: %w", err)
	}
	ret.AllTimeRank = rank

	return &ret, nil
}

// releaseByAliasesAndCredits ranks eligible matches once per release, across all credits.
// An incoming confirmed release ID can only be attached to an unbound candidate.
// It reads no listens, so it needs no profile scope and also runs inside a transaction (#102).
func releaseByAliasesAndCredits(ctx context.Context, q catalogQuerier, titles []string, artists []int32, unboundOnly bool) (int32, error) {
	names, err := json.Marshal(titles)
	if err != nil {
		return 0, err
	}
	credits, err := json.Marshal(artists)
	if err != nil {
		return 0, err
	}
	// Keep the credit checks correlated to the matching releases so unrelated albums are not scanned.
	rows, err := q.QueryContext(ctx, `
		SELECT ra.release_id, max(ra.is_primary) AS primary_match
		FROM release_aliases ra JOIN releases r ON r.id=ra.release_id
		WHERE ra.alias IN (SELECT value FROM json_each(?))
			AND (ra.source NOT LIKE 'ProfileImport:%' OR ra.source=?)
			AND (NOT ? OR r.musicbrainz_id IS NULL)
			AND EXISTS (
				SELECT 1 FROM artist_releases ar
				WHERE ar.release_id=ra.release_id AND ar.artist_id IN (SELECT value FROM json_each(?))
				UNION ALL
				SELECT 1 FROM tracks t JOIN artist_tracks at ON at.track_id=t.id
				WHERE t.release_id=ra.release_id AND at.artist_id IN (SELECT value FROM json_each(?))
			)
		GROUP BY ra.release_id ORDER BY primary_match DESC LIMIT 2`,
		string(names), db.CatalogAliasSource(ctx), unboundOnly, string(credits), string(credits))
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return 0, err
		}
		return 0, db.ErrNotFound
	}
	var id int32
	var primary bool
	if err := rows.Scan(&id, &primary); err != nil {
		return 0, err
	}
	if rows.Next() {
		var otherID int32
		var otherPrimary bool
		if err := rows.Scan(&otherID, &otherPrimary); err != nil {
			return 0, err
		}
		if primary == otherPrimary {
			return 0, db.ErrUncertainAlbum
		}
	}
	return id, rows.Err()
}

// releaseByArtistAndTitles ignores owner-import names from other destination profiles.
func (s *Sqlite) releaseByArtistAndTitles(ctx context.Context, artistID int32, titles []string, requireNoMbzID bool) (int32, error) {
	if len(titles) == 0 {
		return 0, errors.New("releaseByArtistAndTitles: no titles provided")
	}
	placeholders := strings.Repeat("?,", len(titles))
	placeholders = placeholders[:len(placeholders)-1]

	noMbz := ""
	if requireNoMbzID {
		noMbz = " AND r.musicbrainz_id IS NULL"
	}
	query := fmt.Sprintf(`
		SELECT r.id FROM releases_with_title r
		JOIN `+albumArtistRelations+` ar ON r.id = ar.release_id
		WHERE r.title IN (%s) AND ar.artist_id = ?%s AND EXISTS (SELECT 1 FROM release_aliases ra WHERE ra.release_id=r.id AND ra.alias=r.title AND (ra.source NOT LIKE 'ProfileImport:%%' OR ra.source=?)) LIMIT 1`, placeholders, noMbz)

	args := make([]any, len(titles)+2)
	for i, t := range titles {
		args[i] = t
	}
	args[len(titles)] = artistID
	args[len(titles)+1] = db.CatalogAliasSource(ctx)

	var id int32
	err := s.queryRowContext(ctx, query, args...).Scan(&id)
	return id, err
}

func (s *Sqlite) GetAlbumWithNoMbzIDByTitles(ctx context.Context, artistId int32, titles []string) (*models.Album, error) {
	if artistId == 0 || len(titles) == 0 {
		return nil, errors.New("GetAlbumWithNoMbzIDByTitles: insufficient information")
	}
	id, err := s.releaseByArtistAndTitles(ctx, artistId, titles, true)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("GetAlbumWithNoMbzIDByTitles: %w", db.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("GetAlbumWithNoMbzIDByTitles: %w", err)
	}
	return s.getAlbumByID(ctx, id)
}

// SaveAlbum keeps owner-import identities out of the global MBID namespace.
// A failure to save the extra aliases is returned, as SaveArtist does (#86).
// OnlyIfAbsent never creates an album that another writer added after the caller's lookup (#102).
func (s *Sqlite) SaveAlbum(ctx context.Context, opts db.SaveAlbumOpts) (*models.Album, error) {
	if db.ImportedCatalogProfile(ctx) > 0 {
		opts.MusicBrainzID = uuid.Nil
	}
	if len(opts.ArtistIDs) < 1 {
		return nil, errors.New("SaveAlbum: required parameter 'ArtistIDs' missing")
	}
	if slices.Contains(opts.ArtistIDs, 0) {
		return nil, errors.New("SaveAlbum: none of 'ArtistIDs' may be 0")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("SaveAlbum: BeginTx: %w", err)
	}
	defer tx.Rollback()

	variousArtistsInt := 0
	if opts.VariousArtists {
		variousArtistsInt = 1
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO releases (musicbrainz_id, various_artists, image, image_source) VALUES (?,?,?,?)`,
		nullableUUID(&opts.MusicBrainzID), variousArtistsInt,
		nullableUUID(&opts.Image),
		sql.NullString{String: opts.ImageSrc, Valid: opts.ImageSrc != ""},
	)
	if err != nil {
		if opts.OnlyIfAbsent != nil && matchesSQLiteError(err, sqlitecodes.SQLITE_CONSTRAINT_UNIQUE, "releases.musicbrainz_id") {
			return nil, fmt.Errorf("SaveAlbum: %w", db.ErrCatalogChanged)
		}
		return nil, fmt.Errorf("SaveAlbum: insert: %w", err)
	}
	// The insert took the write lock and the new row has no alias yet, so a match is another album.
	if absent := opts.OnlyIfAbsent; absent != nil {
		_, err := releaseByAliasesAndCredits(ctx, tx, absent.Titles, absent.ArtistIDs, absent.WithoutReleaseMBID)
		if err == nil || errors.Is(err, db.ErrUncertainAlbum) {
			return nil, fmt.Errorf("SaveAlbum: %w", db.ErrCatalogChanged)
		}
		if !errors.Is(err, db.ErrNotFound) {
			return nil, fmt.Errorf("SaveAlbum: repeat lookup: %w", err)
		}
	}
	id64, _ := res.LastInsertId()
	id := int32(id64)

	for i, artistID := range opts.ArtistIDs {
		isPrimary := 0
		if i == 0 {
			isPrimary = 1
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO artist_releases (artist_id, release_id, is_primary) VALUES (?,?,?)`,
			artistID, id, isPrimary); err != nil {
			return nil, fmt.Errorf("SaveAlbum: associate artist: %w", err)
		}
	}

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO release_aliases (release_id, alias, source, is_primary) VALUES (?,?,?,1)`,
		id, opts.Title, db.ImportedAliasSource(ctx, "Canonical")); err != nil {
		return nil, fmt.Errorf("SaveAlbum: canonical alias: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("SaveAlbum: commit: %w", err)
	}

	if len(opts.Aliases) > 0 {
		if err := s.SaveAlbumAliases(ctx, id, opts.Aliases, "MusicBrainz"); err != nil {
			return nil, fmt.Errorf("SaveAlbum: SaveAlbumAliases: %w", err)
		}
	}

	ret := &models.Album{
		ID:             id,
		Title:          opts.Title,
		VariousArtists: opts.VariousArtists,
	}
	if opts.MusicBrainzID != uuid.Nil {
		u := opts.MusicBrainzID
		ret.MbzID = &u
	}
	if opts.Image != uuid.Nil {
		u := opts.Image
		ret.Image = imageurl.List(ctx, &u)
	}
	return ret, nil
}

// SaveAlbumAliases retains owner-import provenance for every alias.
// A failed read of the existing aliases stops before anything is written (#86).
func (s *Sqlite) SaveAlbumAliases(ctx context.Context, id int32, aliases []string, source string) error {
	source = db.ImportedAliasSource(ctx, source)
	if id == 0 {
		return errors.New("SaveAlbumAliases: album id not specified")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("SaveAlbumAliases: BeginTx: %w", err)
	}
	defer tx.Rollback()
	// Automatic enrichment must not turn an imported alias into a global resolver input.
	if !db.CatalogEditorial(ctx) {
		var provenance string
		err := tx.QueryRowContext(ctx, `SELECT source FROM release_aliases WHERE release_id=? AND is_primary=1 AND source LIKE 'ProfileImport:%' LIMIT 1`, id).Scan(&provenance)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil {
			source = provenance
		}
	}

	rows, err := tx.QueryContext(ctx, `SELECT alias FROM release_aliases WHERE release_id = ?`, id)
	if err != nil {
		return fmt.Errorf("SaveAlbumAliases: fetch existing: %w", err)
	}
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			rows.Close()
			return fmt.Errorf("SaveAlbumAliases: scan existing: %w", err)
		}
		aliases = append(aliases, a)
	}
	// Close before writing on the same transaction.
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("SaveAlbumAliases: read existing: %w", err)
	}

	utils.Unique(&aliases)
	for _, alias := range aliases {
		alias = strings.TrimSpace(alias)
		if alias == "" {
			return errors.New("SaveAlbumAliases: aliases cannot be blank")
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO release_aliases (release_id, alias, source, is_primary) VALUES (?,?,?,0)`,
			id, alias, source); err != nil {
			return fmt.Errorf("SaveAlbumAliases: insert: %w", err)
		}
	}
	return tx.Commit()
}

// UpdateAlbum reserves promotion of an imported identity into global MBID resolution for root edits.
func (s *Sqlite) UpdateAlbum(ctx context.Context, opts db.UpdateAlbumOpts) error {
	if opts.ID == 0 {
		return errors.New("UpdateAlbum: missing album id")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("UpdateAlbum: BeginTx: %w", err)
	}
	defer tx.Rollback()
	var present int
	err = tx.QueryRowContext(ctx, `SELECT 1 FROM releases WHERE id=?`, opts.ID).Scan(&present)
	if errors.Is(err, sql.ErrNoRows) {
		return db.ErrNotFound
	}
	if err != nil {
		return err
	}

	if opts.MusicBrainzID != uuid.Nil {
		allowed, err := importedMBIDAllowed(ctx, tx, "release_aliases", "release_id", opts.ID)
		if err != nil {
			return err
		}
		if !allowed {
			opts.MusicBrainzID = uuid.Nil
		}
	}

	if opts.MusicBrainzID != uuid.Nil {
		if _, err := tx.ExecContext(ctx,
			`UPDATE releases SET musicbrainz_id = ? WHERE id = ?`,
			opts.MusicBrainzID.String(), opts.ID); err != nil {
			return fmt.Errorf("UpdateAlbum: mbzid: %w", err)
		}
	}
	if opts.Image != uuid.Nil {
		if opts.ImageSrc == "" {
			return errors.New("UpdateAlbum: image source must be provided when updating an image")
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE releases SET image = ?, image_source = ? WHERE id = ?`,
			opts.Image.String(), opts.ImageSrc, opts.ID); err != nil {
			return fmt.Errorf("UpdateAlbum: image: %w", err)
		}
	}
	if opts.VariousArtistsUpdate {
		v := 0
		if opts.VariousArtistsValue {
			v = 1
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE releases SET various_artists = ? WHERE id = ?`, v, opts.ID); err != nil {
			return fmt.Errorf("UpdateAlbum: various_artists: %w", err)
		}
	}
	return tx.Commit()
}

func (s *Sqlite) DeleteAlbum(ctx context.Context, id int32) error {
	if id <= 0 {
		return db.ErrInvalidInput
	}
	// Retire empty historical identities atomically with the catalog cascades.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `DELETE FROM releases WHERE id=?`, id)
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

// DeleteAlbumAlias never removes a primary alias or reports success for a missing alias.
func (s *Sqlite) DeleteAlbumAlias(ctx context.Context, id int32, alias string) error {
	if id <= 0 || strings.TrimSpace(alias) == "" {
		return db.ErrInvalidInput
	}
	result, err := s.db.ExecContext(ctx, `DELETE FROM release_aliases WHERE release_id=? AND alias=? AND is_primary=0`, id, alias)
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
	err = s.db.QueryRowContext(ctx, `SELECT is_primary FROM release_aliases WHERE release_id=? AND alias=?`, id, alias).Scan(&primary)
	if errors.Is(err, sql.ErrNoRows) {
		return db.ErrNotFound
	}
	if err != nil {
		return err
	}
	return db.ErrConflict
}

func (s *Sqlite) GetAllAlbumAliases(ctx context.Context, id int32) ([]models.Alias, error) {
	if err := s.requireRelated(ctx, "album", id); err != nil {
		return nil, err
	}

	rows, err := s.queryContext(ctx,
		`SELECT alias, source, is_primary FROM release_aliases WHERE release_id = ?`, id)
	if err != nil {
		return nil, fmt.Errorf("GetAllAlbumAliases: %w", err)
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

func (s *Sqlite) SetPrimaryAlbumAlias(ctx context.Context, id int32, alias string) error {
	if id == 0 {
		return errors.New("SetPrimaryAlbumAlias: album id not specified")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("SetPrimaryAlbumAlias: BeginTx: %w", err)
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx,
		`SELECT alias, is_primary FROM release_aliases WHERE release_id = ?`, id)
	if err != nil {
		return fmt.Errorf("SetPrimaryAlbumAlias: fetch: %w", err)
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
		`UPDATE release_aliases SET is_primary = 1 WHERE release_id = ? AND alias = ?`, id, alias); err != nil {
		return fmt.Errorf("SetPrimaryAlbumAlias: set new: %w", err)
	}
	if primary != "" {
		if _, err := tx.ExecContext(ctx,
			`UPDATE release_aliases SET is_primary = 0 WHERE release_id = ? AND alias = ?`, id, primary); err != nil {
			return fmt.Errorf("SetPrimaryAlbumAlias: clear old: %w", err)
		}
	}
	return tx.Commit()
}

// AddArtistsToAlbum persists independent credits; track ingestion is represented by artist_tracks.
func (s *Sqlite) AddArtistsToAlbum(ctx context.Context, opts db.AddArtistsToAlbumOpts) error {
	if opts.Derived {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("AddArtistsToAlbum: BeginTx: %w", err)
	}
	defer tx.Rollback()
	for _, artistID := range opts.ArtistIDs {
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO artist_releases (artist_id, release_id, is_primary) VALUES (?,?,0)`,
			artistID, opts.AlbumID); err != nil {
			return fmt.Errorf("AddArtistsToAlbum: insert: %w", err)
		}
	}
	return tx.Commit()
}

// The album count CTEs are shared by the paginated ranking and position
// comparison (ISSUE-093). The second is limited to releases credited to an artist.
// It must start from those releases (#60): left to itself the planner walks every
// listen of the profile and scans the whole credit list for each one. CROSS JOIN
// fixes the join order, and the unary + keeps the date range from choosing the
// index, so listens are found by profile and track. The relation holds each
// artist and release pair once, so no listen is counted twice.
const (
	albumCountsCTE = `AlbumCounts AS (
				SELECT t.release_id, COUNT(*) AS listen_count
				FROM listens l
				JOIN occurrences t ON l.track_id = t.id
				WHERE l.listened_at BETWEEN ? AND ? AND t.release_id IS NOT NULL
				GROUP BY t.release_id
			)`
	artistAlbumCountsCTE = `AlbumCounts AS (
				SELECT t.release_id, COUNT(*) AS listen_count
				FROM ` + albumArtistRelations + ` ar
				CROSS JOIN occurrences t ON t.release_id = ar.release_id
				CROSS JOIN listens l ON l.track_id = t.id
				WHERE ar.artist_id = ? AND +l.listened_at BETWEEN ? AND ?
				GROUP BY t.release_id
			)`
)

// readTopAlbums ranks releases attached to heard occurrences.
func (s *Sqlite) readTopAlbums(ctx context.Context, opts db.GetItemsOpts) (*db.PaginatedResponse[db.RankedItem[*models.Album]], error) {
	if opts.Limit == 0 {
		opts.Limit = defaultItemsPerPage
	}
	offset := (opts.Page - 1) * opts.Limit
	// Calendar aggregates exclude undated events; all-time totals retain them.
	t1, t2 := db.StatisticsTimeRange(opts.Timeframe)

	counts, args := albumCountsCTE, []any{t1.Unix(), t2.Unix()}
	if opts.ArtistID != 0 {
		counts, args = artistAlbumCountsCTE, []any{opts.ArtistID, t1.Unix(), t2.Unix()}
	}
	query := `
		WITH ` + counts + `,
		RankedAlbums AS (
			SELECT release_id, listen_count,
				   RANK() OVER (ORDER BY listen_count DESC) AS rank,
				   COUNT(*) OVER () AS total_count
			FROM AlbumCounts
			ORDER BY listen_count DESC, release_id
			LIMIT ? OFFSET ?
		)
		SELECT r.release_id, rwt.title, rwt.musicbrainz_id, rwt.image, rwt.various_artists, r.listen_count, r.rank, r.total_count
		FROM RankedAlbums r
		JOIN releases_with_title rwt ON rwt.id = r.release_id
		ORDER BY r.rank, r.release_id`

	rows, err := s.queryContext(ctx, query, append(args, opts.Limit, offset)...)

	if err != nil {
		return nil, fmt.Errorf("GetTopAlbumsPaginated: %w", err)
	}
	defer rows.Close()

	// Pre-allocate slice
	albums := make([]db.RankedItem[*models.Album], 0, opts.Limit)
	var totalCount int64

	for rows.Next() {
		var a models.Album
		var mbzID, image sql.NullString
		var variousArtists int
		var item db.RankedItem[*models.Album]

		if err := rows.Scan(&a.ID, &a.Title, &mbzID, &image, &variousArtists, &a.ListenCount, &item.Rank, &totalCount); err != nil {
			return nil, err
		}

		a.MbzID = parseNullableUUID(mbzID)
		a.Image = imageurl.List(ctx, parseNullableUUID(image))
		a.VariousArtists = variousArtists == 1

		item.Item = &a
		albums = append(albums, item)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	if err := rows.Close(); err != nil {
		return nil, err
	}
	for i := range albums {
		albums[i].Item.Artists, err = s.artistsForRelease(ctx, albums[i].Item.ID)
		if err != nil {
			return nil, err
		}
	}

	return &db.PaginatedResponse[db.RankedItem[*models.Album]]{
		Items:        albums,
		TotalCount:   totalCount,
		ItemsPerPage: int32(opts.Limit),
		HasNextPage:  int64(offset+len(albums)) < totalCount,
		CurrentPage:  int32(opts.Page),
	}, nil
}

func (s *Sqlite) AlbumsWithoutImages(ctx context.Context, from int32) ([]*models.Album, error) {
	rows, err := s.queryContext(ctx, `
		SELECT id, musicbrainz_id, image, image_source, various_artists, title
		FROM releases_with_title
		WHERE image IS NULL AND id > ?
		ORDER BY id ASC LIMIT 20`,
		from)
	if err != nil {
		return nil, fmt.Errorf("AlbumsWithoutImages: %w", err)
	}
	type albumRow struct {
		album          models.Album
		variousArtists int
	}
	var raw []albumRow
	for rows.Next() {
		var r albumRow
		var mbzID, image, imageSrc sql.NullString
		if err := rows.Scan(&r.album.ID, &mbzID, &image, &imageSrc, &r.variousArtists, &r.album.Title); err != nil {
			rows.Close()
			return nil, err
		}
		r.album.MbzID = parseNullableUUID(mbzID)
		r.album.Image = imageurl.List(ctx, parseNullableUUID(image))
		raw = append(raw, r)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var albums []*models.Album
	for _, r := range raw {
		a := r.album
		a.VariousArtists = r.variousArtists == 1
		a.Artists, err = s.artistsForRelease(ctx, a.ID)
		if err != nil {
			return nil, err
		}
		albums = append(albums, &a)
	}
	return albums, rows.Err()
}

// MergeAlbums validates catalog identities before changing any relationships.
func (s *Sqlite) MergeAlbums(ctx context.Context, fromId, toId int32, replaceImage bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("MergeAlbums: BeginTx: %w", err)
	}
	defer tx.Rollback()
	if err := mergeAlbumsIn(ctx, tx, fromId, toId, replaceImage); err != nil {
		return err
	}
	return tx.Commit()
}

func mergeAlbumsIn(ctx context.Context, tx *sql.Tx, fromId, toId int32, replaceImage bool) error {
	if err := requireMergeRows(ctx, tx, "releases", fromId, toId); err != nil {
		return err
	}

	// Move only independent credits; track participation follows the moved tracks automatically.
	fromArtists, err := albumArtistsIn(ctx, tx, fromId, "artist_releases")
	if err != nil {
		return fmt.Errorf("MergeAlbums: fetch from artists: %w", err)
	}

	if replaceImage {
		var image, imageSrc sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT image, image_source FROM releases WHERE id = ?`, fromId).
			Scan(&image, &imageSrc); err != nil {
			return fmt.Errorf("merge image: %w", err)
		}
		if image.Valid {
			if _, err := tx.ExecContext(ctx,
				`UPDATE releases SET image = ?, image_source = ? WHERE id = ?`,
				image, imageSrc, toId); err != nil {
				return fmt.Errorf("MergeAlbums: update image: %w", err)
			}
		}
	}

	if _, err := tx.ExecContext(ctx,
		`UPDATE tracks SET release_id = ? WHERE release_id = ?`, toId, fromId); err != nil {
		// Direct callers also receive the specific refusal enforced by the release guard.
		if isOccurrenceGuard(err, "Cannot move release of a linked occurrence") {
			return fmt.Errorf("MergeAlbums: %w: %w", db.ErrAlbumMergeLinkedReceipts, err)
		}
		return fmt.Errorf("MergeAlbums: move tracks: %w", err)
	}

	for _, artist := range fromArtists {
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO artist_releases (artist_id, release_id, is_primary) VALUES (?,?,0)`,
			artist.ID, toId); err != nil {
			return fmt.Errorf("MergeAlbums: associate artist: %w", err)
		}
	}

	// Move profile metadata supported by the destination's listens before removing the source.
	if err := mergeMetadataRelease(ctx, tx, fromId, toId); err != nil {
		return fmt.Errorf("MergeAlbums: preserve metadata: %w", err)
	}
	// Preserve the source names as secondary aliases, including their import provenance.
	if _, err := tx.ExecContext(ctx, `
		INSERT OR IGNORE INTO release_aliases(release_id,alias,source,is_primary)
		SELECT ?,alias,source,0 FROM release_aliases WHERE release_id=?`, toId, fromId); err != nil {
		return fmt.Errorf("MergeAlbums: preserve aliases: %w", err)
	}
	// Only the explicit source is removed; unrelated unplayed media is preserved.
	if _, err := tx.ExecContext(ctx, `DELETE FROM releases WHERE id=?`, fromId); err != nil {
		return fmt.Errorf("MergeAlbums: delete source: %w", err)
	}
	return nil
}

// CountAlbums counts known releases only.
func (s *Sqlite) CountAlbums(ctx context.Context, timeframe db.Timeframe) (int64, error) {
	// Calendar aggregates exclude undated events; all-time totals retain them.
	t1, t2 := db.StatisticsTimeRange(timeframe)
	var count int64
	err := s.queryRowContext(ctx, `
		SELECT COUNT(DISTINCT t.release_id)
		FROM listens l JOIN occurrences t ON l.track_id = t.id
		WHERE l.listened_at BETWEEN ? AND ?`,
		t1.Unix(), t2.Unix()).Scan(&count)
	return count, err
}

// CountNewAlbums probes earlier occurrences only for known releases heard in the period.
// The physical inner table is explicitly profile-filtered to avoid materializing the history CTE.
func (s *Sqlite) CountNewAlbums(ctx context.Context, timeframe db.Timeframe) (int64, error) {
	// Candidate bounds exclude undated events; prior evidence still uses the whole profile history.
	result, err := s.NewAlbumDiscovery(ctx, timeframe)
	return result.Count, err
}

// UpdateTrackAlbumArtwork applies only if the track still belongs to the album reviewed by the caller.
func (s *Sqlite) UpdateTrackAlbumArtwork(ctx context.Context, trackID, albumID int32, image uuid.UUID, source string) error {
	if trackID <= 0 || albumID <= 0 || image == uuid.Nil || source == "" {
		return db.ErrInvalidInput
	}
	result, err := s.db.ExecContext(ctx, `UPDATE releases SET image=?,image_source=? WHERE id=? AND EXISTS (SELECT 1 FROM tracks WHERE id=? AND release_id=?)`, image.String(), source, albumID, trackID, albumID)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return db.ErrConflict
	}
	return nil
}

// SetAlbumImageIfMissing stores an automatically found image only while there is none, so a
// slower lookup never replaces an upload or a restored cover (ISSUE-307).
func (s *Sqlite) SetAlbumImageIfMissing(ctx context.Context, id int32, image uuid.UUID, source string) (bool, error) {
	if id <= 0 || image == uuid.Nil || source == "" {
		return false, db.ErrInvalidInput
	}
	result, err := s.db.ExecContext(ctx,
		`UPDATE releases SET image = ?, image_source = ? WHERE id = ? AND image IS NULL`, image.String(), source, id)
	if err != nil {
		return false, fmt.Errorf("SetAlbumImageIfMissing: %w", err)
	}
	rows, err := result.RowsAffected()
	return rows > 0, err
}

// RandomAlbumWithoutImage returns one pending ID with equal chance for each, or 0 (ISSUE-307).
func (s *Sqlite) RandomAlbumWithoutImage(ctx context.Context) (int32, error) {
	var id int32
	err := s.queryRowContext(ctx,
		`SELECT id FROM releases WHERE image IS NULL ORDER BY random() LIMIT 1`).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("RandomAlbumWithoutImage: %w", err)
	}
	return id, nil
}
