package webui

import (
	"context"
	"fmt"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
)

// HomeRadar exposes personal measures and one aggregate, never individual peer vectors or identities.
type HomeRadar struct{ Personal, Reference *ListeningFingerprint }

// readHomeRadar averages available measures per profile, including private and empty-credit profiles.
// Reads are sequential and scoped; any failure makes the entire reference unavailable.
func (h *Pages) readHomeRadar(ctx context.Context, id int32, a db.ListeningFingerprint, tf db.Timeframe, now time.Time) (HomeRadar, error) {
	r := HomeRadar{Personal: deriveListeningFingerprint(a, tf, now, true)}
	if r.Personal != nil {
		r.Personal.Compare = true
	}
	profiles, err := h.store.ListListeningProfiles(ctx)
	if err != nil {
		return r, fmt.Errorf("home radar profiles: %w", err)
	}
	var sums [5]float32
	var counts [5]int
	for _, profile := range profiles {
		if err := ctx.Err(); err != nil {
			return r, fmt.Errorf("home radar canceled: %w", err)
		}
		f := r.Personal
		if profile.ID != id {
			aggregate, err := h.store.GetListeningFingerprint(db.WithProfile(ctx, profile.ID), tf, true)
			if err != nil {
				return r, fmt.Errorf("home radar contributor: %w", err)
			}
			f = deriveListeningFingerprint(aggregate, tf, now, true)
		}
		if f == nil {
			continue
		}
		for i, m := range f.Measures {
			if m.Available {
				sums[i] += m.Value
				counts[i]++
			}
		}
	}
	reference := &ListeningFingerprint{Complete: true}
	for i, key := range []string{"consistency", "discovery", "repetition", "variation", "concentration"} {
		m := FingerprintMeasure{Key: key, Available: counts[i] > 0}
		if m.Available {
			m.Value = sums[i] / float32(counts[i])
		}
		reference.Complete = reference.Complete && m.Available
		reference.Measures = append(reference.Measures, m)
	}
	r.Reference = positionFingerprint(reference)
	if r.Personal != nil {
		r.Personal.Reference = r.Reference
	}
	return r, nil
}
