package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
)

type awardOccurrence struct {
	recording, release, duration int64
	artists                      []int64
}
type awardProgress struct {
	profile                                    int32
	zone                                       *time.Location
	rules                                      []db.AchievementRule
	version, count, cursor, lastAt, nextFuture int64
	catalog                                    map[int64]awardOccurrence
	tracks, albums, artists                    map[int64]int64
	seconds, days, streak, longest             int64
	lastDay                                    time.Time
	earned                                     map[string]db.ProfileAward
	pending                                    []db.ProfileAward
}
type awardCacheKey struct {
	profile int32
	zone    string
}
type awardsCache struct {
	once    sync.Once
	gate    chan struct{}
	entries map[awardCacheKey]*awardProgress
	order   []awardCacheKey
	// Counters let tests prove that unchanged visits and appends do not replay history.
	fullReads, deltaReads int
	// Test seam (ISSUE-398): runs between the history read and the award inserts.
	afterRead func()
}

// ProfileAwards lazily replays a cold history, then advances aggregate counters by export cursor.
// Only successful reads and writes publish cache entries; failed reads cannot create awards.
func (s *Sqlite) ProfileAwards(ctx context.Context, zone *time.Location, now time.Time, count int64, rules []db.AchievementRule) ([]db.ProfileAward, error) {
	profile := db.ProfileID(ctx)
	if profile <= 0 {
		return nil, errors.New("awards require a profile")
	}
	if zone == nil {
		zone = time.UTC
	}
	s.awardsCache.once.Do(func() { s.awardsCache.gate = make(chan struct{}, 1) })
	select {
	case s.awardsCache.gate <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-s.awardsCache.gate }()
	version, err := s.dataVersion(ctx)
	if err != nil {
		return nil, err
	}
	key := awardCacheKey{profile, zone.String()}
	cached := s.awardsCache.entries[key]
	warm := cached != nil && cached.profile == profile && reflect.DeepEqual(cached.zone, zone) && reflect.DeepEqual(cached.rules, rules)
	if warm && cached.version == version && cached.count == count && (cached.nextFuture == 0 || cached.nextFuture > now.Unix()) && cached.lastAt <= now.Unix() {
		return readProfileAwards(ctx, s.db, profile)
	}
	progress, err := s.advanceAwards(ctx, key, cached, warm, zone, now, count, rules)
	if err != nil {
		return nil, err
	}
	if s.awardsCache.afterRead != nil {
		s.awardsCache.afterRead()
	}
	// ISSUE-398: the read transaction is already closed, so the writer lock is held only for the inserts.
	if err = s.storeAwards(ctx, profile, progress.pending); err != nil {
		return nil, err
	}
	awards, err := readProfileAwards(ctx, s.db, profile)
	if err != nil {
		return nil, err
	}
	progress.pending = nil
	// ISSUE-395: a related write that landed during this read leaves nothing cached, as before;
	// the award rows written above are not related writes and do not move the version.
	current, err := s.dataVersion(ctx)
	if err != nil {
		return awards, nil // The awards are stored; an optional cache probe cannot undo that.
	}
	if current == version {
		progress.version = version
		if s.awardsCache.entries == nil {
			s.awardsCache.entries = map[awardCacheKey]*awardProgress{}
		}
		for i, k := range s.awardsCache.order {
			if k == key {
				s.awardsCache.order = append(s.awardsCache.order[:i], s.awardsCache.order[i+1:]...)
				break
			}
		}
		s.awardsCache.order = append(s.awardsCache.order, key)
		if len(s.awardsCache.order) > 4 {
			delete(s.awardsCache.entries, s.awardsCache.order[0])
			s.awardsCache.order = s.awardsCache.order[1:]
		}
		s.awardsCache.entries[key] = progress
	}
	return awards, nil
}

// advanceAwards replays the history, or only its appended tail, inside one read snapshot. It writes
// nothing and releases its connection on return (ISSUE-398). The caller holds the cache gate.
func (s *Sqlite) advanceAwards(ctx context.Context, key awardCacheKey, cached *awardProgress, warm bool, zone *time.Location, now time.Time, count int64, rules []db.AchievementRule) (*awardProgress, error) {
	profile := key.profile
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	catalog, err := readAwardCatalog(ctx, tx)
	if err != nil {
		return nil, err
	}
	rebuild := !warm || !reflect.DeepEqual(cached.catalog, catalog) || cached.lastAt > now.Unix() || cached.cursor == 0
	after := int64(0)
	if !rebuild {
		after = cached.cursor
	}
	// Count only the append range before deciding whether a replay is necessary.
	if !rebuild {
		var appended int64
		var first sql.NullInt64
		if err = tx.QueryRowContext(ctx, `SELECT COUNT(*),MIN(listened_at) FROM listens NOT INDEXED WHERE export_sequence>? AND profile_id=? AND listened_at BETWEEN 0 AND ?`, after, profile, now.Unix()).Scan(&appended, &first); err != nil {
			return nil, err
		}
		rebuild = cached.count+appended != count || appended == 0 || (first.Valid && first.Int64 < cached.lastAt)
	}
	if rebuild {
		after = 0
	}
	var progress *awardProgress
	if rebuild {
		s.awardsCache.fullReads++
		progress = &awardProgress{profile: profile, zone: zone, rules: append([]db.AchievementRule(nil), rules...), catalog: catalog,
			tracks: map[int64]int64{}, albums: map[int64]int64{}, artists: map[int64]int64{}, earned: map[string]db.ProfileAward{}}
	} else {
		s.awardsCache.deltaReads++
		// Invalidate before mutating: a read/commit failure must never leave a usable partial cursor.
		progress = cached
	}
	delete(s.awardsCache.entries, key)
	var fallback int64
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT MIN(listened_at) FROM listens WHERE profile_id=? AND listened_at>=? AND listened_at<=?),created_at) FROM listening_profiles WHERE id=?`, profile, db.DatedListenStart, now.Unix(), profile).Scan(&fallback); err != nil {
		return nil, err
	}
	fallback = min(fallback, now.Unix())
	if err = readAwardEvents(ctx, tx, profile, after, now.Unix(), func(event awardEvent) { progress.consume(event, fallback) }); err != nil {
		return nil, err
	}
	var future sql.NullInt64
	if err = tx.QueryRowContext(ctx, `SELECT MIN(listened_at) FROM listens WHERE profile_id=? AND listened_at>?`, profile, now.Unix()).Scan(&future); err != nil {
		return nil, err
	}
	progress.nextFuture = future.Int64
	if progress.pending, err = unstoredAwards(ctx, tx, profile, progress.pending); err != nil {
		return nil, err
	}
	return progress, nil
}

// unstoredAwards drops the candidates that already have a row. ISSUE-398: a full replay earns the
// whole history again, and without this it would take the writer lock only to ignore every insert.
func unstoredAwards(ctx context.Context, tx *sql.Tx, profile int32, pending []db.ProfileAward) ([]db.ProfileAward, error) {
	if len(pending) == 0 {
		return nil, nil
	}
	// The keys match awardProgress.earned: the rule ID, or kind:entity:tier for a certification.
	rows, err := tx.QueryContext(ctx, `SELECT achievement_id FROM profile_achievements WHERE profile_id=?
 UNION ALL SELECT kind||':'||entity_id||':'||tier FROM profile_certifications WHERE profile_id=?`, profile, profile)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	stored := map[string]bool{}
	for rows.Next() {
		var key string
		if err = rows.Scan(&key); err != nil {
			return nil, err
		}
		stored[key] = true
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(pending, func(a db.ProfileAward) bool { return stored[a.ID] }), nil
}

// storeAwards inserts the newly earned awards together or not at all. ISSUE-398: taking the writer
// lock up front avoids SQLITE_BUSY_SNAPSHOT, which a deferred read transaction gets on its first
// write after another connection commits. Awards are permanent and the inserts ignore repeats, so
// writing what an earlier snapshot earned stays correct.
func (s *Sqlite) storeAwards(ctx context.Context, profile int32, pending []db.ProfileAward) error {
	if len(pending) == 0 {
		return nil
	}
	return s.withIngestWriter(ctx, func(conn *sql.Conn) error {
		for _, award := range pending {
			var err error
			if award.Kind == "" {
				_, err = conn.ExecContext(ctx, `INSERT OR IGNORE INTO profile_achievements(profile_id,achievement_id,earned_at) VALUES(?,?,?)`, profile, award.ID, award.EarnedAt)
			} else {
				_, err = conn.ExecContext(ctx, `INSERT OR IGNORE INTO profile_certifications(profile_id,kind,entity_id,tier,plays_at_award,earned_at) VALUES(?,?,?,?,?,?)`, profile, award.Kind, award.EntityID, award.Tier, award.PlaysAtAward, award.EarnedAt)
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
}

type awardEvent struct{ sequence, at, occurrence, seconds int64 }

// readAwardEvents uses the global append cursor, preserving timestamp order for retroactive dates.
func readAwardEvents(ctx context.Context, tx *sql.Tx, profile int32, after, now int64, consume func(awardEvent)) error {
	// Cold replays use the profile/time index; appends seek the global primary-key cursor.
	source := "listens"
	if after > 0 {
		source += " NOT INDEXED"
	}
	rows, err := tx.QueryContext(ctx, `SELECT export_sequence,listened_at,track_id,COALESCE(duration_played,-1) FROM `+source+` WHERE export_sequence>? AND profile_id=? AND listened_at BETWEEN 0 AND ? ORDER BY listened_at,export_sequence`, after, profile, now)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var e awardEvent
		if err = rows.Scan(&e.sequence, &e.at, &e.occurrence, &e.seconds); err != nil {
			return err
		}
		consume(e)
	}
	return rows.Err()
}

// readAwardCatalog validates identity/duration/credits without scanning historical listens.
func readAwardCatalog(ctx context.Context, tx *sql.Tx) (map[int64]awardOccurrence, error) {
	rows, err := tx.QueryContext(ctx, `SELECT o.id,o.recording_id,COALESCE(o.release_id,0),COALESCE(t.duration,0) FROM occurrences o LEFT JOIN tracks t ON t.id=o.legacy_track_id ORDER BY o.id`)
	if err != nil {
		return nil, err
	}
	result := map[int64]awardOccurrence{}
	for rows.Next() {
		var id int64
		var o awardOccurrence
		if err = rows.Scan(&id, &o.recording, &o.release, &o.duration); err != nil {
			rows.Close()
			return nil, err
		}
		result[id] = o
	}
	err = errors.Join(rows.Err(), rows.Close())
	if err != nil {
		return nil, err
	}
	rows, err = tx.QueryContext(ctx, `SELECT track_id,artist_id FROM `+occurrenceArtistRelations+` ORDER BY track_id,artist_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, artist int64
		if err = rows.Scan(&id, &artist); err != nil {
			return nil, err
		}
		o := result[id]
		o.artists = append(o.artists, artist)
		result[id] = o
	}
	return result, rows.Err()
}

// consume records the first crossing event for each immutable criterion and certification tier.
func (p *awardProgress) consume(e awardEvent, fallback int64) {
	o := p.catalog[e.occurrence]
	p.count++
	p.cursor = max(p.cursor, e.sequence)
	p.lastAt = max(p.lastAt, e.at)
	p.tracks[o.recording]++
	if o.release > 0 {
		p.albums[o.release]++
	}
	for _, artist := range o.artists {
		p.artists[artist]++
	}
	seconds := e.seconds
	if seconds < 0 {
		seconds = o.duration
	}
	p.seconds += seconds
	at := e.at
	if at < db.DatedListenStart {
		at = fallback
	} else {
		day := db.CivilDayKey(time.Unix(at, 0).In(p.zone))
		if day != p.lastDay {
			p.days++
			if !p.lastDay.IsZero() && p.lastDay.AddDate(0, 0, 1) == day {
				p.streak++
			} else {
				p.streak = 1
			}
			p.longest = max(p.longest, p.streak)
			p.lastDay = day
		}
	}
	values := map[string]int64{"plays": p.count, "tracks": int64(len(p.tracks)), "artists": int64(len(p.artists)), "albums": int64(len(p.albums)), "time": p.seconds / 60, "days": p.days, "streak": p.longest}
	for _, rule := range p.rules {
		if values[rule.Metric] >= rule.Threshold {
			if _, ok := p.earned[rule.ID]; !ok {
				award := db.ProfileAward{ID: rule.ID, EarnedAt: at}
				p.earned[rule.ID] = award
				p.pending = append(p.pending, award)
			}
		}
	}
	p.certify("track", o.recording, p.tracks[o.recording], at)
	if o.release > 0 {
		p.certify("album", o.release, p.albums[o.release], at)
	}
}

// certify implements Maloja-style lifetime play tiers, independently of metadata or selected period.
func (p *awardProgress) certify(kind string, id, plays, at int64) {
	thresholds := [3]int64{250, 500, 1000}
	if kind == "album" {
		thresholds = [3]int64{500, 750, 1500}
	}
	for i, tier := range []string{"gold", "platinum", "diamond"} {
		if plays < thresholds[i] {
			continue
		}
		key := kind + ":" + strconv.FormatInt(id, 10) + ":" + tier
		if _, ok := p.earned[key]; !ok {
			award := db.ProfileAward{ID: key, Kind: kind, EntityID: id, Tier: tier, PlaysAtAward: thresholds[i], EarnedAt: at}
			p.earned[key] = award
			p.pending = append(p.pending, award)
		}
	}
}

type awardQuerier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// readProfileAwards never exposes a different profile and links only entities still heard by this one.
func readProfileAwards(ctx context.Context, q awardQuerier, profile int32) ([]db.ProfileAward, error) {
	rows, err := q.QueryContext(ctx, `SELECT achievement_id,earned_at FROM profile_achievements WHERE profile_id=?`, profile)
	if err != nil {
		return nil, err
	}
	var result []db.ProfileAward
	for rows.Next() {
		var a db.ProfileAward
		if err = rows.Scan(&a.ID, &a.EarnedAt); err != nil {
			rows.Close()
			return nil, err
		}
		result = append(result, a)
	}
	err = errors.Join(rows.Err(), rows.Close())
	if err != nil {
		return nil, err
	}
	rows, err = q.QueryContext(ctx, `SELECT c.kind,c.entity_id,c.tier,c.plays_at_award,c.earned_at,
 CASE c.kind WHEN 'track' THEN COALESCE((SELECT MIN(o.id) FROM occurrences o WHERE o.recording_id=c.entity_id AND EXISTS(SELECT 1 FROM listens l WHERE l.profile_id=c.profile_id AND l.track_id=o.id)),0)
 ELSE CASE WHEN EXISTS(SELECT 1 FROM occurrences o JOIN listens l ON l.track_id=o.id WHERE o.release_id=c.entity_id AND l.profile_id=c.profile_id) THEN c.entity_id ELSE 0 END END,
 CASE c.kind WHEN 'track' THEN COALESCE((SELECT COALESCE(o.presented_title,(SELECT alias FROM track_aliases WHERE track_id=o.legacy_track_id AND is_primary=1 ORDER BY alias LIMIT 1)) FROM occurrences o WHERE o.recording_id=c.entity_id AND EXISTS(SELECT 1 FROM listens l WHERE l.profile_id=c.profile_id AND l.track_id=o.id) ORDER BY o.id LIMIT 1),'')
 ELSE COALESCE((SELECT alias FROM release_aliases WHERE release_id=c.entity_id AND is_primary=1 AND EXISTS(SELECT 1 FROM occurrences o JOIN listens l ON l.track_id=o.id WHERE o.release_id=c.entity_id AND l.profile_id=c.profile_id) ORDER BY alias LIMIT 1),'') END
 FROM profile_certifications c WHERE c.profile_id=?`, profile)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var a db.ProfileAward
		if err = rows.Scan(&a.Kind, &a.EntityID, &a.Tier, &a.PlaysAtAward, &a.EarnedAt, &a.RouteID, &a.Name); err != nil {
			return nil, err
		}
		a.ID = fmt.Sprintf("%s:%d:%s", a.Kind, a.EntityID, a.Tier)
		if a.Name == "" {
			a.Name = fmt.Sprintf("#%d", a.EntityID)
		}
		result = append(result, a)
	}
	return result, rows.Err()
}
