package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/ebrgr/tunetrail/internal/cfg"
	relaypolicy "github.com/ebrgr/tunetrail/internal/relay/policy"
)

// RelayTarget checks that the credential and permission snapshot still belongs to the claim.
func (s *Sqlite) RelayTarget(ctx context.Context, batch relaypolicy.Batch) (string, string, relaypolicy.NetworkPolicy, error) {
	var endpoint, token string
	err := s.db.QueryRowContext(ctx, `SELECT url,token FROM relay_destinations
		WHERE profile_id=? AND url IS NOT NULL AND generation=? AND config_version=? AND work_version=? AND lease_owner=?`,
		batch.Profile, batch.Generation, batch.ConfigVersion, batch.Version, batch.Owner).Scan(&endpoint, &token)
	if err != nil {
		return "", "", relaypolicy.NetworkPolicy{}, err
	}
	diagnostic := relaypolicy.StoredTargetDiagnostic(endpoint, token)
	if _, _, err := canonicalRelay(endpoint); err != nil {
		diagnostic = relaypolicy.Describe(endpoint, "url_invalid", "")
	}
	if diagnostic.Code != "" {
		return "", "", relaypolicy.NetworkPolicy{}, errors.Join(relaypolicy.ErrConfigInvalid, &relaypolicy.ValidationError{Class: relaypolicy.ConfigInvalid, Diagnostic: diagnostic})
	}
	policy, err := s.RelayNetworkPolicyForProfile(ctx, batch.Profile)
	// Renewal rechecks config_version after these reads, fencing concurrent configuration changes.
	return endpoint, token, policy, err
}

// NowPlayingRelayTarget selects only an approved destination whose pause has elapsed.
func (s *Sqlite) NowPlayingRelayTarget(ctx context.Context, profile int32) (string, string, relaypolicy.NetworkPolicy, error) {
	var endpoint, token string
	err := s.db.QueryRowContext(ctx, `SELECT url,token FROM relay_destinations
  WHERE profile_id=? AND url<>'' AND token<>'' AND awaiting_approval=0
  AND (pause_class IS NULL OR paused_until<=unixepoch())`, profile).Scan(&endpoint, &token)
	if err != nil {
		return "", "", relaypolicy.NetworkPolicy{}, err
	}
	policy, err := s.RelayNetworkPolicyForProfile(ctx, profile)
	return endpoint, token, policy, err
}

// RelayNetworkPolicyForProfile snapshots the startup flags and scoped exceptions.
func (s *Sqlite) RelayNetworkPolicyForProfile(ctx context.Context, profile int32) (relaypolicy.NetworkPolicy, error) {
	httpAllowed, privateAllowed := cfg.RelayNetworkPolicy()
	permissions, err := s.RelayPermissions(ctx, profile)
	return relaypolicy.NetworkPolicy{Permissions: permissions, AllowHTTP: httpAllowed, AllowPrivate: privateAllowed}, err
}

// RelayProfiles lists all destination records, including paused and removed configurations.
func (s *Sqlite) RelayProfiles(ctx context.Context) ([]int32, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT profile_id FROM relay_destinations ORDER BY profile_id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var profiles []int32
	for rows.Next() {
		var id int32
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		profiles = append(profiles, id)
	}
	return profiles, rows.Err()
}

// FailRelaySource retires a retained item whose accepted receipt cannot produce a payload.
func (s *Sqlite) FailRelaySource(ctx context.Context, batch relaypolicy.Batch, item relaypolicy.Item, cause error) error {
	reason := "source_missing"
	if errors.Is(cause, relaypolicy.ErrSourceInvalid) {
		reason = "source_invalid"
	}
	return s.withIngestWriter(ctx, func(tx *sql.Conn) error {
		_, err := tx.ExecContext(ctx, `UPDATE outbox SET state='failed',result=json_object('reason',?),next_attempt_at=NULL,
			lease_owner=NULL,lease_until=NULL WHERE profile_id=? AND id=? AND work_version=? AND lease_owner=? AND relay_generation=?
			AND `+relayDue+` AND EXISTS(SELECT 1 FROM relay_destinations WHERE profile_id=? AND generation=? AND work_version=? AND lease_owner=?)`,
			reason, batch.Profile, item.ID, item.Version, batch.Owner, batch.Generation, batch.Profile, batch.Generation, batch.Version, batch.Owner)
		return err
	})
}

// RelayDeliveryStatus projects safe health data without loading credentials or payloads.
type RelayDeliveryStatus struct {
	ID, EventID, State                    string
	Attempts                              int64
	LastAttempt, NextAttempt, DeliveredAt sql.NullInt64
	Reason                                string
}

// Relay projections treat work fenced by a previous destination as failed.
const relayFenced = `o.relay_generation<>d.generation AND (o.state IN ('pending','retryable') OR json_extract(o.result,'$.reason')='queue_capacity')`
const relayProjectedState = `CASE WHEN ` + relayFenced + ` THEN 'failed' ELSE o.state END`
const relayProjectedReason = `CASE WHEN ` + relayFenced + ` THEN 'destination_changed'
	ELSE coalesce(json_extract(o.result,'$.reason'),json_extract(o.result,'$.class'),'') END`

// RelayDeliveries reads a stable page of delivery state for the requested profile.
// Only current-generation work can appear pending. Old open work is projected
// as destination_changed even before cleanup materializes the failure.
func (s *Sqlite) RelayDeliveries(ctx context.Context, profile int32, after string) ([]RelayDeliveryStatus, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT o.id,o.event_id,
		`+relayProjectedState+`,
		o.attempt_count,o.last_attempt_at,CASE WHEN o.state='sent' THEN o.closed_at END,
		CASE WHEN o.relay_generation=d.generation THEN o.next_attempt_at END,
		`+relayProjectedReason+`
		FROM outbox o JOIN relay_destinations d USING(profile_id)
		WHERE o.profile_id=? AND o.destination_id='relay:'||? AND o.format_version>0 AND o.id>?
		ORDER BY o.id LIMIT 100`, profile, profile, after)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []RelayDeliveryStatus
	for rows.Next() {
		var item RelayDeliveryStatus
		if err := rows.Scan(&item.ID, &item.EventID, &item.State, &item.Attempts, &item.LastAttempt, &item.DeliveredAt, &item.NextAttempt, &item.Reason); err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

// RelayQueueStatus reports current-generation capacity and the destination pause.
// A profile without a destination returns sql.ErrNoRows.
func (s *Sqlite) RelayQueueStatus(ctx context.Context, profile int32) (int, sql.NullTime, string, error) {
	var count int
	var seconds sql.NullInt64
	var class string
	err := s.db.QueryRowContext(ctx, `SELECT open_count,paused_until,coalesce(pause_class,'') FROM relay_destinations WHERE profile_id=?`, profile).
		Scan(&count, &seconds, &class)
	kind, _, _ := strings.Cut(class, ":")
	return count, sql.NullTime{Time: time.Unix(seconds.Int64, 0), Valid: seconds.Valid}, kind, err
}
