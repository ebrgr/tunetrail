package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/models"
)

// exportPageQuery seeks one profile's events in event_id order. The insertion boundary is the row key of
// listens (export_sequence), so it filters without a join; TestExportPagePlan guards the seek (ISSUE-206).
// Internal enrichment checkpoints are not evidence of how a listen was ingested.
const exportPageQuery = `
	SELECT l.event_id, COALESCE(a.source_event_id,l.event_id),
	       COALESCE(a.namespace,n.namespace), n.namespace, COALESCE(a.origin,l.origin),
	       COALESCE(a.provenance, (
	           SELECT json_group_array(json_object('receipt_id',e.receipt_id,'source',e.source_type,
	               'received_at',e.received_at,'original_time',e.original_time,
		               'time_precision',e.time_precision,'rule_version',e.rule_version,
	               'external_namespace',e.external_namespace,'external_event_id',e.external_event_id,
	               'resolution_version',e.resolution_version,'decision',e.duplicate_decision,
	               'reason_codes',json(e.reason_codes)))
	           FROM ingest_events e WHERE (e.profile_id,e.event_id)=(l.profile_id,l.event_id)
 AND e.source_type<>'enrichment-history'
	       )),
	       l.listened_at, l.client, o.id, o.recording_id, o.presented_title, o.legacy_track_id,
	       COALESCE(o.track_mbid,''), COALESCE(o.disc_number,0), COALESCE(o.track_number,0),
	       rec.musicbrainz_id, rec.mbid_source, COALESCE(t.duration,0), l.duration_played,
	       COALESCE(o.release_id,0), r.musicbrainz_id, r.image_source, COALESCE(r.various_artists,0)
	FROM listens l
	JOIN occurrences o ON l.track_id=o.id
	JOIN recordings rec ON rec.id=o.recording_id
	JOIN archive_identity n ON n.singleton=1
	LEFT JOIN tracks t ON t.id=o.legacy_track_id
	LEFT JOIN releases r ON r.id=o.release_id
	LEFT JOIN archive_events a ON (a.profile_id,a.event_id)=(l.profile_id,l.event_id)
	WHERE l.profile_id=? AND l.event_id>? AND l.export_sequence<=?
	ORDER BY l.event_id
	LIMIT ?`

// GetExportPage seeks inside one profile's event index, including standalone occurrences.
func (s *Sqlite) GetExportPage(ctx context.Context, opts db.GetExportPageOpts) ([]*db.ExportItem, error) {
	if opts.ProfileID <= 0 || opts.Limit <= 0 {
		return nil, db.ErrInvalidInput
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// Freeze membership against inserts in the same read snapshot as the first page.
	// The ceiling is the exporting profile's own maximum: a global aggregate would let
	// other profiles' listens inflate the boundary this profile exports against (ISSUE-274).
	ceiling := opts.ThroughSequence
	if ceiling == 0 {
		if err := tx.QueryRowContext(ctx, `SELECT coalesce(max(export_sequence),0) FROM listens WHERE profile_id=?`, opts.ProfileID).Scan(&ceiling); err != nil {
			return nil, fmt.Errorf("GetExportPage: read ceiling: %w", err)
		}
	}
	rows, err := tx.QueryContext(ctx, exportPageQuery, opts.ProfileID, opts.AfterEventID, ceiling, opts.Limit)
	if err != nil {
		return nil, fmt.Errorf("GetExportPage: %w", err)
	}
	type presentation struct {
		legacy sql.NullInt32
		title  sql.NullString
	}
	var items []*db.ExportItem
	var presentations []presentation
	for rows.Next() {
		item := db.ExportItem{ThroughSequence: ceiling}
		var p presentation
		var listenedAt int64
		var client, provenance string
		var trackMBID, releaseMBID, releaseImageSrc sql.NullString
		// Preserve NULL separately from an explicit zero in the export.
		if err := rows.Scan(&item.Cursor, &item.EventID, &item.EventNamespace, &item.CatalogNamespace, &item.Origin, &provenance,
			&listenedAt, &client, &item.TrackID, &item.RecordingID, &p.title, &p.legacy,
			&item.TrackReference, &item.DiscNumber, &item.TrackNumber,
			&trackMBID, &item.MBIDSource, &item.TrackDuration, &item.DurationPlayed,
			&item.ReleaseID, &releaseMBID, &releaseImageSrc, &item.VariousArtists); err != nil {
			rows.Close()
			return nil, fmt.Errorf("GetExportPage: scan: %w", err)
		}
		item.ListenedAt = time.Unix(listenedAt, 0).UTC()
		item.Client = &client
		item.Provenance = []byte(provenance)
		item.TrackMbid = parseNullableUUID(trackMBID)
		item.ReleaseMbid = parseNullableUUID(releaseMBID)
		item.ReleaseImageSource = releaseImageSrc.String
		items = append(items, &item)
		presentations = append(presentations, p)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	// A page commonly contains repeated plays of the same occurrence and release.
	occurrences := make(map[int32]*db.ExportItem)
	releases := make(map[int32]*db.ExportItem)
	for i, item := range items {
		p := presentations[i]
		if existing := occurrences[item.TrackID]; existing != nil {
			item.TrackAliases = existing.TrackAliases
			item.ReleaseAliases = existing.ReleaseAliases
			item.ReleaseArtists = existing.ReleaseArtists
			item.Artists = existing.Artists
			continue
		}
		occurrences[item.TrackID] = item
		if p.legacy.Valid {
			item.TrackAliases, err = queryEntityAliases(ctx, tx, "track_aliases", "track_id", p.legacy.Int32)
			if err != nil {
				return nil, err
			}
			item.Artists, err = exportArtists(ctx, tx, "artist_tracks", "track_id", p.legacy.Int32)
			if err != nil {
				return nil, err
			}
		}
		if p.title.Valid {
			for j := range item.TrackAliases {
				item.TrackAliases[j].Primary = false
			}
			item.TrackAliases = append([]models.Alias{{Alias: p.title.String, Primary: true}}, item.TrackAliases...)
		}
		if item.ReleaseID != 0 {
			if existing := releases[item.ReleaseID]; existing != nil {
				item.ReleaseAliases = existing.ReleaseAliases
				item.ReleaseArtists = existing.ReleaseArtists
			} else {
				item.ReleaseAliases, err = queryEntityAliases(ctx, tx, "release_aliases", "release_id", item.ReleaseID)
				if err != nil {
					return nil, err
				}
				item.ReleaseArtists, err = exportArtists(ctx, tx, "artist_releases", "release_id", item.ReleaseID)
				if err != nil {
					return nil, err
				}
				releases[item.ReleaseID] = item
			}
		}
		if !p.legacy.Valid {
			credits, err := tx.QueryContext(ctx, `SELECT c.name,coalesce(c.artist_id,0),a.musicbrainz_id FROM occurrence_credits c LEFT JOIN artists a ON a.id=c.artist_id WHERE c.occurrence_id=? ORDER BY c.position`, item.TrackID)
			if err != nil {
				return nil, err
			}
			for credits.Next() {
				var name string
				var artistID int32
				var mbid sql.NullString
				if err := credits.Scan(&name, &artistID, &mbid); err != nil {
					credits.Close()
					return nil, err
				}
				item.Artists = append(item.Artists, models.ArtistWithFullAliases{ID: artistID, MbzID: parseNullableUUID(mbid), Name: name, IsPrimary: len(item.Artists) == 0, Aliases: []models.Alias{{Alias: name, Primary: true}}})
			}
			if err := credits.Err(); err != nil {
				credits.Close()
				return nil, err
			}
			credits.Close()
		}
	}
	if err := applyExportMetadata(ctx, tx, opts.ProfileID, items); err != nil {
		return nil, err
	}
	if err := applyExportDeclarations(ctx, tx, opts.ProfileID, items); err != nil {
		return nil, err
	}
	return items, tx.Commit()
}
