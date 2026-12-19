package admin

import (
	"context"
	"fmt"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/memkv"
	"github.com/ebrgr/tunetrail/internal/models"
)

// CatalogMutationStore supplies a review and an atomic revalidated mutation.
type CatalogMutationStore interface {
	PreviewCatalogMutation(context.Context, db.CatalogPlan) (db.CatalogPlan, error)
	ApplyCatalogMutation(context.Context, db.CatalogPlan) error
	ListListeningProfiles(context.Context) ([]models.ListeningProfile, error)
}

// PreviewCatalogMutation requires an administrator and computes global impact.
func PreviewCatalogMutation(ctx context.Context, s CatalogMutationStore, user *models.User, plan db.CatalogPlan) (db.CatalogPlan, error) {
	if err := AuthorizeService(ctx, s, user, ManageCatalog, nil); err != nil {
		return plan, err
	}
	return s.PreviewCatalogMutation(ctx, plan)
}

// ApplyCatalogMutation changes the catalog only after transactional revalidation.
func ApplyCatalogMutation(ctx context.Context, s CatalogMutationStore, user *models.User, plan db.CatalogPlan) error {
	if err := AuthorizeService(ctx, s, user, ManageCatalog, nil); err != nil {
		return err
	}
	profiles, err := s.ListListeningProfiles(ctx)
	if err != nil {
		return err
	}
	affected := map[int32]bool{}
	for _, id := range plan.AffectedTrackIDs {
		affected[id] = true
	}
	if plan.Kind == "track" && plan.Action == "merge" {
		affected[plan.To] = true
	}
	// Snapshot cache entries before commit; a later update must not be deleted.
	versions := map[int32]uint64{}
	for _, p := range profiles {
		key := fmt.Sprintf("now-playing:%d", p.ID)
		if v, version, ok := memkv.Store.GetVersioned(key); ok {
			if entry, ok := v.(listening.NowPlayingEntry); ok && affected[entry.TrackID] {
				versions[p.ID] = version
			}
		}
	}
	if err = s.ApplyCatalogMutation(ctx, plan); err != nil {
		return err
	}
	// Live streams learn about a removed entry (ISSUE-084).
	for id, version := range versions {
		if memkv.Store.DeleteVersion(fmt.Sprintf("now-playing:%d", id), version) {
			listening.Notify(id)
		}
	}
	// Orphan image cleanup is deferred to the global collector; committed changes are never reported as rolled back.
	return nil
}
