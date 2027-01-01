package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/dedup"
	"github.com/ebrgr/tunetrail/internal/ingest"
)

// PreviewReconciliation reads candidates in one snapshot without admitting receipts or enriching metadata.
func (s *Sqlite) PreviewReconciliation(ctx context.Context, profile int32, items []ingest.Item) ([]string, error) {
	if profile <= 0 || len(items) > 100000 {
		return nil, db.ErrInvalidInput
	}
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if _, err = conn.ExecContext(ctx, "BEGIN"); err != nil {
		return nil, err
	}
	defer conn.ExecContext(context.WithoutCancel(ctx), "ROLLBACK") //nolint:errcheck // a read preview never commits writes
	// #161: a large history repeats the same few queries for every listen, so each one is prepared once.
	// The deferred Close runs before the rollback and before the connection returns to the pool.
	prepared := &statementConn{Conn: conn, statements: map[string]*sql.Stmt{}}
	defer prepared.Close()
	titles := &standaloneTitles{items: items, maxEntries: standaloneTitleMaxEntries, maxBytes: standaloneTitleMaxBytes}
	used := map[string]bool{}
	decisions := make([]string, len(items))
	for n, item := range items {
		decisions[n], err = reconciliationDecision(ctx, prepared, profile, item, "", used, titles)
		if err != nil {
			return nil, err
		}
	}
	return decisions, nil
}

// reconciliationDecision compares immutable source text as well as current catalog identity.
// Consumed candidates preserve multiplicity; the admission guard ignores siblings of its own file.
// Only the preview passes titles; the confirmation writes between decisions and passes nil (#165).
func reconciliationDecision(ctx context.Context, conn catalogConn, profile int32, item ingest.Item, file string, used map[string]bool, titles *standaloneTitles) (string, error) {
	s := item.Snapshot
	if strings.TrimSpace(s.Artist) == "" || strings.TrimSpace(s.Title) == "" || item.ListenedAt.Unix() <= 0 || item.ListenedAt.After(time.Now().Add(24*time.Hour)) {
		return "invalid", nil
	}
	at := item.ListenedAt.Unix()
	// Legacy listens can have no receipt, and catalog identification can be ambiguous before time is considered.
	// Check this exact second using title and the complete normalized credit set first.
	if existing, err := reconciliationListenAt(ctx, conn, profile, item, file, used); err != nil || existing {
		if err != nil {
			return "", err
		}
		return "existing", nil
	}
	rows, err := conn.QueryContext(ctx, `SELECT coalesce(event_id,receipt_id),listened_at,original_snapshot,state
 FROM ingest_events WHERE profile_id=? AND listened_at BETWEEN ? AND ? AND state<>'invalid'
 AND (?='' OR file_digest IS NULL OR file_digest<>?) ORDER BY listened_at,receipt_id LIMIT 256`, profile, at-2, at+2, file, file)
	if err != nil {
		return "", err
	}
	decision := "new"
	for rows.Next() {
		var id, raw, state string
		var instant int64
		if err := rows.Scan(&id, &instant, &raw, &state); err != nil {
			rows.Close()
			return "", err
		}
		if used[id] && instant == at {
			continue
		}
		var other ingest.Snapshot
		if err := json.Unmarshal([]byte(raw), &other); err != nil {
			rows.Close()
			return "", err
		}
		sameTitle := dedup.NormalizeName(s.Title) == dedup.NormalizeName(other.Title)
		sameArtist := reconciliationSameArtists(s, other)
		recording := s.Recording
		if recording == "" {
			recording = s.MappedRecording
		}
		otherRecording := other.Recording
		if otherRecording == "" {
			otherRecording = other.MappedRecording
		}
		if !(sameTitle && sameArtist) && (recording == "" || recording != otherRecording) {
			continue
		}
		conflict := (s.TrackMBID != "" && other.TrackMBID != "" && !strings.EqualFold(s.TrackMBID, other.TrackMBID)) ||
			(s.ReleaseMBID != "" && other.ReleaseMBID != "" && !strings.EqualFold(s.ReleaseMBID, other.ReleaseMBID)) || (s.Release != "" && other.Release != "" && dedup.NormalizeName(s.Release) != dedup.NormalizeName(other.Release)) || (recording != "" && otherRecording != "" && !strings.EqualFold(recording, otherRecording))
		if instant == at && sameTitle && sameArtist && !conflict {
			used[id] = true
			rows.Close()
			if state == "accepted" || state == "duplicate" {
				return "existing", nil
			}
			return "ambiguous", nil
		}
		decision = "ambiguous"
	}
	err = rows.Err()
	closeErr := rows.Close()
	if err != nil {
		return "", err
	}
	if closeErr != nil {
		return "", closeErr
	}
	if decision == "ambiguous" {
		return decision, nil
	}
	proof := occurrenceProof{strictReconciliation: true, profile: profile, fileDeclared: true, release: s.ReleaseMBID, titles: titles}
	if proof.release == "" {
		proof.release = s.MappedReleaseMBID
	}
	identity, err := identifyOccurrence(ctx, conn, s, proof)
	if err != nil {
		return "", err
	}
	if identity.reason != "" {
		return "ambiguous", nil
	}
	if identity.match.id == 0 {
		return decision, nil
	}
	rows, err = conn.QueryContext(ctx, `SELECT event_id,listened_at FROM listens WHERE profile_id=? AND track_id=? AND listened_at BETWEEN ? AND ? ORDER BY listened_at,event_id LIMIT 256`, profile, identity.match.id, at-2, at+2)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	for rows.Next() {
		var event string
		var instant int64
		if err := rows.Scan(&event, &instant); err != nil {
			return "", err
		}
		if used[event] && instant == at {
			continue
		}
		// Own-file siblings represent distinct source rows, even in the same second.
		if file != "" {
			var own int
			if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM ingest_events WHERE profile_id=? AND event_id=? AND file_digest=?`, profile, event, file).Scan(&own); err != nil {
				return "", err
			}
			if own > 0 {
				continue
			}
		}
		if instant == at {
			used[event] = true
			return "existing", nil
		}
		decision = "ambiguous"
	}
	return decision, rows.Err()
}

// reconciliationArtistSet treats separators and credit order as presentation, never as a catalog mutation.
func reconciliationArtistSet(s ingest.Snapshot) []string {
	names := s.ArtistNames
	if len(names) == 0 {
		names = []string{s.Artist}
	}
	var keys []string
	for _, name := range names {
		for _, part := range strings.FieldsFunc(name, func(r rune) bool { return r == ';' || r == '/' }) {
			if key := dedup.NormalizeName(part); key != "" {
				keys = append(keys, key)
			}
		}
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

// reconciliationSameArtists requires every credited artist, not a shared artist or a primary-only match.
func reconciliationSameArtists(a, b ingest.Snapshot) bool {
	x, y := reconciliationArtistSet(a), reconciliationArtistSet(b)
	return len(x) > 0 && slices.Equal(x, y)
}

// reconciliationListenAt recognizes legacy and accepted history without depending on receipt or catalog resolution.
func reconciliationListenAt(ctx context.Context, conn catalogConn, p int32, item ingest.Item, file string, used map[string]bool) (bool, error) {
	//nolint:gosec // the subquery is built from constants
	rows, err := conn.QueryContext(ctx, `SELECT l.event_id,
 COALESCE(o.presented_title,(SELECT alias FROM track_aliases WHERE track_id=o.legacy_track_id AND is_primary=1 ORDER BY alias LIMIT 1),''),
 (SELECT json_group_array(name) FROM `+occurrenceArtistNamesFor("o.id")+`),
 COALESCE(rec.musicbrainz_id,''),COALESCE(o.track_mbid,'')
 FROM listens l JOIN occurrences o ON o.id=l.track_id JOIN recordings rec ON rec.id=o.recording_id
 WHERE l.profile_id=? AND l.listened_at=?
 AND (?='' OR NOT EXISTS (SELECT 1 FROM ingest_events e WHERE e.profile_id=l.profile_id AND e.event_id=l.event_id AND e.file_digest=?))
 ORDER BY l.event_id LIMIT 256`, p, item.ListenedAt.Unix(), file, file)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var event, title, raw, recording, track string
		if err := rows.Scan(&event, &title, &raw, &recording, &track); err != nil {
			return false, err
		}
		if used[event] || dedup.NormalizeName(item.Snapshot.Title) != dedup.NormalizeName(title) {
			continue
		}
		var names []string
		if err := json.Unmarshal([]byte(raw), &names); err != nil {
			return false, err
		}
		if !reconciliationSameArtists(item.Snapshot, ingest.Snapshot{ArtistNames: names}) {
			continue
		}
		declared := item.Snapshot.Recording
		if declared == "" {
			declared = item.Snapshot.MappedRecording
		}
		if declared != "" && recording != "" && !strings.EqualFold(declared, recording) {
			continue
		}
		if item.Snapshot.TrackMBID != "" && track != "" && !strings.EqualFold(item.Snapshot.TrackMBID, track) {
			continue
		}
		used[event] = true
		return true, nil
	}
	return false, rows.Err()
}

// ReconciliationReceipts reports durable outcomes, including receipts awaiting the ingestion worker.
func (s *Sqlite) ReconciliationReceipts(ctx context.Context, profile int32, ids []string) (map[string]string, error) {
	result := map[string]string{}
	if profile <= 0 || len(ids) > 100000 {
		return nil, db.ErrInvalidInput
	}
	data, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT receipt_id,CASE WHEN state='retryable' AND parked_at IS NOT NULL THEN 'parked' ELSE state END FROM ingest_events WHERE profile_id=? AND receipt_id IN (SELECT value FROM json_each(?))`, profile, string(data))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, state string
		if err := rows.Scan(&id, &state); err != nil {
			return nil, err
		}
		result[id] = state
	}
	return result, rows.Err()
}

// ReconciliationProfileExists fences private state against a profile deleted while waiting for its lock.
func (s *Sqlite) ReconciliationProfileExists(ctx context.Context, p int32) error {
	var id int32
	err := s.db.QueryRowContext(ctx, "SELECT id FROM listening_profiles WHERE id=?", p).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return db.ErrNotFound
	}
	return err
}
