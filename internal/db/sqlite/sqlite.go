package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	enrichtypes "github.com/ebrgr/tunetrail/internal/enrichment/types"
	"github.com/ebrgr/tunetrail/internal/models"
	appsettings "github.com/ebrgr/tunetrail/internal/settings"
	"github.com/google/uuid"
)

const defaultItemsPerPage = 20

type Sqlite struct {
	db              *sql.DB
	statsObserver   *sql.DB
	statsConnection *sql.Conn
	// settleConnection and changes back dataVersion (ISSUE-395).
	settleConnection *sql.Conn
	changes          *changeTracker
	chartsCache      metadataChartsCache
	closeOnce        sync.Once
	// reuse keeps the all-time Home aggregates of the current data generation (#56).
	reuse                reuseCache
	dsn                  string
	statsCache           historicalStatsCache
	awardsCache          awardsCache
	occurrenceProofCache occurrenceReleaseCache
	artistFoldCache      artistFoldCache
	// rediscovery caches the candidates of the background "worth rediscovering" scan (ISSUE-301).
	rediscovery       *rediscoveryCache
	relayRuntime      atomic.Pointer[RelayRuntime]
	relayJitter       func(int64) int64
	ingestClock       func() time.Time
	ingestAlertMu     sync.Mutex
	ingestAlerts      map[ingestAlertKey]time.Time
	enrichmentReady   atomic.Bool
	enrichmentHistory atomic.Bool
	historyMu         sync.Mutex
	historyProfile    int32
	historyOccurrence int64
	// historyAlbum is the album being admitted ahead of the scan (#85); historyMu guards it.
	historyAlbum     historyAlbum
	historyScanAfter time.Time
	// enrichmentSourceLabels maps each provider id of this process to the source label it writes;
	// enrichmentInstances holds the current instance per source label. Both are set when the
	// enrichment registry is configured, so the health center can compute "sem dado" at read time.
	metadataSearchRegistry *enrichtypes.Registry
	enrichmentMu           sync.RWMutex
	enrichmentWaiting      map[int32]map[string]int
	enrichmentPause        time.Time // Retries wait until then, see pauseRetries (ISSUE-402).
	enrichmentSourceLabels map[string]string
	enrichmentInstances    map[string]string
	enrichmentDefaults     map[string]appsettings.EnrichmentProviderSetting
	// absenceKinds lists, per source label, the entity kinds whose definitive empty answers this
	// process records. Tests replace it with simulated sources.
	absenceKinds map[string][]db.EnrichmentAbsenceKind
	// Diagnostic codes are bounded process-local observations; legacy answers have no invented reason.
	enrichmentReasons map[enrichmentReasonKey]string
	// reconsultEntities remembers, in memory, the entities whose user-requested reconsult must
	// reach the external source instead of the providers' in-memory caches.
	reconsultMu       sync.Mutex
	reconsultEntities map[reconsultKey]uint64
	reconsultSequence uint64
}

// New opens the database kept in configDir, the configuration folder, creating it when missing (#158).
func New(configDir string) (*Sqlite, error) {
	return newDatabase(configDir, true)
}

// NewExisting refuses to create a database when resetting credentials.
func NewExisting(configDir string) (*Sqlite, error) {
	return newDatabase(configDir, false)
}

// newDatabase selects and validates the persistent database of configDir before use.
func newDatabase(configDir string, allowCreate bool) (*Sqlite, error) {
	databasePath, err := bootstrap(configDir, allowCreate)
	if err != nil {
		return nil, fmt.Errorf("sqlite.New: bootstrap: %w", err)
	}
	dsn := sqliteURI(databasePath) + "?mode=rw&_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)&_pragma=synchronous(FULL)"
	db, err := openObserved(dsn)
	if err != nil {
		return nil, fmt.Errorf("sqlite.New: open: %w", err)
	}

	// The observer validates the file after registering the tracker, before the main pool connects.
	return newStatsStore(db, dsn)
}

// NewInMemory opens an isolated in-memory SQLite database with the current schema, copied from a
// per-process template. Each call produces an independent database, making it safe for parallel tests.
// Not intended for production use.
func NewInMemory() (*Sqlite, error) {
	memoryMu.Lock()
	defer memoryMu.Unlock()
	dsn := memoryDSN()
	sqldb, err := openMemory(dsn)
	if err != nil {
		return nil, fmt.Errorf("sqlite.NewInMemory: %w", err)
	}
	s, err := newStatsStore(sqldb, dsn)
	if err != nil {
		return nil, err
	}
	// Copy only after the store has registered the tracker for its connections.
	if err := copyMemoryTemplate(context.Background(), sqldb); err != nil {
		s.Close(context.Background())
		return nil, fmt.Errorf("sqlite.NewInMemory: %w", err)
	}
	// Tests read small databases: waiting for the rediscovery scan keeps their pages stable.
	s.rediscovery.firstWait = 10 * time.Second
	return s, nil
}

// Not part of the DB interface this package implements. Only used for testing.
func (s *Sqlite) Exec(query string, args ...any) error {
	_, err := s.db.Exec(query, args...)
	return err
}

// Not part of the DB interface this package implements. Only used for testing.
func (s *Sqlite) RowExists(query string, args ...any) (bool, error) {
	var exists bool
	err := s.db.QueryRow(query, args...).Scan(&exists)
	return exists, err
}

func (s *Sqlite) Count(query string, args ...any) (count int, err error) {
	err = s.db.QueryRow(query, args...).Scan(&count)
	return
}

// Exposes db.QueryRow. Only used for testing. Not part of the DB interface this package implements.
func (s *Sqlite) QueryRow(query string, args ...any) *sql.Row {
	return s.db.QueryRow(query, args...)
}

func (s *Sqlite) Ping(ctx context.Context) error {
	return s.db.PingContext(ctx)
}

func (s *Sqlite) Close(_ context.Context) {
	// Close the pools before giving up this store's tracker reference, exactly once.
	s.closeOnce.Do(func() {
		// Stop the rediscovery scan first: it reads through the pool closed below.
		if s.rediscovery != nil {
			s.rediscovery.close()
		}
		if s.statsConnection != nil {
			s.statsConnection.Close()
			if s.settleConnection != nil {
				s.settleConnection.Close()
			}
			s.statsObserver.Close()
		}
		s.db.Close()
		if s.changes != nil {
			s.changes.release(s.dsn)
		}
	})
}

// artistsForTrack fetches artists for a track as []models.SimpleArtist,
// replacing the PG get_artists_for_track() function.
func (s *Sqlite) artistsForTrack(ctx context.Context, trackID int32) ([]models.SimpleArtist, error) {
	// Show linked and unlinked occurrence credits without duplicating legacy artists.
	rows, err := s.db.QueryContext(ctx, occurrenceArtistCredits, trackID, trackID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var artists []models.SimpleArtist
	for rows.Next() {
		var a models.SimpleArtist
		var isPrimary int
		if err := rows.Scan(&a.ID, &a.Name, &isPrimary); err != nil {
			return nil, err
		}
		artists = append(artists, a)
	}
	return artists, rows.Err()
}

// artistsForRelease fetches artists for a release as []models.SimpleArtist,
// replacing the PG get_artists_for_release() function.
func (s *Sqlite) artistsForRelease(ctx context.Context, releaseID int32) ([]models.SimpleArtist, error) {
	// Ordinary reads use the pool; transactional callers pass their transaction below.
	return artistsForReleaseIn(ctx, s.db, releaseID)
}

type catalogQuerier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// artistsForReleaseIn keeps merge reads on the same SQLite connection and snapshot.
func artistsForReleaseIn(ctx context.Context, q catalogQuerier, releaseID int32) ([]models.SimpleArtist, error) {
	return albumArtistsIn(ctx, q, releaseID, albumArtistRelations)
}

// albumArtistsIn selects live participation or persisted credits on the caller's snapshot.
func albumArtistsIn(ctx context.Context, q catalogQuerier, releaseID int32, relation string) ([]models.SimpleArtist, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT a.id, awn.name, ar.is_primary
		FROM `+relation+` ar
		JOIN artists_with_name awn ON awn.id = ar.artist_id
		JOIN artists a ON a.id = ar.artist_id
		WHERE ar.release_id = ?
		ORDER BY ar.is_primary DESC, awn.name`,
		releaseID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var artists []models.SimpleArtist
	for rows.Next() {
		var a models.SimpleArtist
		var isPrimary int
		if err := rows.Scan(&a.ID, &a.Name, &isPrimary); err != nil {
			return nil, err
		}
		artists = append(artists, a)
	}
	return artists, rows.Err()
}

// exportArtists reads detailed credits from either the track or release association table.
func exportArtists(ctx context.Context, q catalogQuerier, relation, column string, id int32) ([]models.ArtistWithFullAliases, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT a.id, awn.name, a.musicbrainz_id, a.image, a.image_source, at2.is_primary
		FROM `+relation+` at2
		JOIN artists_with_name awn ON awn.id = at2.artist_id
		JOIN artists a ON a.id = at2.artist_id
		WHERE at2.`+column+` = ?
		ORDER BY at2.is_primary DESC, awn.name,a.id`,
		id,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var artists []models.ArtistWithFullAliases
	for rows.Next() {
		var a models.ArtistWithFullAliases
		var mbzID, image, imageSrc sql.NullString
		var primary bool
		if err := rows.Scan(&a.ID, &a.Name, &mbzID, &image, &imageSrc, &primary); err != nil {
			return nil, err
		}
		a.MbzID = parseNullableUUID(mbzID)
		a.Image = parseNullableUUID(image)
		a.ImageSource = imageSrc.String
		a.IsPrimary = primary

		artists = append(artists, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for i := range artists {
		aliases, err := queryEntityAliases(ctx, q, "artist_aliases", "artist_id", artists[i].ID)
		if err != nil {
			return nil, err
		}
		artists[i].Aliases = aliases
	}
	return artists, nil
}

// getAliasesForEntity fetches all aliases for an entity from the given alias table.
func queryEntityAliases(ctx context.Context, q catalogQuerier, table, idCol string, id int32) ([]models.Alias, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT alias, source, is_primary FROM `+table+` WHERE `+idCol+` = ? ORDER BY is_primary DESC, alias`, id)
	if err != nil {
		return nil, err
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

// nullableUUID converts a *uuid.UUID to a sql.NullString for storage.
func nullableUUID(u *uuid.UUID) sql.NullString {
	if u == nil || *u == uuid.Nil {
		return sql.NullString{}
	}
	return sql.NullString{String: u.String(), Valid: true}
}

// parseNullableUUID converts a sql.NullString from storage back to *uuid.UUID.
func parseNullableUUID(s sql.NullString) *uuid.UUID {
	if !s.Valid || s.String == "" {
		return nil
	}
	u, err := uuid.Parse(s.String)
	if err != nil {
		return nil
	}
	return &u
}

// PurgeAllData removes history, catalog and receipt provenance in one transaction.
func (s *Sqlite) PurgeAllData(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("PurgeAllData: BeginTx: %w", err)
	}
	defer tx.Rollback()
	// Delete the events first so open relay work is discarded.
	// The remaining cascades clean up junction and alias tables.
	for _, stmt := range []string{
		`DELETE FROM recording_feedback WHERE profile_id IN (SELECT id FROM listening_profiles)`,
		`DELETE FROM listens`,
		`DELETE FROM ingest_events`,
		`DELETE FROM ingest_discards`,
		`DELETE FROM tracks`,
		`DELETE FROM releases`,
		`DELETE FROM artists`,
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("PurgeAllData: %w", err)
		}
	}
	if err := deleteShadowIntegrations(ctx, tx, 0); err != nil {
		return fmt.Errorf("PurgeAllData: %w", err)
	}
	return tx.Commit()
}

// compile-time assertion that *Sqlite implements db.DB
var _ db.DB = (*Sqlite)(nil)
