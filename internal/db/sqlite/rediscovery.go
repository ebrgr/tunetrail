package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/ebrgr/TuneTrail/internal/db"
	"github.com/ebrgr/TuneTrail/internal/imageurl"
	"github.com/ebrgr/TuneTrail/internal/logger"
	"github.com/ebrgr/TuneTrail/internal/models"
	"github.com/google/uuid"
)

// rediscoveryPool is the number of candidates a scan keeps: more than the five shown, so that
// a suggestion heard again can be replaced before the next scan.
const rediscoveryPool = 15

// rediscoveryScanQuery applies the fixed rule of ten dated plays (ISSUE-301). It walks the whole
// dated history of one profile, so it never runs inside a request. It sums per occurrence first and then per recording, and takes MAX over every dated
// play so that a recording heard again in another edition is not suggested.
const rediscoveryScanQuery = `
	WITH per_occurrence AS MATERIALIZED (
		SELECT track_id, COUNT(*) AS plays, MAX(listened_at) AS last_at
		FROM listens WHERE listened_at BETWEEN ? AND ?
		GROUP BY track_id
	)
	SELECT MIN(o.id)
	FROM per_occurrence p JOIN occurrences o ON o.id = p.track_id
	GROUP BY o.recording_id
	HAVING SUM(p.plays) >= 10 AND MAX(p.last_at) < ?
	ORDER BY SUM(p.plays) DESC, MAX(p.last_at), o.recording_id
	LIMIT ?`

// scanRediscovery returns one heard occurrence per candidate recording, best first.
func (s *Sqlite) scanRediscovery(ctx context.Context, cutoff, now time.Time) ([]int32, error) {
	rows, err := s.queryContext(ctx, rediscoveryScanQuery, db.DatedListenStart, now.Unix(), cutoff.Unix(), rediscoveryPool)
	if err != nil {
		return nil, fmt.Errorf("scan rediscovery: %w", err)
	}
	defer rows.Close()
	var ids []int32
	for rows.Next() {
		var id int32
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan rediscovery: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// rediscoveryArtistScanQuery applies the same rule of ten dated plays to artists (ISSUE-368).
// It credits each occurrence to every artist the history page shows for it, so an artist reached
// through a featured credit counts too. Like the recording scan, it never runs inside a request.
const rediscoveryArtistScanQuery = `
	WITH per_occurrence AS MATERIALIZED (
		SELECT track_id, COUNT(*) AS plays, MAX(listened_at) AS last_at
		FROM listens WHERE listened_at BETWEEN ? AND ?
		GROUP BY track_id
	)
	SELECT r.artist_id
	FROM per_occurrence p JOIN ` + occurrenceArtistRelations + ` r ON r.track_id = p.track_id
	GROUP BY r.artist_id
	HAVING SUM(p.plays) >= 10 AND MAX(p.last_at) < ?
	ORDER BY SUM(p.plays) DESC, MAX(p.last_at), r.artist_id
	LIMIT ?`

// scanRediscoveryArtists returns the candidate artists, most played first.
func (s *Sqlite) scanRediscoveryArtists(ctx context.Context, cutoff, now time.Time) ([]int32, error) {
	rows, err := s.queryContext(ctx, rediscoveryArtistScanQuery, db.DatedListenStart, now.Unix(), cutoff.Unix(), rediscoveryPool)
	if err != nil {
		return nil, fmt.Errorf("scan rediscovery artists: %w", err)
	}
	defer rows.Close()
	var ids []int32
	for rows.Next() {
		var id int32
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan rediscovery artists: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// rediscoveryArtistHeardQuery and rediscoveryArtistPlaysQuery re-read one candidate artist at
// request time, through the (track_id, listened_at) index. Like rediscoveryCheckQuery they run
// unscoped on the pool, so each one filters the profile explicitly (ISSUE-368).
const rediscoveryArtistHeardQuery = `
	SELECT EXISTS(SELECT 1 FROM ` + occurrenceArtistRelations + ` r
		CROSS JOIN listens l INDEXED BY idx_listens_track_id_listened_at
		WHERE r.artist_id = ? AND l.track_id = r.track_id AND l.listened_at >= ? AND l.profile_id = ?)`

const rediscoveryArtistPlaysQuery = `
	SELECT l.listened_at FROM ` + occurrenceArtistRelations + ` r
	CROSS JOIN listens l INDEXED BY idx_listens_track_id_listened_at
	WHERE r.artist_id = ? AND l.track_id = r.track_id AND l.listened_at >= ? AND l.listened_at < ? AND l.profile_id = ?
	ORDER BY l.listened_at`

// rediscoveryArtistRow is the cached check of one artist: its dated plays, oldest first.
type rediscoveryArtistRow struct {
	id      int32
	listens []int64
}

// checkRediscoveryArtists keeps, in scan order, the first candidates that are still not heard
// since the cutoff and still have ten dated plays. It stops once enough are found, so only the
// shown artists have their plays read.
func (s *Sqlite) checkRediscoveryArtists(ctx context.Context, candidates []int32, cutoff time.Time) ([]rediscoveryArtistRow, error) {
	profile := db.ProfileID(ctx)
	var out []rediscoveryArtistRow
	for _, id := range candidates {
		if len(out) == rediscoveryShown {
			break
		}
		var heard bool
		if err := s.db.QueryRowContext(ctx, rediscoveryArtistHeardQuery, id, cutoff.Unix(), profile).Scan(&heard); err != nil {
			return nil, fmt.Errorf("check rediscovery artist: %w", err)
		}
		if heard {
			continue
		}
		rows, err := s.db.QueryContext(ctx, rediscoveryArtistPlaysQuery, id, db.DatedListenStart, cutoff.Unix(), profile)
		if err != nil {
			return nil, fmt.Errorf("check rediscovery artist: %w", err)
		}
		row := rediscoveryArtistRow{id: id}
		for rows.Next() {
			var at int64
			if err := rows.Scan(&at); err != nil {
				rows.Close()
				return nil, fmt.Errorf("check rediscovery artist: %w", err)
			}
			row.listens = append(row.listens, at)
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		// Deletions or a split made after the scan can bring an artist below the rule.
		if len(row.listens) >= 10 {
			out = append(out, row)
		}
	}
	return out, nil
}

// rediscoveryActive reports whether the profile has a listen in the last RediscoveryActiveDays.
func (s *Sqlite) rediscoveryActive(ctx context.Context, now time.Time) (bool, error) {
	var active bool
	err := s.queryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM listens WHERE listened_at BETWEEN ? AND ?)`,
		now.AddDate(0, 0, -db.RediscoveryActiveDays).Unix(), now.Unix()).Scan(&active)
	return active, err
}

// rediscoveryArtist loads the display data of one artist; the plays come from the check.
func (s *Sqlite) rediscoveryArtist(ctx context.Context, row rediscoveryArtistRow) (db.RediscoveryArtist, error) {
	item := db.RediscoveryArtist{Artist: models.Artist{ID: row.id}, Plays: int64(len(row.listens)), Listens: row.listens,
		LastListen: time.Unix(row.listens[len(row.listens)-1], 0).UTC()}
	var image sql.NullString
	err := s.queryRowContext(ctx, `SELECT awn.name, a.image FROM artists_with_name awn JOIN artists a ON a.id = awn.id WHERE a.id = ?`,
		row.id).Scan(&item.Artist.Name, &image)
	if err != nil {
		return item, err
	}
	var id *uuid.UUID
	if image.Valid {
		if parsed, err := uuid.Parse(image.String); err == nil {
			id = &parsed
		}
	}
	item.Artist.Image = imageurl.List(ctx, id)
	return item, nil
}

// rediscoveryCheckQuery re-reads only the candidate recordings, resolving each through its
// current recording so that merges and splits made after the scan are honored.
//
// The candidates are the most played recordings, so reading each of their rows does not fit the
// request budget. Plays are counted from the (profile_id, track_id) index alone, minus the undated
// ones; "heard since the cutoff" and the last date are seeks in (track_id, listened_at). A listen
// dated in the future therefore counts as heard. The hints name existing indexes (ISSUE-301). A
// hint cannot apply to the scoping CTE, so this query runs unscoped on the pool and every read of
// listens filters the profile explicitly.
func rediscoveryCheckQuery(profile int32, candidates []int32, cutoff time.Time) (string, []any) {
	args := make([]any, 0, len(candidates)+10)
	for _, id := range candidates {
		args = append(args, id)
	}
	args = append(args, cutoff.Unix(), profile,
		profile, db.DatedListenStart, profile,
		db.DatedListenStart, cutoff.Unix(), profile,
		rediscoveryShown)
	return `
	WITH wanted AS MATERIALIZED (
		SELECT DISTINCT recording_id FROM occurrences WHERE id IN (?` + strings.Repeat(",?", len(candidates)-1) + `)
	), forgotten AS MATERIALIZED (
		SELECT w.recording_id FROM wanted w WHERE NOT EXISTS (
			SELECT 1 FROM occurrences o CROSS JOIN listens l INDEXED BY idx_listens_track_id_listened_at
			WHERE o.recording_id = w.recording_id AND l.track_id = o.id AND l.listened_at >= ? AND l.profile_id = ?)
	), editions AS MATERIALIZED (
		SELECT f.recording_id, o.id,
			(SELECT COUNT(*) FROM listens l INDEXED BY idx_listens_profile_track
				WHERE l.profile_id = ? AND l.track_id = o.id)
			- (SELECT COUNT(*) FROM listens l INDEXED BY idx_listens_track_id_listened_at
				WHERE l.track_id = o.id AND l.listened_at < ? AND l.profile_id = ?) AS plays,
			(SELECT l.listened_at FROM listens l INDEXED BY idx_listens_track_id_listened_at
				WHERE l.track_id = o.id AND l.listened_at >= ? AND l.listened_at < ? AND l.profile_id = ?
				ORDER BY l.listened_at DESC LIMIT 1) AS last_at
		FROM forgotten f CROSS JOIN occurrences o ON o.recording_id = f.recording_id
	)
	SELECT MIN(id) FILTER (WHERE last_at IS NOT NULL), SUM(plays), MAX(last_at)
	FROM editions
	GROUP BY recording_id
	HAVING SUM(plays) >= 10
	ORDER BY SUM(plays) DESC, MAX(last_at), recording_id
	LIMIT ?`, args
}

// rediscoveryShown caps the list on the Home page.
const rediscoveryShown = 5

type rediscoveryRow struct {
	id          int32
	plays, last int64
}

// checkRediscovery returns the candidates that are still eligible, with live counts and dates.
func (s *Sqlite) checkRediscovery(ctx context.Context, candidates []int32, cutoff time.Time) ([]rediscoveryRow, error) {
	if len(candidates) == 0 {
		return nil, nil
	}
	query, args := rediscoveryCheckQuery(db.ProfileID(ctx), candidates, cutoff)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("check rediscovery: %w", err)
	}
	defer rows.Close()
	var out []rediscoveryRow
	for rows.Next() {
		var r rediscoveryRow
		if err := rows.Scan(&r.id, &r.plays, &r.last); err != nil {
			return nil, fmt.Errorf("check rediscovery: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

const (
	// rediscoveryInterval is the minimum pause between two scans of one profile.
	rediscoveryInterval = time.Minute
	// rediscoveryDuty stretches that pause on slow histories: a scan never takes more than one
	// twentieth of the time.
	rediscoveryDuty = 20
	// rediscoveryFirstWait lets a small history show its list on the very first visit.
	rediscoveryFirstWait = 80 * time.Millisecond
	rediscoveryTimeout   = time.Minute
)

// rediscoveryCache holds identifiers only: at most one small entry per profile, no titles,
// covers or listens. It lives in memory and is rebuilt after a restart.
type rediscoveryCache struct {
	mu      sync.Mutex
	entries map[int32]*rediscoveryEntry
	// running is process wide: scans never pile up, whatever the number of profiles.
	running bool
	closed  bool
	ctx     context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	// interval and firstWait are fields only so that tests can drive the states.
	interval, firstWait time.Duration
}

type rediscoveryEntry struct {
	// Result of the last successful scan. version and cutoff describe what it was asked for.
	scanned         bool
	ids             []int32
	artistIDs       []int32
	version, cutoff int64
	failed          bool
	next            time.Time
	done            chan struct{}
	// Last revalidation, reused while nothing was written to the database.
	checked                      []rediscoveryRow
	checkedArtists               []rediscoveryArtistRow
	checkedVersion, checkedUntil int64
	checkedValid                 bool
}

func newRediscoveryCache() *rediscoveryCache {
	ctx, cancel := context.WithCancel(context.Background())
	return &rediscoveryCache{entries: map[int32]*rediscoveryEntry{}, ctx: ctx, cancel: cancel,
		interval: rediscoveryInterval, firstWait: rediscoveryFirstWait}
}

// close cancels the running scan and waits for it, before the database is closed.
func (c *rediscoveryCache) close() {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	c.cancel()
	c.wg.Wait()
}

// dataVersion changes on new listens, imports, deletions, merges, splits and every other write
// that can change a listening page; see changeTracker. No schema change is involved.
func (s *Sqlite) dataVersion(ctx context.Context) (int64, error) {
	if s.changes != nil {
		return s.changes.settledGeneration(ctx, s.statsConnection, s.settleConnection)
	}
	var version int64
	err := s.statsConnection.QueryRowContext(ctx, `PRAGMA data_version`).Scan(&version)
	return version, err
}

// startRediscovery schedules a scan when the cached selection is outdated and allowed to run.
// The caller holds the cache lock.
func (s *Sqlite) startRediscovery(profile int32, e *rediscoveryEntry, version int64, cutoff, now time.Time) {
	c := s.rediscovery
	outdated := !e.scanned || e.version != version || e.cutoff != cutoff.Unix()
	if !outdated || c.running || c.closed || time.Now().Before(e.next) {
		return
	}
	c.running = true
	done := make(chan struct{})
	e.done = done
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		defer close(done)
		ctx, cancel := context.WithTimeout(db.WithProfile(c.ctx, profile), rediscoveryTimeout)
		defer cancel()
		start := time.Now()
		ids, err := s.scanRediscovery(ctx, cutoff, now)
		// ISSUE-368: the artists are scanned in the same run, under the same state and key.
		var artistIDs []int32
		if err == nil {
			artistIDs, err = s.scanRediscoveryArtists(ctx, cutoff, now)
		}
		took := time.Since(start)
		c.mu.Lock()
		defer c.mu.Unlock()
		c.running = false
		e.done = nil
		e.next = time.Now().Add(max(c.interval, min(rediscoveryDuty*took, time.Hour)))
		if c.interval == 0 {
			e.next = time.Time{}
		}
		e.failed = err != nil
		if err != nil {
			if c.ctx.Err() == nil {
				logger.FromContext(ctx).Err(err).Msg("Rediscovery scan failed")
			}
			return
		}
		// The version read before the scan is kept, so a write made during it scans again.
		e.artistIDs = artistIDs
		e.scanned, e.ids, e.version, e.cutoff, e.checkedValid = true, ids, version, cutoff.Unix(), false
	}()
}

// GetRediscovery returns up to five much played recordings not heard since cutoff, and up to five
// artists under the same rule (ISSUE-368). The full history scan runs outside the request; what
// the request shows is re-read from the candidates, so a recording or artist just heard or
// deleted is never suggested from the cache.
func (s *Sqlite) GetRediscovery(ctx context.Context, cutoff, now time.Time) (db.Rediscovery, error) {
	var out db.Rediscovery
	profile := db.ProfileID(ctx)
	c := s.rediscovery
	if profile <= 0 || c == nil {
		return out, nil
	}
	version, err := s.dataVersion(ctx)
	if err != nil {
		return out, fmt.Errorf("rediscovery version: %w", err)
	}
	c.mu.Lock()
	e := c.entries[profile]
	if e == nil {
		e = &rediscoveryEntry{}
		c.entries[profile] = e
	}
	s.startRediscovery(profile, e, version, cutoff, now)
	if done := e.done; !e.scanned && done != nil {
		wait := c.firstWait
		c.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
			return out, ctx.Err()
		case <-time.After(wait):
		}
		c.mu.Lock()
	}
	if !e.scanned {
		out.Pending = !e.failed
		c.mu.Unlock()
		return out, nil
	}
	ids, rows, artistIDs, artists := e.ids, e.checked, e.artistIDs, e.checkedArtists
	// The cutoff moves once a day and makes recordings eligible without any write, so it takes
	// part in the key.
	fresh := e.checkedValid && e.checkedVersion == version && e.checkedUntil == cutoff.Unix()
	c.mu.Unlock()
	if !fresh {
		if rows, err = s.checkRediscovery(ctx, ids, cutoff); err != nil {
			return out, err
		}
		if artists, err = s.checkRediscoveryArtists(ctx, artistIDs, cutoff); err != nil {
			return out, err
		}
		c.mu.Lock()
		e.checkedArtists = artists
		e.checked, e.checkedVersion, e.checkedUntil, e.checkedValid = rows, version, cutoff.Unix(), true
		c.mu.Unlock()
	}
	for _, row := range rows {
		item, err := s.rediscoveryItem(ctx, row)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return out, fmt.Errorf("rediscovery item: %w", err)
		}
		out.Items = append(out.Items, item)
	}
	if len(artists) == 0 {
		return out, nil
	}
	// The activity test depends on the clock, not on a write, so it is never cached.
	active, err := s.rediscoveryActive(ctx, now)
	if err != nil || !active {
		return out, err
	}
	for _, row := range artists {
		item, err := s.rediscoveryArtist(ctx, row)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return out, fmt.Errorf("rediscovery artist: %w", err)
		}
		out.Artists = append(out.Artists, item)
	}
	return out, nil
}

// rediscoveryItem loads the display data of one occurrence the profile has heard.
func (s *Sqlite) rediscoveryItem(ctx context.Context, row rediscoveryRow) (db.RediscoveryItem, error) {
	item := db.RediscoveryItem{Track: models.Track{ID: row.id}, Plays: row.plays, LastListen: time.Unix(row.last, 0).UTC()}
	err := s.queryRowContext(ctx, `
		SELECT COALESCE(o.presented_title, (
		    SELECT alias FROM track_aliases
		    WHERE track_id = o.legacy_track_id AND is_primary = 1 ORDER BY alias LIMIT 1
		), '') FROM occurrences o WHERE o.id = ?`, row.id).Scan(&item.Track.Title)
	if err != nil {
		return item, err
	}
	if item.Track.Artists, err = s.artistsForTrack(ctx, row.id); err != nil {
		return item, err
	}
	image, err := s.imageForTrack(ctx, row.id)
	if err != nil {
		return item, err
	}
	item.Track.Image = imageurl.List(ctx, image)
	return item, nil
}
