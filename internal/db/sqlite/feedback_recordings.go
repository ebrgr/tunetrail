package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"slices"

	"github.com/ebrgr/tunetrail/internal/db"
)

// FeedbackRecordingTracks returns the catalog rows relevant to the requested IDs
// in catalog order. An MSID may resolve to a different MBID than the first row
// supplying its metadata, so both matches must remain available to the caller.
// The caller supplies the same canonical MSID adapter as the history API.
func (s *Sqlite) FeedbackRecordingTracks(ctx context.Context, mbids, msids []string, metadata bool, derive func(map[string]any) (string, error)) ([]db.FeedbackTrack, error) {
	if !metadata {
		mbids = nil
	}
	if len(msids) == 0 {
		// The index lookup for MBIDs is cheap enough to read directly.
		return s.readFeedbackRecordingTracks(ctx, mbids, msids, metadata, derive)
	}
	// MSIDs are derived from the catalog, so even a miss needs a scan. Keep
	// only the requested matches under the same generation and profile.
	ctx = s.ReuseReads(ctx)
	shape := fmt.Sprintf("%t:%q:%q", metadata, mbids, msids)
	key := reuseKey{kind: "feedback-recordings", from: math.MinInt64, shape: shape}
	return reuseRead(ctx, s, key, nil, math.MaxInt64, func(tracks []db.FeedbackTrack) ([]db.FeedbackTrack, int) {
		copy := slices.Clone(tracks)
		size := len(shape) + 64*len(copy)
		for i := range copy {
			meta, bytes := cloneFeedbackMetadata(copy[i].Metadata)
			size += bytes + len(copy[i].RecordingMBID) + len(copy[i].RecordingMSID)
			copy[i].Metadata = meta
		}
		return copy, size
	}, func() ([]db.FeedbackTrack, error) {
		return s.readFeedbackRecordingTracks(ctx, mbids, msids, metadata, derive)
	})
}

// readFeedbackRecordingTracks reads a single snapshot of the catalog.
func (s *Sqlite) readFeedbackRecordingTracks(ctx context.Context, mbids, msids []string, metadata bool, derive func(map[string]any) (string, error)) ([]db.FeedbackTrack, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin feedback catalog read: %w", err)
	}
	defer tx.Rollback()

	const order = ` ORDER BY l.listened_at DESC,l.track_id DESC,l.event_id DESC`
	source := `FROM listens l WHERE l.profile_id=?`
	args := []any{db.ProfileID(ctx)}
	if len(msids) == 0 {
		// Known MBIDs use the recording and occurrence indexes before seeking listens.
		ids, err := json.Marshal(mbids)
		if err != nil {
			return nil, fmt.Errorf("encode feedback recording MBIDs: %w", err)
		}
		source = `FROM listens l INDEXED BY idx_listens_profile_track WHERE l.profile_id=? AND l.track_id IN (
 SELECT o.id FROM json_each(?) j CROSS JOIN recordings rec ON rec.musicbrainz_id=j.value
 CROSS JOIN occurrences o ON o.recording_id=rec.id)`
		args = append(args, string(ids))
	}
	condition := ""
	if !metadata {
		// Unmapped occurrences cannot redirect an MSID to stored MBID feedback.
		condition = ` WHERE rec.musicbrainz_id <> ''`
	}
	// Keep the catalog's ordering and distinct event durations. Durations from
	// different listens of the same occurrence can produce different MSIDs.
	entries, err := readListenMetaRows(ctx, tx, `SELECT DISTINCT 0,o.id,`+listenMetaColumns+`
 FROM (SELECT l.profile_id,l.track_id,l.listened_at,l.event_id `+source+order+` LIMIT -1) l
 JOIN occurrences o ON o.id=l.track_id JOIN recordings rec ON rec.id=o.recording_id
 LEFT JOIN releases r ON r.id=o.release_id`+condition+order, args...)
	if err != nil {
		return nil, fmt.Errorf("read feedback recording candidates: %w", err)
	}
	var artists map[int32]string
	if len(msids) > 0 {
		artists, err = feedbackArtistNames(ctx, tx, entries)
		if err != nil {
			return nil, err
		}
	}
	// A requested MSID can have a metadata row and a separate mapping row.
	// Retain the first match of each kind, as in the full catalog.
	byMBID := feedbackIDs(mbids)
	var byMSID map[string]bool
	if metadata {
		byMSID = feedbackIDs(msids)
	}
	mappings := feedbackIDs(msids)
	var tracks []db.FeedbackTrack
	for _, entry := range entries {
		var msid string
		if len(msids) > 0 {
			msid, err = derive(listenTrackMetadata(entry, artists[entry.id], nil))
			if err != nil {
				return nil, fmt.Errorf("derive feedback recording MSID: %w", err)
			}
		}
		mbid := entry.recording.String
		if byMBID[mbid] || byMSID[msid] || mbid != "" && mappings[msid] {
			wantsMetadata := byMBID[mbid] || byMSID[msid]
			var meta map[string]any
			if wantsMetadata {
				meta, err = s.listenMetadata(ctx, tx, entry)
				if err != nil {
					return nil, fmt.Errorf("read matching feedback metadata: %w", err)
				}
			}
			tracks = append(tracks, db.FeedbackTrack{RecordingMBID: mbid, RecordingMSID: msid, OccurrenceID: entry.id, Metadata: meta})
			delete(byMBID, mbid)
			delete(byMSID, msid)
			if mbid != "" {
				delete(mappings, msid)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("finish feedback catalog read: %w", err)
	}
	return tracks, nil
}

// feedbackArtistNames reads each candidate occurrence's credit once. The same
// credit CTE supplies the names and order used by the full wire projection.
func feedbackArtistNames(ctx context.Context, tx *sql.Tx, entries []listenMetaRow) (map[int32]string, error) {
	names := make(map[int32]string, len(entries))
	if len(entries) == 0 {
		return names, nil
	}
	var ids []int32
	for _, entry := range entries {
		if _, seen := names[entry.id]; !seen {
			names[entry.id] = ""
			ids = append(ids, entry.id)
		}
	}
	input, err := json.Marshal(ids)
	if err != nil {
		return nil, fmt.Errorf("encode feedback credit occurrences: %w", err)
	}
	rows, err := tx.QueryContext(ctx, `SELECT j.value,(`+
		occurrenceArtistCreditLegacy+`j.value`+occurrenceArtistCreditReceived+`j.value`+occurrenceArtistCreditGroups+
		`SELECT json_group_array(name ORDER BY is_primary DESC,position,name) FROM named WHERE name IS NOT NULL)
 FROM json_each(?) j`, string(input))
	if err != nil {
		return nil, fmt.Errorf("query feedback artist names: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int32
		var encoded string
		if err := rows.Scan(&id, &encoded); err != nil {
			return nil, fmt.Errorf("scan feedback artist names: %w", err)
		}
		var credits []string
		if err := json.Unmarshal([]byte(encoded), &credits); err != nil {
			return nil, fmt.Errorf("decode feedback artist names: %w", err)
		}
		// The wire builder inserts the separator only once the credit is nonempty.
		for _, name := range credits {
			if names[id] != "" {
				names[id] += ", "
			}
			names[id] += name
		}
	}
	return names, rows.Err()
}

// feedbackIDs indexes the requested identifiers without changing their response order.
func feedbackIDs(ids []string) map[string]bool {
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out
}

// cloneFeedbackMetadata copies the wire map and accounts for its retained strings,
// maps and artist lists under the shared cache's approximate memory limit.
func cloneFeedbackMetadata(meta map[string]any) (map[string]any, int) {
	if meta == nil {
		return nil, 0
	}
	out := make(map[string]any, len(meta))
	size := 64 + 96*len(meta)
	for k, v := range meta {
		size += len(k)
		switch v := v.(type) {
		case map[string]any:
			nested, bytes := cloneFeedbackMetadata(v)
			out[k] = nested
			size += bytes
		case []string:
			out[k] = slices.Clone(v)
			size += 24 + 16*len(v)
			for _, id := range v {
				size += len(id)
			}
		case string:
			out[k] = v
			size += len(v)
		default:
			out[k] = v
		}
	}
	return out, size
}
