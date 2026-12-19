package webui

import (
	"context"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/milestones"
)

// loadMilestones keeps current criteria separate from permanent profile-owned earned awards.
func (h *Pages) loadMilestones(ctx context.Context, p *LivePage, zone *time.Location, now time.Time) error {
	snapshot := milestones.Evaluate(p.Stats)
	p.Milestones = &snapshot
	store, ok := h.store.(db.AwardsStore)
	if !ok {
		return nil
	}
	awards, err := store.ProfileAwards(ctx, zone, now, p.Stats.ListenCount, milestones.Rules())
	if err != nil {
		return err
	}
	p.Awards = milestones.Awards(awards, zone)
	return nil
}
