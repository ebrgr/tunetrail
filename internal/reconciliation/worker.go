package reconciliation

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/logger"
)

type workMarker struct{ ID string }

// removeWork tolerates a replay after the completed checkpoint was already persisted.
func removeWork(dir string) error {
	err := os.Remove(filepath.Join(dir, "work.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// chosenKeys also recovers pre-worker manifests whose original intent was to import every eligible row.
func chosenKeys(j Job) map[string]bool {
	keys := map[string]bool{}
	for _, key := range j.Chosen {
		keys[key] = true
	}
	if len(j.Chosen) == 0 {
		for _, e := range j.Entries {
			if e.Receipt != "" || e.Status == "new" || e.Status == "received" {
				keys[e.Key] = true
			}
		}
	}
	return keys
}

// updateOutcome counts final local decisions, never metadata enrichment work.
func updateOutcome(j *Job) {
	chosen := chosenKeys(*j)
	j.Imported, j.Finished = 0, 0
	for _, e := range j.Entries {
		if !chosen[e.Key] {
			continue
		}
		switch e.Status {
		case "accepted":
			j.Imported++
			j.Finished++
		case "duplicate", "existing", "ambiguous", "invalid", "pending_identity", "pending_duplicate", "parked":
			j.Finished++
		}
	}
}

// Advance admits at most 200 rows and releases the profile lock between durable checkpoints.
// It never needs the ListenBrainz token, a user session, or any network access.
func (m Manager) Advance(ctx context.Context, p int32) (bool, error) {
	active := false
	err := m.withProfile(ctx, p, func(dir string) error {
		j, err := readJob(dir)
		if err != nil {
			return err
		}
		if j.ID != "" && j.Profile != p {
			return ErrChanged
		}
		if j.Phase != "importing" {
			return removeWork(dir)
		}
		active = true
		chosen := chosenKeys(j)
		if len(j.Chosen) == 0 {
			for _, e := range j.Entries {
				if chosen[e.Key] {
					j.Chosen = append(j.Chosen, e.Key)
				}
			}
			j.Total = len(j.Chosen)
			j.Done = 0
			for n := range j.Entries {
				e := &j.Entries[n]
				if !chosen[e.Key] {
					continue
				}
				if e.Receipt != "" {
					j.Done++
				} else if e.Status == "received" {
					e.Status = "new"
				}
			}
		}
		var items []ingest.Item
		var positions []int
		for n, e := range j.Entries {
			if chosen[e.Key] && e.Receipt == "" && e.Status == "new" {
				items = append(items, e.Item)
				positions = append(positions, n)
				if len(items) == 200 {
					break
				}
			}
		}
		if len(items) > 0 {
			results, err := m.Store.AdmitOccurrence(ctx, ingest.Batch{ProfileID: p, Source: ingest.ShadowSourceFile, Operation: "import", FileFormat: "listenbrainz", FileDigest: j.Digest, ReceivedAt: m.clock(), Reconcile: true, Items: items})
			if err != nil {
				return err
			}
			if len(results) != len(items) {
				return errors.New("incomplete reconciliation admission")
			}
			for n, r := range results {
				e := &j.Entries[positions[n]]
				e.Receipt = r.ReceiptID
				e.Status = "received"
				if e.Receipt == "" {
					e.Status = r.Decision
				}
			}
			j.Done += len(results)
			return saveJob(dir, j)
		}
		var ids []string
		for _, e := range j.Entries {
			if chosen[e.Key] && e.Receipt != "" {
				ids = append(ids, e.Receipt)
			}
		}
		states, err := m.Store.ReconciliationReceipts(ctx, p, ids)
		if err != nil {
			return err
		}
		oldImported, oldFinished := j.Imported, j.Finished
		for n := range j.Entries {
			e := &j.Entries[n]
			if chosen[e.Key] && e.Receipt != "" {
				e.Status = states[e.Receipt]
				if e.Status == "" {
					e.Status = "ambiguous"
				}
			}
		}
		updateOutcome(&j)
		if j.Finished >= j.Total {
			j.Phase = "complete"
			j.Updated = m.clock()
			if err := saveJob(dir, j); err != nil {
				return err
			}
			active = false
			return removeWork(dir)
		}
		if oldImported != j.Imported || oldFinished != j.Finished {
			return saveJob(dir, j)
		}
		return nil
	})
	return active, err
}

// profiles scans only numeric private directories; idle snapshots are never decoded on polling ticks.
func (m Manager) profiles() []int32 {
	entries, err := os.ReadDir(filepath.Join(m.Root, "reconciliation"))
	if err != nil {
		return nil
	}
	var ids []int32
	for _, e := range entries {
		if !e.IsDir() || e.Type()&os.ModeSymlink != 0 {
			continue
		}
		id, err := strconv.ParseInt(e.Name(), 10, 32)
		if err == nil && id > 0 {
			ids = append(ids, int32(id))
		}
	}
	return ids
}

// recoverWork recreates markers once at startup for older manifests interrupted during import.
func (m Manager) recoverWork(ctx context.Context) {
	for _, p := range m.profiles() {
		if ctx.Err() != nil {
			return
		}
		err := m.withProfile(ctx, p, func(dir string) error {
			j, err := readJob(dir)
			if err != nil {
				return err
			}
			if j.Profile != p && j.ID != "" {
				return ErrChanged
			}
			if j.Phase == "importing" {
				return WriteJSON(filepath.Join(dir, "work.json"), workMarker{ID: j.ID})
			}
			return nil
		})
		if err != nil && ctx.Err() == nil {
			logger.FromContext(ctx).Warn().Msg("Reconciliation startup recovery could not restore durable work")
		}
	}
}

// Run resumes confirmed local work on startup and joins the engine's shutdown lifecycle.
func (m Manager) Run(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	// Count one scan per iteration, including scans with no durable work markers.
	ctx = logger.WithWorker(ctx, func(w *logger.Workers) *logger.Worker { return &w.Reconciliation })
	go func() {
		defer close(done)
		m.recoverWork(ctx)
		timer := time.NewTicker(time.Second)
		defer timer.Stop()
		for ctx.Err() == nil {
			found := false
			for _, p := range m.profiles() {
				if ctx.Err() != nil {
					return
				}
				if _, err := os.Lstat(filepath.Join(m.Root, "reconciliation", strconv.Itoa(int(p)), "work.json")); err != nil {
					continue
				}
				active, err := m.Advance(ctx, p)
				found = found || active
				if err != nil && ctx.Err() == nil {
					logger.FromContext(ctx).Warn().Msg("Reconciliation work remains durable and will be retried")
				}
			}
			logger.Step(ctx, found)
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				logger.Wake(ctx, false, false)
			}
		}
	}()
	return done
}
