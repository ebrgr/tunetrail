package sqlite

import (
	"cmp"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/ingest"
)

const (
	// previewReceipts bounds the recent receipts a preview reads, previewItems those it explains.
	previewReceipts = 200
	previewItems    = 20
)

type previewReceipt struct {
	id, event, snapshot string
	listened            sql.NullInt64
	// profile and received place a receipt of any profile in the server-wide preview (ISSUE-270).
	profile  int32
	received int64
}

// PreviewMetadataRules simulates the active rules, plus the one given, on the recent player receipts of
// every profile. It compares each receipt with the current catalog and history of its own profile, asks no
// external service and writes nothing: its transaction is always rolled back (ISSUE-193, ISSUE-270).
func (s *Sqlite) PreviewMetadataRules(ctx context.Context, include int64) (db.RulePreview, error) {
	var preview db.RulePreview
	err := s.withIngestReader(ctx, func(conn *sql.Conn) error {
		var err error
		preview, err = previewMetadataRules(ctx, conn, include)
		return err
	})
	return preview, err
}

// withIngestReader reads one consistent state in a deferred transaction, which takes no writer lock and is
// always rolled back. The rule preview and the playing-now identification share it (#152).
func (s *Sqlite) withIngestReader(ctx context.Context, read func(*sql.Conn) error) error {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN"); err != nil {
		return err
	}
	defer func() {
		if _, err := conn.ExecContext(context.WithoutCancel(ctx), "ROLLBACK"); err != nil && !isAlreadyRolledBack(err) {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
	}()
	return read(conn)
}

// previewMetadataRules is PreviewMetadataRules on the connection of its transaction.
func previewMetadataRules(ctx context.Context, conn *sql.Conn, include int64) (db.RulePreview, error) {
	var preview db.RulePreview
	rules, err := metadataRules(ctx, conn, " AND (active=1 OR id=?)", include)
	if err != nil {
		return preview, err
	}
	if include != 0 && !slices.ContainsFunc(rules, func(r ingest.Rule) bool { return r.ID == include }) {
		return preview, db.ErrNotFound
	}
	if len(rules) == 0 {
		return preview, nil
	}
	// The duplicate check depends on the review setting of each receipt's profile.
	reviews := make(map[int32]bool)
	receipts, err := recentPlayerReceipts(ctx, conn)
	if err != nil {
		return preview, err
	}
	for _, receipt := range receipts {
		var snapshot ingest.Snapshot
		// A damaged snapshot is left to the resolver, which rejects it.
		if json.Unmarshal([]byte(receipt.snapshot), &snapshot) != nil {
			continue
		}
		preview.Examined++
		if strings.TrimSpace(snapshot.Release) == "" {
			snapshot.Release = ""
		}
		outcome := ingest.Normalize(snapshot, rules)
		if len(outcome.Steps) == 0 {
			continue
		}
		preview.Changed++
		if len(preview.Items) == previewItems {
			continue
		}
		profile := receipt.profile
		review, known := reviews[profile]
		if !known {
			if review, err = ingestReviewEnabled(ctx, conn, profile); err != nil {
				return preview, err
			}
			reviews[profile] = review
		}
		corrected := snapshot
		claimed := claimedReceipt{id: receipt.id, profile: profile, source: ingest.ShadowSourceListenBrainz, unix: receipt.listened.Int64}
		if outcome.Result != nil {
			corrected = outcome.Result.Apply(snapshot)
			received := snapshot
			claimed.received = &received
		}
		claimed.snapshot = corrected
		item := db.RulePreviewItem{
			Receipt: receipt.id, Client: snapshot.Client,
			Before: previewText(snapshot), After: previewText(corrected),
			Steps: outcome.Steps, ArtistConflict: outcome.ArtistConflict, TooLarge: outcome.TooLarge,
		}
		proof := occurrenceProof{profile: profile, aliasSource: "Canonical"}
		without, err := identifyOccurrence(ctx, conn, snapshot, proof)
		if err != nil {
			return preview, err
		}
		with, receivedUsed, err := identifyReceipt(ctx, conn, claimed, proof)
		if err != nil {
			return preview, err
		}
		item.ReceivedUsed = receivedUsed
		if item.Without, err = previewEffect(ctx, conn, claimed, receipt.event, without, review); err != nil {
			return preview, err
		}
		if item.WithRule, err = previewEffect(ctx, conn, claimed, receipt.event, with, review); err != nil {
			return preview, err
		}
		preview.Items = append(preview.Items, item)
	}
	return preview, nil
}

// recentPlayerReceipts reads the newest receipts that rules would have applied to, across every profile
// (ISSUE-270). Each profile is read through its own received-time index and the lists are merged, so the
// preview never scans the whole receipt table.
func recentPlayerReceipts(ctx context.Context, conn *sql.Conn) ([]previewReceipt, error) {
	profiles, err := conn.QueryContext(ctx, `SELECT id FROM listening_profiles ORDER BY id`)
	if err != nil {
		return nil, err
	}
	var ids []int32
	for profiles.Next() {
		var id int32
		if err := profiles.Scan(&id); err != nil {
			profiles.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := errors.Join(profiles.Err(), profiles.Close()); err != nil {
		return nil, err
	}
	var result []previewReceipt
	for _, profile := range ids {
		rows, err := conn.QueryContext(ctx, `SELECT receipt_id,coalesce(event_id,''),original_snapshot,
			CASE WHEN typeof(listened_at)='integer' THEN listened_at END,received_at
			FROM ingest_events WHERE profile_id=? AND source_type=? AND file_format IS NULL AND state<>'invalid'
			ORDER BY received_at DESC,receipt_id DESC LIMIT ?`, profile, ingest.ShadowSourceListenBrainz, previewReceipts)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			r := previewReceipt{profile: profile}
			if err := rows.Scan(&r.id, &r.event, &r.snapshot, &r.listened, &r.received); err != nil {
				rows.Close()
				return nil, err
			}
			result = append(result, r)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return nil, err
		}
	}
	slices.SortStableFunc(result, func(a, b previewReceipt) int {
		if a.received != b.received {
			return cmp.Compare(b.received, a.received)
		}
		return strings.Compare(b.id, a.id)
	})
	if len(result) > previewReceipts {
		result = result[:previewReceipts]
	}
	return result, nil
}

// previewText copies the fields a rule can change.
func previewText(s ingest.Snapshot) db.RulePreviewText {
	return db.RulePreviewText{Title: s.Title, Artist: s.Artist, Release: s.Release, ArtistNames: s.ArtistNames}
}

// previewEffect describes the association and repeats the duplicate check of the resolver, leaving out
// the listen that the previewed receipt itself created.
func previewEffect(ctx context.Context, conn *sql.Conn, r claimedReceipt, own string, identity occurrenceIdentity, review bool) (db.RulePreviewEffect, error) {
	if identity.reason != "" {
		return db.RulePreviewEffect{Catalog: db.PreviewPending, Reason: identity.reason}, nil
	}
	effect := db.RulePreviewEffect{Catalog: db.PreviewNew, Duplicate: db.PreviewDistinct}
	if identity.match.id == 0 {
		return effect, nil
	}
	effect.Catalog, effect.Track = db.PreviewExisting, identity.match.id
	err := conn.QueryRowContext(ctx, `SELECT coalesce(o.presented_title,t.title,''),
		coalesce((SELECT title FROM releases_with_title WHERE id=o.release_id),'')
		FROM occurrences o LEFT JOIN tracks_with_title t ON t.id=o.legacy_track_id WHERE o.id=?`, identity.match.id).
		Scan(&effect.Title, &effect.Release)
	if err != nil {
		return effect, err
	}
	rows, err := conn.QueryContext(ctx, `SELECT name FROM `+occurrenceArtistNamesFor("?"), identity.match.id, identity.match.id) //nolint:gosec // the subquery is built from constants
	if err != nil {
		return effect, err
	}
	defer rows.Close()
	var artists []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return effect, err
		}
		artists = append(artists, name)
	}
	if err := rows.Err(); err != nil {
		return effect, err
	}
	effect.Artist = strings.Join(artists, ", ")
	candidates, exact, err := occurrenceListenCandidates(ctx, conn, r, identity.match.id, own)
	if err != nil {
		return effect, err
	}
	effect.Candidates = len(candidates)
	switch {
	case len(candidates) == 0:
	case review:
		effect.Duplicate = db.PreviewReview
	case exact != "":
		effect.Duplicate = db.PreviewDuplicate
	}
	return effect, nil
}
