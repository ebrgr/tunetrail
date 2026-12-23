package logger_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/idle"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
)

// TestBoundedRequestSQL checks sorting by total time and omissions for a busy request.
func TestBoundedRequestSQL(t *testing.T) {
	old := zerolog.GlobalLevel()
	zerolog.SetGlobalLevel(zerolog.TraceLevel)
	t.Cleanup(func() { zerolog.SetGlobalLevel(old) })
	var out bytes.Buffer
	log := logger.New(&out, zerolog.TraceLevel)
	ctx, request := logger.WithRequestSQL(t.Context(), log)
	for i := range 250 {
		r, w := logger.SQLScope(ctx)
		logger.RecordSQL(r, w, fmt.Sprintf("SELECT %d", i), time.Duration(i), false)
	}
	for range 2 {
		logger.RecordSQL(request, nil, "SELECT ?", time.Second, false)
	}
	logger.RecordSQL(request, nil, strings.Repeat("oversize ", 500), time.Second, false)
	request.Log(log)
	var summary struct {
		Count      int `json:"statement_count"`
		Omitted    int
		Statements []struct {
			SQL   string
			Count int
		}
	}
	require.NoError(t, json.Unmarshal(out.Bytes(), &summary))
	require.Equal(t, 253, summary.Count)
	require.Equal(t, 244, summary.Omitted)
	require.Len(t, summary.Statements, 8)
	require.Equal(t, "SELECT ?", summary.Statements[0].SQL)
	require.Equal(t, 2, summary.Statements[0].Count)
	require.Equal(t, "SELECT 249", summary.Statements[1].SQL)
	require.NotContains(t, out.String(), "oversize")
}

type logEvents chan []byte

// Write copies each logger event before the producer reuses its buffer.
func (events logEvents) Write(line []byte) (int, error) {
	events <- bytes.Clone(line)
	return len(line), nil
}

// TestWorkerActivity checks the real wait branches and the reporter across log level changes.
func TestWorkerActivity(t *testing.T) {
	old := logger.CurrentLevel().Base
	t.Cleanup(func() { logger.SetBaseLevel(old) })
	store, err := sqlite.NewInMemory()
	require.NoError(t, err)
	t.Cleanup(func() { store.Close(t.Context()) })
	synctest.Test(t, func(t *testing.T) {
		logger.SetBaseLevel(zerolog.InfoLevel)
		events := make(logEvents, 4)
		log := logger.New(events, zerolog.DebugLevel)
		workers := &logger.Workers{}
		ctx, cancel := context.WithCancel(logger.WithWorkers(logger.NewContext(log), workers))
		done := make(chan struct{})
		go func() {
			defer close(done)
			workers.Run(ctx)
		}()
		defer func() {
			cancel()
			<-done
			// Close the process-wide watch before its synctest bubble exits.
			logger.SetBaseLevel(zerolog.Disabled)
		}()
		worker := logger.WithWorker(ctx, func(w *logger.Workers) *logger.Worker { return &w.ReceiptRecovery })
		time.Sleep(2 * time.Minute)
		logger.Step(worker, true)
		synctest.Wait()
		require.Empty(t, events)

		logger.SetBaseLevel(zerolog.DebugLevel)
		synctest.Wait()
		logger.Step(worker, true)
		logger.Step(worker, false)
		_, err := store.GetListeningProfile(worker, "fictional-missing-profile")
		require.ErrorIs(t, err, db.ErrNotFound)
		wake := make(chan struct{}, 1)
		wake <- struct{}{}
		require.True(t, idle.Wait(worker, wake, 0, idle.Max))
		require.True(t, idle.Wait(worker, wake, 0, time.Second))
		// Use a shortened remainder of the original ceiling, as the historical worker does.
		require.True(t, idle.WaitWithCeiling(worker, wake, 0, time.Second, true))
		time.Sleep(time.Minute - 2*time.Second)
		synctest.Wait()
		var event struct {
			Interval int `json:"interval_seconds"`
			Workers  map[string]map[string]int
		}
		require.Len(t, events, 1)
		require.NoError(t, json.Unmarshal(<-events, &event))
		require.Equal(t, 60, event.Interval)
		require.Equal(t, map[string]int{"steps": 2, "found": 1, "signal": 1, "due": 1, "ceiling": 1, "statements": 1}, event.Workers["receipt_recovery"])
		require.Zero(t, event.Workers["live_enrichment"]["statements"])

		time.Sleep(time.Minute)
		synctest.Wait()
		require.Len(t, events, 1)
		require.NoError(t, json.Unmarshal(<-events, &event))
		require.Zero(t, event.Workers["receipt_recovery"]["steps"])
		logger.SetBaseLevel(zerolog.InfoLevel)
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		require.Empty(t, events)
	})
}
