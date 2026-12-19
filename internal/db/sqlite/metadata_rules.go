package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/ingest"
)

// Storage of the literal metadata rules (ISSUE-193). Since ISSUE-270 they are server-wide: one ordered list
// that applies to the player listens of every profile.

type ruleQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

const metadataRuleColumns = `id,revision,field,operation,pattern,replacement,client,active`

// metadataRules reads the server rules in the order they run (ISSUE-270: no longer scoped by profile).
func metadataRules(ctx context.Context, q ruleQueryer, filter string, args ...any) ([]ingest.Rule, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+metadataRuleColumns+` FROM server_metadata_rules WHERE 1=1`+filter+`
		ORDER BY position,id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var rules []ingest.Rule
	for rows.Next() {
		var r ingest.Rule
		if err := rows.Scan(&r.ID, &r.Revision, &r.Field, &r.Operation, &r.Pattern, &r.Replacement, &r.Client, &r.Active); err != nil {
			return nil, err
		}
		rules = append(rules, r)
	}
	return rules, rows.Err()
}

// MetadataRules returns the server rules in the order they run.
func (s *Sqlite) MetadataRules(ctx context.Context) ([]ingest.Rule, error) {
	return metadataRules(ctx, s.db, "")
}

// SaveMetadataRule validates and stores a definition. An edit is bound to the revision the owner saw and
// returns the rule to inactive, so the new definition is previewed before it applies. The limit counts the
// whole server since ISSUE-270.
func (s *Sqlite) SaveMetadataRule(ctx context.Context, rule ingest.Rule) (ingest.Rule, error) {
	if rule.ID < 0 || !rule.Valid() {
		return ingest.Rule{}, db.ErrInvalidInput
	}
	err := s.withIngestWriter(ctx, func(tx *sql.Conn) error {
		if rule.ID == 0 {
			var count int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM server_metadata_rules`).Scan(&count); err != nil {
				return err
			}
			if count >= ingest.MaxRules {
				return db.ErrRuleLimit
			}
			rule.Revision, rule.Active = 1, false
			return tx.QueryRowContext(ctx, `INSERT INTO server_metadata_rules(position,field,operation,pattern,replacement,client)
				SELECT coalesce(max(position),0)+1,?,?,?,?,? FROM server_metadata_rules RETURNING id`,
				rule.Field, rule.Operation, rule.Pattern, rule.Replacement, rule.Client).Scan(&rule.ID)
		}
		stored, err := metadataRules(ctx, tx, " AND id=?", rule.ID)
		if err != nil {
			return err
		}
		if len(stored) == 0 {
			return db.ErrNotFound
		}
		current := stored[0]
		if current.Revision != rule.Revision {
			return db.ErrConflict
		}
		unchanged := current
		unchanged.Field, unchanged.Operation, unchanged.Pattern = rule.Field, rule.Operation, rule.Pattern
		unchanged.Replacement, unchanged.Client = rule.Replacement, rule.Client
		if unchanged == current {
			rule = current
			return nil
		}
		rule.Revision, rule.Active = current.Revision+1, false
		_, err = tx.ExecContext(ctx, `UPDATE server_metadata_rules SET field=?,operation=?,pattern=?,replacement=?,client=?,active=0,revision=?
			WHERE id=?`, rule.Field, rule.Operation, rule.Pattern, rule.Replacement, rule.Client, rule.Revision, rule.ID)
		return err
	})
	if err != nil {
		return ingest.Rule{}, err
	}
	return rule, nil
}

// SetMetadataRuleActive refuses a revision other than the one the owner reviewed.
func (s *Sqlite) SetMetadataRuleActive(ctx context.Context, id, revision int64, active bool) error {
	return s.withIngestWriter(ctx, func(tx *sql.Conn) error {
		result, err := tx.ExecContext(ctx, `UPDATE server_metadata_rules SET active=? WHERE id=? AND revision=?`,
			active, id, revision)
		if err != nil {
			return err
		}
		if changed, err := result.RowsAffected(); err != nil || changed == 1 {
			return err
		}
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM server_metadata_rules WHERE id=?)`, id).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return db.ErrConflict
		}
		return db.ErrNotFound
	})
}

// MoveMetadataRule rewrites the positions of the server list with the rule one step earlier or later.
// Moving past either end changes nothing.
func (s *Sqlite) MoveMetadataRule(ctx context.Context, id int64, up bool) error {
	return s.withIngestWriter(ctx, func(tx *sql.Conn) error {
		rules, err := metadataRules(ctx, tx, "")
		if err != nil {
			return err
		}
		at := -1
		for i, rule := range rules {
			if rule.ID == id {
				at = i
			}
		}
		if at < 0 {
			return db.ErrNotFound
		}
		other := at + 1
		if up {
			other = at - 1
		}
		if other < 0 || other >= len(rules) {
			return nil
		}
		rules[at], rules[other] = rules[other], rules[at]
		for i, rule := range rules {
			if _, err := tx.ExecContext(ctx, `UPDATE server_metadata_rules SET position=? WHERE id=?`, i+1, rule.ID); err != nil {
				return err
			}
		}
		return nil
	})
}

// DeleteMetadataRule removes a rule. Results already recorded on receipts stay.
func (s *Sqlite) DeleteMetadataRule(ctx context.Context, id int64) error {
	result, err := s.db.ExecContext(ctx, `DELETE FROM server_metadata_rules WHERE id=?`, id)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err == nil && changed == 0 {
		return db.ErrNotFound
	}
	return err
}

// MetadataRuleClients reads the player origins from the source summary of the health page; file imports have
// their own source instance. That summary shortens names to 120 characters, so a shortened one is left
// out: a scope compares the whole name. Since ISSUE-270 the list joins the API sources of every profile,
// each matched exactly as its own source instance.
func (s *Sqlite) MetadataRuleClients(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT client FROM ingest_source_summary
		WHERE source_instance_id=?||profile_id AND client<>'' AND length(client)<120 ORDER BY client LIMIT 100`,
		receiptSourcePrefix(ingest.ShadowSourceListenBrainz))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var clients []string
	for rows.Next() {
		var client string
		if err := rows.Scan(&client); err != nil {
			return nil, err
		}
		clients = append(clients, client)
	}
	return clients, rows.Err()
}

// fromPlayer selects the receipts rules apply to: listens a player sends through the API. File imports
// keep what the file says, and manual listens have no receipt.
func fromPlayer(source, fileFormat string) bool {
	return source == ingest.ShadowSourceListenBrainz && fileFormat == ""
}

// recordNormalization stores the result of the active rules with the new receipt. A receipt that no rule
// changes stores nothing, and later attempts read this row instead of the rules.
func recordNormalization(ctx context.Context, tx *sql.Conn, receipt string, snapshot ingest.Snapshot, rules []ingest.Rule) error {
	result := ingest.Normalize(snapshot, rules).Result
	if result == nil {
		return nil
	}
	data, err := json.Marshal(result)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO ingest_normalizations(receipt_id,result) VALUES(?,?)`, receipt, string(data))
	if err != nil {
		return fmt.Errorf("record normalization: %w", err)
	}
	return nil
}

// recordedNormalization reads the result recorded for a receipt, or nil when none was or when the catalog
// kept the received text.
func recordedNormalization(ctx context.Context, q enrichmentReader, receipt string) (*ingest.Normalization, error) {
	var data string
	err := q.QueryRowContext(ctx, `SELECT result FROM ingest_normalizations WHERE receipt_id=? AND received_used=0`, receipt).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var result ingest.Normalization
	if err := json.Unmarshal([]byte(data), &result); err != nil {
		return nil, fmt.Errorf("read normalization: %w", err)
	}
	return &result, nil
}
