package admin

import (
	"context"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/models"
)

// Metadata rules are server configuration since ISSUE-270: one list that applies to every profile, which
// only administrators read or change. ISSUE-193 kept a list per profile, managed by its owner.

// MetadataRuleStore is the storage the rule services need.
type MetadataRuleStore interface {
	db.MetadataRuleStore
}

// authorizeRules requires a live session of an administrator, the same capability as the rest of the
// server configuration. A user object without a session, such as an ingestion identity, is refused.
func authorizeRules(ctx context.Context, store MetadataRuleStore, actor *models.User) error {
	return AuthorizeService(ctx, store, actor, ManageServer, nil)
}

// MetadataRules lists the rules in the order they run, with the origins to suggest.
func MetadataRules(ctx context.Context, store MetadataRuleStore, actor *models.User) ([]ingest.Rule, []string, error) {
	if err := authorizeRules(ctx, store, actor); err != nil {
		return nil, nil, err
	}
	rules, err := store.MetadataRules(ctx)
	if err != nil {
		return nil, nil, err
	}
	clients, err := store.MetadataRuleClients(ctx)
	return rules, clients, err
}

// SaveMetadataRule creates or edits a rule, which stays inactive.
func SaveMetadataRule(ctx context.Context, store MetadataRuleStore, actor *models.User, rule ingest.Rule) (ingest.Rule, error) {
	if err := authorizeRules(ctx, store, actor); err != nil {
		return ingest.Rule{}, err
	}
	return store.SaveMetadataRule(ctx, rule)
}

// SetMetadataRuleActive turns the reviewed revision on or off.
func SetMetadataRuleActive(ctx context.Context, store MetadataRuleStore, actor *models.User, id, revision int64, active bool) error {
	if err := authorizeRules(ctx, store, actor); err != nil {
		return err
	}
	return store.SetMetadataRuleActive(ctx, id, revision, active)
}

// MoveMetadataRule changes the order in which the rules run.
func MoveMetadataRule(ctx context.Context, store MetadataRuleStore, actor *models.User, id int64, up bool) error {
	if err := authorizeRules(ctx, store, actor); err != nil {
		return err
	}
	return store.MoveMetadataRule(ctx, id, up)
}

// DeleteMetadataRule removes a rule.
func DeleteMetadataRule(ctx context.Context, store MetadataRuleStore, actor *models.User, id int64) error {
	if err := authorizeRules(ctx, store, actor); err != nil {
		return err
	}
	return store.DeleteMetadataRule(ctx, id)
}

// PreviewMetadataRules simulates the active rules plus the given one without storing anything.
func PreviewMetadataRules(ctx context.Context, store MetadataRuleStore, actor *models.User, include int64) (db.RulePreview, error) {
	if err := authorizeRules(ctx, store, actor); err != nil {
		return db.RulePreview{}, err
	}
	return store.PreviewMetadataRules(ctx, include)
}
