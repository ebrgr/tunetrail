package reconciliation

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/ebrgr/tunetrail/internal/idle"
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

// workerJob belongs to one worker and is accessed under the profile lock. Holding the
// descriptor prevents inode reuse when a separate manager atomically replaces job.json.
type workerJob struct {
	file             *os.File
	info             os.FileInfo
	job              Job
	nextReceiptCheck time.Time
	receiptDelay     time.Duration
}

// reset drops the checkpoint after a write, a load failure or the removal of its work marker.
func (w *workerJob) reset() {
	if w.file != nil {
		_ = w.file.Close() // The descriptor is read-only.
	}
	*w = workerJob{}
}

// load checks the file under the same profile lock used by every manager writing it.
func (w *workerJob) load(dir string) error {
	path := filepath.Join(dir, "job.json")
	info, err := os.Lstat(path)
	if err == nil && w.info != nil && os.SameFile(w.info, info) &&
		info.Size() == w.info.Size() && info.ModTime().Equal(w.info.ModTime()) {
		return nil
	}
	w.reset()
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	w.file, err = openState(path)
	if err != nil {
		return err
	}
	if err := readJSONFile(w.file, &w.job); err != nil {
		return err
	}
	if err := validateJob(w.job); err != nil {
		return err
	}
	w.info = info
	return nil
}

// save drops the cached revision even when publishing the next checkpoint returns an error.
func (w *workerJob) save(dir string, j Job) error {
	w.reset()
	return saveJob(dir, j)
}

// Advance performs one immediate local step, without reusing an earlier checkpoint.
func (m Manager) Advance(ctx context.Context, p int32) (bool, error) {
	var w workerJob
	defer w.reset()
	return m.advance(ctx, p, &w)
}

// advance admits at most 200 rows and releases the profile lock between durable checkpoints.
func (m Manager) advance(ctx context.Context, p int32, w *workerJob) (bool, error) {
	active := false
	err := m.withProfile(ctx, p, func(dir string) error {
		if err := w.load(dir); err != nil {
			return err
		}
		j := w.job
		if j.ID != "" && j.Profile != p {
			return ErrChanged
		}
		if j.Phase != "importing" {
			return removeWork(dir)
		}
		active = true
		if m.clock().Before(w.nextReceiptCheck) {
			return nil
		}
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
			return w.save(dir, j)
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
			if err := w.save(dir, j); err != nil {
				return err
			}
			active = false
			return removeWork(dir)
		}
		if oldImported != j.Imported || oldFinished != j.Finished {
			return w.save(dir, j)
		}
		// Back off only while durable receipts are unchanged. A new checkpoint resets the delay.
		w.receiptDelay = min(max(workPace, 2*w.receiptDelay), 8*workPace)
		w.nextReceiptCheck = m.clock().Add(w.receiptDelay)
		return nil
	})
	if err != nil || !active {
		w.reset()
	}
	return active, err
}

// profiles scans only numeric private directories; idle snapshots are never decoded by a scan.
// A missing folder means that no reconciliation was ever started; any other failure is reported.
func (m Manager) profiles() ([]int32, error) {
	entries, err := os.ReadDir(filepath.Join(m.Root, "reconciliation"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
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
	return ids, nil
}

// recoverWork recreates legacy markers once at startup and hands the decoded checkpoint to scan.
func (m Manager) recoverWork(ctx context.Context, jobs map[int32]*workerJob) {
	// The first scan of Run reports an unreadable folder and keeps retrying it.
	ids, _ := m.profiles()
	for _, p := range ids {
		if ctx.Err() != nil {
			return
		}
		err := m.withProfile(ctx, p, func(dir string) error {
			marker := filepath.Join(dir, "work.json")
			// The first scan will read any checkpoint that already has a marker.
			if _, err := os.Lstat(marker); !errors.Is(err, os.ErrNotExist) {
				return err
			}
			job := &workerJob{}
			defer func() {
				if jobs[p] != job {
					job.reset()
				}
			}()
			if err := job.load(dir); err != nil {
				return err
			}
			j := job.job
			if j.Profile != p && j.ID != "" {
				return ErrChanged
			}
			if j.Phase == "importing" {
				if err := WriteJSON(marker, workMarker{ID: j.ID}); err != nil {
					return err
				}
				jobs[p] = job
			}
			return nil
		})
		if err != nil && ctx.Err() == nil {
			logger.FromContext(ctx).Warn().Msg("Reconciliation startup recovery could not restore durable work")
		}
	}
}

// workPace is the time between steps while there is work, and the pause after a failure.
const workPace = time.Second

// scan advances every profile with a work marker by one step. One profile's failure does not stop the
// others, and is returned so that the caller never mistakes unreadable state for no work.
func (m Manager) scan(ctx context.Context, jobs map[int32]*workerJob) (bool, error) {
	ids, failure := m.profiles()
	found := false
	for _, p := range ids {
		if ctx.Err() != nil {
			break
		}
		_, err := os.Lstat(filepath.Join(m.Root, "reconciliation", strconv.Itoa(int(p)), "work.json"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err == nil {
			job := jobs[p]
			if job == nil {
				job = &workerJob{}
				jobs[p] = job
			}
			var active bool
			active, err = m.advance(ctx, p, job)
			found = found || active
		}
		failure = errors.Join(failure, err)
	}
	// A marker or profile can disappear between scans. Drop any checkpoint no longer needed.
	for p, job := range jobs {
		if job.file == nil {
			delete(jobs, p)
			continue
		}
		if _, err := os.Lstat(filepath.Join(m.Root, "reconciliation", strconv.Itoa(int(p)), "work.json")); err != nil {
			job.reset()
			delete(jobs, p)
		}
	}
	return found, failure
}

// Run resumes confirmed local work on startup and joins the engine's shutdown lifecycle. It takes one
// step per second while there is work and otherwise sleeps until Queue raises Wake (#156).
func (m Manager) Run(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	// Count one scan per iteration, including scans with no durable work markers.
	ctx = logger.WithWorker(ctx, func(w *logger.Workers) *logger.Worker { return &w.Reconciliation })
	go func() {
		defer close(done)
		jobs := make(map[int32]*workerJob)
		defer func() {
			for _, job := range jobs {
				job.reset()
			}
		}()
		m.recoverWork(ctx, jobs)
		for ctx.Err() == nil {
			// Take the signal before the scan that serves it. Work saved after this point raises
			// it again, so it cannot be lost when the worker goes to sleep.
			select {
			case <-m.Wake:
			default:
			}
			started := time.Now()
			found, err := m.scan(ctx, jobs)
			logger.Step(ctx, found)
			wake, delay := m.Wake, idle.Max
			switch {
			case err != nil:
				if ctx.Err() == nil {
					logger.FromContext(ctx).Warn().Msg("Reconciliation work remains durable and will be retried")
				}
				wake, delay = nil, workPace // A signal cannot shorten the pause.
			case found:
				wake, delay = nil, idle.Until(started.Add(workPace), time.Now())
			}
			if !idle.Wait(ctx, wake, 0, delay) {
				return
			}
		}
	}()
	return done
}
