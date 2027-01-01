package sqlite

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/relay"
	relaypolicy "github.com/ebrgr/tunetrail/internal/relay/policy"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// configureRelayRuntime uses the same probe and shared diagnostic limiter as the engine.
func configureRelayRuntime(t *testing.T, s *Sqlite) {
	t.Helper()
	require.NoError(t, s.ConfigureRelayRuntime(RelayRuntime{
		Probe: func(ctx context.Context, p relaypolicy.NetworkPolicy, url, token string) error {
			_, err := relay.NewDeliverer("fixture-agent", p, nil).Test(ctx, url, token)
			return err
		},
		Log: relay.LogDiagnostic,
	}))
}

// TestRelayRuntimeMissing refuses work before authorization or reservation, leaving durable state intact.
func TestRelayRuntimeMissing(t *testing.T) {
	s, _ := relayStoreFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	relayReceipt(t, s, 1, "runtime", now)
	resolveOccurrenceFixture(t, s, nil)
	unconfigured := &Sqlite{db: s.db}
	snapshot := func() string {
		var data string
		require.NoError(t, s.db.QueryRow(`SELECT json_array(
   (SELECT json_group_array(json_array(profile_id,config_version,work_version,lease_owner,lease_until)) FROM relay_destinations),
   (SELECT json_group_array(json_array(profile_id,state,work_version,lease_owner,lease_until,result)) FROM outbox))`).Scan(&data))
		return data
	}
	before := snapshot()
	require.ErrorIs(t, unconfigured.ResumeRelay(t.Context(), uuid.Nil, 1), errRelayRuntimeMissing)
	batch, err := unconfigured.ClaimRelayBatch(t.Context(), now.Add(time.Minute))
	require.ErrorIs(t, err, errRelayRuntimeMissing)
	require.Empty(t, batch.Items)
	require.Equal(t, before, snapshot())
	// Neither entry point even needs a database connection when runtime is absent.
	bare := &Sqlite{}
	require.ErrorIs(t, bare.ResumeRelay(t.Context(), uuid.Nil, 1), errRelayRuntimeMissing)
	_, err = bare.ClaimRelayBatch(t.Context(), now)
	require.ErrorIs(t, err, errRelayRuntimeMissing)
}

// TestRelayRuntimeSetOnce rejects incomplete configuration and atomically admits only one caller.
func TestRelayRuntimeSetOnce(t *testing.T) {
	s := &Sqlite{}
	require.ErrorIs(t, s.ConfigureRelayRuntime(RelayRuntime{}), db.ErrInvalidInput)
	runtime := RelayRuntime{
		Probe: func(context.Context, relaypolicy.NetworkPolicy, string, string) error { return nil },
		Log:   func(context.Context, int32, relaypolicy.Diagnostic, time.Time) {},
	}
	missingLog := runtime
	missingLog.Log = nil
	require.ErrorIs(t, s.ConfigureRelayRuntime(missingLog), db.ErrInvalidInput)
	missingProbe := runtime
	missingProbe.Probe = nil
	require.ErrorIs(t, s.ConfigureRelayRuntime(missingProbe), db.ErrInvalidInput)
	results := make(chan error, 8)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { results <- s.ConfigureRelayRuntime(runtime) })
	}
	wg.Wait()
	close(results)
	accepted := 0
	for err := range results {
		if err == nil {
			accepted++
		} else {
			require.ErrorIs(t, err, db.ErrConflict)
		}
	}
	require.Equal(t, 1, accepted)
	require.NotNil(t, s.relayRuntime.Load().Probe)
	require.NotNil(t, s.relayRuntime.Load().Log)
}

// TestRelayRuntimeLogsAfterCommit keeps diagnostic emission outside the writer reservation.
func TestRelayRuntimeLogsAfterCommit(t *testing.T) {
	s, _ := relayStoreFixture(t)
	observer := &Sqlite{db: s.db}
	logged := false
	require.NoError(t, observer.ConfigureRelayRuntime(RelayRuntime{
		Probe: s.relayRuntime.Load().Probe,
		Log: func(ctx context.Context, profile int32, d relaypolicy.Diagnostic, now time.Time) {
			logged = true
			require.Equal(t, "destination_resumed", d.Code)
			require.Equal(t, 1, scalar(t, s, "SELECT count(*) FROM relay_destinations WHERE profile_id=? AND lease_owner IS NULL AND pause_class IS NULL", profile))
		},
	}))
	now := time.Now().UTC().Truncate(time.Second).Add(time.Minute)
	relayReceipt(t, s, 1, "log-after-commit", now)
	resolveOccurrenceFixture(t, s, nil)
	execSQL(t, s, "UPDATE relay_destinations SET pause_class='server',paused_until=1 WHERE profile_id=1")
	batch, err := observer.ClaimRelayBatch(t.Context(), now)
	require.NoError(t, err)
	require.Len(t, batch.Items, 1)
	finished, err := observer.FinishRelayBatch(t.Context(), batch, batch.Items, relaypolicy.Result{Class: relaypolicy.Success, Status: 200}, now, true)
	require.NoError(t, err)
	require.True(t, finished)
	require.True(t, logged)
}

// TestRelayFinishWithoutRuntimeStillReleasesLease keeps interrupted cleanup independent of runtime checks.
func TestRelayFinishWithoutRuntimeStillReleasesLease(t *testing.T) {
	s, _ := relayStoreFixture(t)
	now := time.Now().UTC().Truncate(time.Second).Add(time.Minute)
	relayReceipt(t, s, 1, "cleanup", now)
	resolveOccurrenceFixture(t, s, nil)
	batch, err := s.ClaimRelayBatch(t.Context(), now)
	require.NoError(t, err)
	require.Len(t, batch.Items, 1)
	unconfigured := &Sqlite{db: s.db}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	finished, err := unconfigured.FinishRelayBatch(ctx, batch, nil, relaypolicy.Result{}, now, true)
	require.NoError(t, err)
	require.True(t, finished)
	require.Zero(t, scalar(t, s, "SELECT count(*) FROM outbox WHERE profile_id=1 AND lease_owner IS NOT NULL"))
	require.Zero(t, scalar(t, s, "SELECT count(*) FROM relay_destinations WHERE profile_id=1 AND lease_owner IS NOT NULL"))
}
