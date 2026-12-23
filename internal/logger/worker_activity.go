package logger

import (
	"context"
	"sync"
	"time"

	"github.com/rs/zerolog"
)

// Worker counts activity shared by the goroutines of one logical loop.
type Worker struct {
	mu     sync.Mutex
	counts workerCounts
}

// Workers holds the counters for one server.
type Workers struct {
	LiveEnrichment, HistoricalEnrichment, ReceiptRecovery, Outbox, OutboxMaintenance, Reconciliation Worker
}

// WithWorker attaches a loop's counter to its context when running inside the server.
func WithWorker(ctx context.Context, selectWorker func(*Workers) *Worker) context.Context {
	if workers, ok := ctx.Value(workersKey{}).(*Workers); ok {
		return context.WithValue(ctx, workerKey{}, selectWorker(workers))
	}
	return ctx
}

type workersKey struct{}

// WithWorkers shares one set of counters with all the server's instrumented loops.
func WithWorkers(ctx context.Context, workers *Workers) context.Context {
	return context.WithValue(ctx, workersKey{}, workers)
}

// Step accounts for a loop iteration and whether it found work.
func Step(ctx context.Context, found bool) {
	if !SQLDebugEnabled() {
		return
	}
	if worker, ok := ctx.Value(workerKey{}).(*Worker); ok {
		worker.mu.Lock()
		worker.counts.Steps++
		if found {
			worker.counts.Found++
		}
		worker.mu.Unlock()
	}
}

// Wake accounts for the existing wait's selected case; shutdown does not start another step.
func Wake(ctx context.Context, signal, ceiling bool) {
	if !SQLDebugEnabled() {
		return
	}
	if worker, ok := ctx.Value(workerKey{}).(*Worker); ok {
		worker.mu.Lock()
		switch {
		case signal:
			worker.counts.Signal++
		case ceiling:
			worker.counts.Ceiling++
		default:
			worker.counts.Due++
		}
		worker.mu.Unlock()
	}
}

type workerCounts struct {
	Steps      uint64 `json:"steps"`
	Found      uint64 `json:"found"`
	Signal     uint64 `json:"signal"`
	Due        uint64 `json:"due"`
	Ceiling    uint64 `json:"ceiling"`
	Statements uint64 `json:"statements"`
}

// drain takes a consistent snapshot of each worker and clears its sample.
func (w *Workers) drain() map[string]workerCounts {
	counts := make(map[string]workerCounts, 6)
	for name, worker := range map[string]*Worker{
		"live_enrichment": &w.LiveEnrichment, "historical_enrichment": &w.HistoricalEnrichment,
		"receipt_recovery": &w.ReceiptRecovery, "outbox": &w.Outbox, "outbox_maintenance": &w.OutboxMaintenance,
		"reconciliation": &w.Reconciliation,
	} {
		worker.mu.Lock()
		counts[name], worker.counts = worker.counts, workerCounts{}
		worker.mu.Unlock()
	}
	return counts
}

// Run publishes one sample per minute of debug logging and blocks without a timer at other levels.
func (w *Workers) Run(ctx context.Context) {
	log := FromContext(ctx)
	for ctx.Err() == nil {
		level, changed := WatchLevel()
		if level > zerolog.DebugLevel {
			w.drain()
			select {
			case <-ctx.Done():
			case <-changed:
			}
			continue
		}
		ticker := time.NewTicker(time.Minute)
	active:
		for {
			select {
			case <-ctx.Done():
				break active
			case <-changed:
				// A renewal of temporary debug leaves the current sampling window in place.
				level, changed = WatchLevel()
				if level > zerolog.DebugLevel {
					break active
				}
			case <-ticker.C:
				log.Debug().Int("interval_seconds", 60).Interface("workers", w.drain()).Msg("worker_activity")
			}
		}
		ticker.Stop()
	}
}
