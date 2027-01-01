package reconciliation

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ebrgr/tunetrail/internal/idle"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/stretchr/testify/require"
)

// wakeStore accepts every item at once. It records when each admission happened and can fail them.
type wakeStore struct {
	mu       sync.Mutex
	admitted []time.Time
	profiles []int32
	fail     map[int32]error
}

func (s *wakeStore) ReconciliationProfileExists(context.Context, int32) error { return nil }

func (s *wakeStore) PreviewReconciliation(_ context.Context, _ int32, items []ingest.Item) ([]string, error) {
	decisions := make([]string, len(items))
	for n := range decisions {
		decisions[n] = "new"
	}
	return decisions, nil
}

func (s *wakeStore) AdmitOccurrence(_ context.Context, b ingest.Batch) ([]ingest.Result, error) {
	s.mu.Lock()
	s.admitted = append(s.admitted, time.Now())
	s.profiles = append(s.profiles, b.ProfileID)
	s.mu.Unlock()
	if err := s.fail[b.ProfileID]; err != nil {
		return nil, err
	}
	results := make([]ingest.Result, len(b.Items))
	for n := range results {
		results[n].ReceiptID = "receipt-" + strconv.Itoa(n)
	}
	return results, nil
}

// admissions returns when each admission happened and for which profile.
func (s *wakeStore) admissions() ([]time.Time, []int32) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.admitted), slices.Clone(s.profiles)
}

func (s *wakeStore) ReconciliationReceipts(_ context.Context, _ int32, ids []string) (map[string]string, error) {
	states := map[string]string{}
	for _, id := range ids {
		states[id] = "accepted"
	}
	return states, nil
}

// saveWakeJob stores a one-listen job for a profile in the given phase.
func saveWakeJob(t *testing.T, m Manager, p int32, phase string) Job {
	t.Helper()
	j := Job{Version: 1, Profile: p, ID: "fictional-wake", Account: "fictional", Phase: phase, Updated: time.Now(), Digest: "fictional", Entries: []Entry{{Key: "fictional:1", Status: "new", Item: ingest.Item{ListenedAt: time.Unix(1700000000, 0)}}}}
	require.NoError(t, WriteJSON(filepath.Join(m.Root, "reconciliation", strconv.Itoa(int(p)), "job.json"), j))
	return j
}

// runWorker starts the worker and returns a stop function that joins it.
func runWorker(t *testing.T, m Manager) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := m.Run(ctx)
	return func() { cancel(); <-done }
}

// TestWorkerWakesForConfirmedWork confirms from a separate Manager while the worker sleeps.
func TestWorkerWakesForConfirmedWork(t *testing.T) {
	root := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		store := &wakeStore{}
		wake := make(chan struct{}, 1)
		worker := Manager{Root: root, Store: store, Wake: wake}
		page := Manager{Root: root, Store: store, Wake: wake}
		job := saveWakeJob(t, page, 1, "ready")
		defer runWorker(t, worker)()
		time.Sleep(10 * time.Second)
		start := time.Now()
		require.NoError(t, page.Queue(t.Context(), 1, job.ID, Confirmation(job), nil))
		synctest.Wait()
		admitted, _ := store.admissions()
		require.Equal(t, []time.Time{start}, admitted, "the import starts without advancing the clock")
		time.Sleep(workPace)
		synctest.Wait()
		done, err := page.Load(t.Context(), 1)
		require.NoError(t, err)
		require.Equal(t, "complete", done.Phase)
		require.NoFileExists(t, filepath.Join(root, "reconciliation", "1", "work.json"))
	})
}

// TestQueueSignalsOnlySavedWork checks that the signal follows the files and never blocks the page.
func TestQueueSignalsOnlySavedWork(t *testing.T) {
	m := Manager{Root: t.TempDir(), Store: &wakeStore{}, Wake: make(chan struct{}, 1)}
	job := saveWakeJob(t, m, 1, "ready")
	require.ErrorIs(t, m.Queue(t.Context(), 1, job.ID, "stale", nil), ErrChanged)
	require.Empty(t, m.Wake, "a refused confirmation saves nothing")
	require.NoError(t, m.Queue(t.Context(), 1, job.ID, Confirmation(job), nil))
	require.Len(t, m.Wake, 1)
	require.FileExists(t, filepath.Join(m.Root, "reconciliation", "1", "work.json"))
	// A second profile finds the signal already pending.
	second := saveWakeJob(t, m, 2, "ready")
	require.NoError(t, m.Queue(t.Context(), 2, second.ID, Confirmation(second), nil))
	require.Len(t, m.Wake, 1)
}

// blockedLookStore confirms work from inside the worker's own scan, after that profile was looked at.
type blockedLookStore struct {
	*wakeStore
	after func()
}

func (s *blockedLookStore) ReconciliationProfileExists(_ context.Context, p int32) error {
	if p == 2 && s.after != nil {
		after := s.after
		s.after = nil
		after()
	}
	return nil
}

// TestWorkerKeepsWorkSavedBeforeSleep saves work for profile 1 once the scan has passed it, so only the
// buffered signal can stop the worker from sleeping a full minute.
func TestWorkerKeepsWorkSavedBeforeSleep(t *testing.T) {
	root := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		store := &blockedLookStore{wakeStore: &wakeStore{}}
		m := Manager{Root: root, Store: store, Wake: make(chan struct{}, 1)}
		job := saveWakeJob(t, m, 1, "ready")
		// Profile 2 has only a stale marker, so the scan that visits it finds no work.
		require.NoError(t, WriteJSON(filepath.Join(root, "reconciliation", "2", "work.json"), workMarker{ID: "stale"}))
		page := Manager{Root: root, Store: store.wakeStore, Wake: m.Wake}
		// recoverWork visits profile 2 first; arm the confirmation for the scan after it.
		store.after = func() {
			store.after = func() {
				if err := page.Queue(t.Context(), 1, job.ID, Confirmation(job), nil); err != nil {
					t.Error(err)
				}
			}
		}
		start := time.Now()
		defer runWorker(t, m)()
		synctest.Wait()
		require.Nil(t, store.after, "the confirmation ran inside the scan")
		admitted, _ := store.admissions()
		require.Equal(t, []time.Time{start}, admitted)
	})
}

// TestWorkerIdleWakesOncePerMinute finds work that raised no signal, such as another process's, only at
// the ceiling: an earlier scan would have found it sooner.
func TestWorkerIdleWakesOncePerMinute(t *testing.T) {
	root := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		store := &wakeStore{}
		m := Manager{Root: root, Store: store, Wake: make(chan struct{}, 1)}
		start := time.Now()
		defer runWorker(t, m)()
		synctest.Wait()
		saveWakeJob(t, m, 1, "importing")
		require.NoError(t, WriteJSON(filepath.Join(root, "reconciliation", "1", "work.json"), workMarker{ID: "fictional-wake"}))
		time.Sleep(idle.Max - time.Millisecond)
		synctest.Wait()
		admitted, _ := store.admissions()
		require.Empty(t, admitted)
		time.Sleep(time.Millisecond)
		synctest.Wait()
		admitted, _ = store.admissions()
		require.Equal(t, []time.Time{start.Add(idle.Max)}, admitted)
	})
}

// TestWorkerPausesAfterErrors keeps one attempt per second whatever signals arrive, and the failing
// profile does not hold back another one.
func TestWorkerPausesAfterErrors(t *testing.T) {
	root := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		store := &wakeStore{fail: map[int32]error{1: errors.New("store unavailable")}}
		m := Manager{Root: root, Store: store, Wake: make(chan struct{}, 1)}
		saveWakeJob(t, m, 1, "importing")
		saveWakeJob(t, m, 2, "importing")
		start := time.Now()
		defer runWorker(t, m)()
		for range 30 {
			select {
			case m.Wake <- struct{}{}:
			default:
			}
			time.Sleep(100 * time.Millisecond)
		}
		synctest.Wait()
		var failed []time.Duration
		second := 0
		admitted, profiles := store.admissions()
		for n, p := range profiles {
			if p == 1 {
				failed = append(failed, admitted[n].Sub(start))
			} else {
				second++
			}
		}
		require.Equal(t, []time.Duration{0, time.Second, 2 * time.Second, 3 * time.Second}, failed)
		require.Equal(t, 1, second, "the other profile was admitted once")
	})
}

// TestScanReportsUnreadableState separates no work from a folder or a job that cannot be read.
func TestScanReportsUnreadableState(t *testing.T) {
	m := Manager{Root: t.TempDir(), Store: &wakeStore{}}
	found, err := m.scan(t.Context(), make(map[int32]*workerJob))
	require.NoError(t, err, "no reconciliation was ever started")
	require.False(t, found)

	dir := filepath.Join(m.Root, "reconciliation", "1")
	require.NoError(t, WriteJSON(filepath.Join(dir, "work.json"), workMarker{ID: "fictional"}))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "job.json"), []byte("{"), 0600))
	_, err = m.scan(t.Context(), make(map[int32]*workerJob))
	require.Error(t, err, "a corrupt job is not an empty queue")
	require.FileExists(t, filepath.Join(dir, "work.json"))

	m.Root = t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(m.Root, "reconciliation"), nil, 0600))
	_, err = m.scan(t.Context(), make(map[int32]*workerJob))
	require.Error(t, err, "an unreadable folder is not an empty queue")
}

// changingReceipts models admission finishing independently of the reconciliation worker.
type changingReceipts struct {
	wakeStore
	checks int
	ready  bool
}

func (s *changingReceipts) ReconciliationReceipts(ctx context.Context, profile int32, ids []string) (map[string]string, error) {
	if len(ids) > 0 {
		s.checks++
	}
	if s.ready {
		return s.wakeStore.ReconciliationReceipts(ctx, profile, ids)
	}
	states := make(map[string]string, len(ids))
	for _, id := range ids {
		states[id] = "received"
	}
	return states, nil
}

// TestWorkerCheckpointReplacement exercises an atomic write from the separate page manager
// during a receipt backoff, including a replacement with the same size and modification time.
func TestWorkerCheckpointReplacement(t *testing.T) {
	store := &changingReceipts{}
	now := time.Now()
	page := Manager{Root: t.TempDir(), Store: store}
	worker := Manager{Root: page.Root, Store: store, Now: func() time.Time { return now }}
	j := saveWakeJob(t, page, 1, "ready")
	require.NoError(t, page.Queue(t.Context(), 1, j.ID, Confirmation(j), nil))
	var cached workerJob
	defer cached.reset()
	step := func() {
		t.Helper()
		active, err := worker.advance(t.Context(), 1, &cached)
		require.NoError(t, err)
		require.True(t, active)
		now = now.Add(workPace)
	}
	step() // Admission and checkpoint.
	step()
	step()
	checkpoint := cached.file
	step()
	require.Equal(t, 2, store.checks)
	require.Same(t, checkpoint, cached.file)

	require.NoError(t, page.withProfile(t.Context(), 1, func(dir string) error {
		disk, err := readJob(dir)
		if err != nil {
			return err
		}
		disk.ID = "fictional-next"
		if err := saveJob(dir, disk); err != nil {
			return err
		}
		return os.Chtimes(filepath.Join(dir, "job.json"), cached.info.ModTime(), cached.info.ModTime())
	}))
	now = now.Add(-time.Millisecond)
	step() // This would have skipped the receipt query on the old checkpoint.
	require.Equal(t, 3, store.checks)
	require.Equal(t, "fictional-next", cached.job.ID)
}

// TestWorkerResumesAdmittedCheckpoint restarts after admission and resolves the existing
// receipts without admitting the listen again.
func TestWorkerResumesAdmittedCheckpoint(t *testing.T) {
	root := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		store := &changingReceipts{}
		page := Manager{Root: root, Store: store, Wake: make(chan struct{}, 1)}
		job := saveWakeJob(t, page, 1, "ready")
		require.NoError(t, page.Queue(t.Context(), 1, job.ID, Confirmation(job), nil))
		stop := runWorker(t, Manager{Root: root, Store: store, Wake: page.Wake})
		synctest.Wait()
		stop()
		admitted, _ := store.admissions()
		require.Len(t, admitted, 1)
		require.FileExists(t, filepath.Join(root, "reconciliation", "1", "work.json"))

		store.ready = true
		defer runWorker(t, Manager{Root: root, Store: store})()
		synctest.Wait()
		done, err := page.Load(t.Context(), 1)
		require.NoError(t, err)
		require.Equal(t, "complete", done.Phase)
		require.Equal(t, 1, done.Imported)
		admitted, _ = store.admissions()
		require.Len(t, admitted, 1)
	})
}
