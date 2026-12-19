package sqlite

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ebrgr/tunetrail/internal/db"
	enrichtypes "github.com/ebrgr/tunetrail/internal/enrichment/types"
	"github.com/ebrgr/tunetrail/internal/ingest"
)

// reviewSearchEntity translates the UI's occurrence kind to the provider vocabulary.
func reviewSearchEntity(kind db.EnrichmentAbsenceKind) string {
	if kind == db.EnrichmentAbsenceTrack {
		return "recording"
	}
	return string(kind)
}

// metadataSearchControls lists only enabled, available sources that support free text for this entity.
func (s *Sqlite) metadataSearchControls(ctx context.Context, review *db.MetadataReview) error {
	sources, err := s.attendingSources(ctx)
	if err != nil {
		return err
	}
	s.enrichmentMu.RLock()
	registry := s.metadataSearchRegistry
	s.enrichmentMu.RUnlock()
	if registry != nil {
		for _, source := range sources {
			p, ok := registry.Provider(source.provider)
			if !ok {
				continue
			}
			searcher, ok := p.(enrichtypes.MetadataSearcher)
			if !ok || !searcher.SupportsMetadataSearch(reviewSearchEntity(review.Item.Kind)) {
				continue
			}
			name := absenceSourceNames[source.source]
			if name == "" {
				name = source.provider
			}
			review.SearchProviders = append(review.SearchProviders, db.MetadataSearchProvider{ID: source.provider, Name: name})
		}
	}
	review.SearchText = strings.TrimSpace(review.Artist + " " + review.Title)
	return nil
}

// SearchMetadataReview authorizes the item before network work and returns suggestions without writes.
func (s *Sqlite) SearchMetadataReview(ctx context.Context, profile int32, item db.EnrichmentAbsenceRef, provider, text string) (db.MetadataReview, error) {
	review, err := s.MetadataReview(ctx, profile, item)
	if err != nil {
		return review, err
	}
	text = strings.TrimSpace(text)
	if text == "" || len(text) > 500 || !utf8.ValidString(text) || strings.ContainsAny(text, "\x00\r\n\t") {
		return review, db.ErrInvalidInput
	}
	allowed := false
	for _, candidate := range review.SearchProviders {
		if candidate.ID == provider {
			allowed = true
		}
	}
	if !allowed {
		return review, db.ErrInvalidInput
	}
	s.enrichmentMu.RLock()
	registry := s.metadataSearchRegistry
	s.enrichmentMu.RUnlock()
	p, ok := registry.Provider(provider)
	if !ok {
		return review, db.ErrInvalidInput
	}
	searcher, ok := p.(enrichtypes.MetadataSearcher)
	if !ok {
		return review, db.ErrInvalidInput
	}
	snapshot := ingest.Snapshot{Title: review.Title, Artist: review.Artist}
	for _, group := range review.Groups {
		if group.Entity.Kind == db.EnrichmentAbsenceRelease {
			snapshot.Release = group.Name
		}
	}
	target := enrichtypes.MetadataTarget{Entity: reviewSearchEntity(item.Kind), Name: review.Title}
	// Match the existing chain's bounded snapshot-provider lookup window.
	lookupCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	result := searcher.SearchMetadata(lookupCtx, enrichtypes.Request{ProfileID: profile, Snapshot: snapshot, Chain: enrichtypes.ChainMetadata, BypassCache: true, MetadataTargets: []enrichtypes.MetadataTarget{target}}, text)
	review.SearchText, review.SearchProvider, review.SearchStatus = text, provider, string(result.Status)
	// Ambiguous or failed answers never replace the owner's current form values.
	if result.Status != enrichtypes.Found {
		return review, nil
	}
	candidates := []db.MetadataReviewField{}
	for _, declaration := range result.Declarations {
		if declaration.Entity != target.Entity {
			continue
		}
		field := db.MetadataReviewField{Entity: item, EntityName: review.Title, Kind: declaration.Field, Value: declaration.Value, Source: declaration.Source}
		if _, err := manualValues(field); err != nil {
			continue
		}
		if field.Kind == "genre" || field.Kind == "tag" {
			merged := false
			for i := range candidates {
				if candidates[i].Kind == field.Kind {
					candidates[i].Value += ", " + field.Value
					merged = true
					break
				}
			}
			if merged {
				continue
			}
		}
		candidates = append(candidates, field)
	}
	suggestions := db.MetadataReview{Fields: candidates}
	consolidateMetadataReview(&suggestions, nil)
	// Keep saved provenance in Summary and expose fresh suggestions in their own bounded panel.
	review.SearchResults = suggestions.Fields
	for i := range review.Fields {
		field := &review.Fields[i]
		// Keep original fingerprints so Save records the reviewed suggestion as an explicit edit.
		for _, candidate := range suggestions.Fields {
			if field.Kind == candidate.Kind {
				field.Value = candidate.Value
				field.Source = candidate.Source
			}
		}
	}
	for i := range review.Groups {
		for j := range review.Groups[i].Fields {
			for _, field := range review.Fields {
				if review.Groups[i].Fields[j].Kind == field.Kind {
					review.Groups[i].Fields[j] = field
				}
			}
		}
	}
	if len(suggestions.Fields) == 0 {
		review.SearchStatus = string(enrichtypes.Absent)
	}
	return review, nil
}
