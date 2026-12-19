package db

import (
	"context"

	"github.com/ebrgr/tunetrail/internal/ingest"
)

// MetadataRuleStore keeps the literal metadata rules (ISSUE-193). Since ISSUE-270 they are server-wide:
// one ordered list, managed by administrators, that applies to every profile.
type MetadataRuleStore interface {
	// MetadataRules returns the rules in the order they run.
	MetadataRules(context.Context) ([]ingest.Rule, error)
	// SaveMetadataRule creates a rule when ID is zero, at the end of the order. Otherwise it replaces the
	// definition of the given revision. Both leave the rule inactive unless nothing changed.
	SaveMetadataRule(context.Context, ingest.Rule) (ingest.Rule, error)
	// SetMetadataRuleActive turns one reviewed revision on or off.
	SetMetadataRuleActive(ctx context.Context, id, revision int64, active bool) error
	// MoveMetadataRule swaps a rule with its neighbour; up moves it earlier.
	MoveMetadataRule(ctx context.Context, id int64, up bool) error
	DeleteMetadataRule(ctx context.Context, id int64) error
	// MetadataRuleClients lists the origins recently seen in any profile.
	MetadataRuleClients(context.Context) ([]string, error)
	// PreviewMetadataRules runs the active rules, plus the given one, over recent player receipts of every
	// profile without storing anything. Zero previews the active rules alone.
	PreviewMetadataRules(ctx context.Context, include int64) (RulePreview, error)
}

// RulePreview is the simulated effect of the rules on recent player receipts.
type RulePreview struct {
	// Examined counts the receipts read and Changed those whose text or steps are listed in Items.
	Examined, Changed int
	Items             []RulePreviewItem
}

// RulePreviewItem compares one receipt as received with the same receipt under the rules.
type RulePreviewItem struct {
	Receipt string
	Client  string
	Before  RulePreviewText
	After   RulePreviewText
	// Steps lists the matching rules in the order they ran.
	Steps                    []ingest.RuleStep
	ArtistConflict, TooLarge bool
	// ReceivedUsed reports that the catalog would keep the received text to preserve an identification.
	ReceivedUsed      bool
	Without, WithRule RulePreviewEffect
}

// RulePreviewText holds the fields a rule can change.
type RulePreviewText struct {
	Title, Artist, Release string
	ArtistNames            []string
}

// The catalog outcomes of a previewed receipt.
const (
	PreviewExisting = "existing"
	PreviewNew      = "new"
	PreviewPending  = "pending"
)

// The duplicate outcomes of a previewed receipt, as if it arrived again next to the current history.
const (
	PreviewDistinct  = "distinct"
	PreviewDuplicate = "duplicate"
	PreviewReview    = "review"
)

// RulePreviewEffect is the catalog association and the duplicate check of one version of a receipt.
type RulePreviewEffect struct {
	Catalog string
	// The existing catalog entry, when Catalog is PreviewExisting.
	Track                  int64
	Title, Artist, Release string
	// Reason is the code that leaves the receipt pending identification.
	Reason     string
	Duplicate  string
	Candidates int
}
