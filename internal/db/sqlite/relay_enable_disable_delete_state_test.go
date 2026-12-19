package sqlite

import (
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/relay"
	"github.com/ebrgr/tunetrail/internal/testfixtures"
	"github.com/stretchr/testify/require"
)

// requireRelay268 checks the state shown on the profile.
func requireRelay268(t *testing.T, s *Sqlite, profile int32, configured, enabled bool) {
	t.Helper()
	status, err := s.RelayStatus(t.Context(), profile)
	require.NoError(t, err)
	require.Equal(t, configured, status.Configured)
	require.Equal(t, enabled, status.Enabled)
}

// TestRelayDisable keeps the configuration, drops the queue, admits nothing while off and turns on again.
func TestRelayDisable(t *testing.T) {
	s, _ := relayStoreFixture(t)
	ctx := t.Context()
	now := time.Now().Add(time.Minute).UTC()
	relayReceipt(t, s, 1, "queued", now)
	resolveOccurrenceFixture(t, s, nil)
	relayReceipt(t, s, 1, "unresolved", now.Add(time.Minute))
	url, token, err := s.GetProfileRelay(ctx, 1)
	require.NoError(t, err)
	claimed, err := s.ClaimRelayBatch(ctx, now)
	require.NoError(t, err)
	require.Len(t, claimed.Items, 1)

	require.NoError(t, s.DisableProfileRelay(ctx, 1))
	requireRelay268(t, s, 1, true, false)
	sameURL, sameToken, err := s.GetProfileRelay(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, []string{url, token}, []string{sameURL, sameToken})
	// The running attempt is fenced and the next one never starts.
	renewed, err := s.RenewRelayBatch(ctx, claimed, now)
	require.NoError(t, err)
	require.False(t, renewed)
	_, err = s.FinishRelayBatch(ctx, claimed, nil, relay.Result{}, now, true)
	require.NoError(t, err)
	_, _, _, err = s.NowPlayingRelayTarget(ctx, 1)
	require.Error(t, err)
	// A receipt admitted while on and one admitted while off queue nothing.
	resolveOccurrenceFixture(t, s, nil)
	relayReceipt(t, s, 1, "off", now.Add(2*time.Minute))
	resolveOccurrenceFixture(t, s, nil)
	empty, err := s.ClaimRelayBatch(ctx, now.Add(time.Hour))
	require.NoError(t, err)
	require.Empty(t, empty.Items)
	require.Equal(t, 1, scalar(t, s, "SELECT count(*) FROM outbox"))
	// Restarting the server or repeating the action keeps it off, with the same generation.
	require.NoError(t, s.activateRelayDelivery(ctx, true, true))
	generation := scalar(t, s, "SELECT generation FROM relay_destinations WHERE profile_id=1")
	require.NoError(t, s.DisableProfileRelay(ctx, 1))
	require.Equal(t, generation, scalar(t, s, "SELECT generation FROM relay_destinations WHERE profile_id=1"))
	requireRelay268(t, s, 1, true, false)

	// Saving the same values turns it on; only listens received from now on are sent.
	require.NoError(t, s.SetProfileRelay(ctx, 1, url, token))
	requireRelay268(t, s, 1, true, true)
	_, _, _, err = s.NowPlayingRelayTarget(ctx, 1)
	require.NoError(t, err)
	relayReceipt(t, s, 1, "on", now.Add(3*time.Minute))
	resolveOccurrenceFixture(t, s, nil)
	batch, err := s.ClaimRelayBatch(ctx, now.Add(time.Hour))
	require.NoError(t, err)
	require.Len(t, batch.Items, 1)
	require.NoError(t, checkIntegrity(s.db))
}

// TestRelayDelete stops the delivery, forgets the token and leaves another profile alone.
func TestRelayDelete(t *testing.T) {
	s, _ := relayStoreFixture(t)
	ctx := t.Context()
	now := time.Now().Add(time.Minute).UTC()
	require.NoError(t, s.SetProfileRelay(ctx, 2, "https://other.test", "other-fixture"))
	for _, off := range []bool{false, true} {
		require.NoError(t, s.SetProfileRelay(ctx, 1, "https://relay.test/prefix", "relay-fixture"))
		relayReceipt(t, s, 1, map[bool]string{false: "on", true: "off"}[off], now)
		now = now.Add(time.Minute)
		resolveOccurrenceFixture(t, s, nil)
		if off {
			require.NoError(t, s.DisableProfileRelay(ctx, 1))
		}
		require.NoError(t, s.SetProfileRelay(ctx, 1, "", ""))
		requireRelay268(t, s, 1, false, false)
		require.Zero(t, scalar(t, s, "SELECT count(*) FROM relay_destinations WHERE profile_id=1 AND (url IS NOT NULL OR token IS NOT NULL)"))
		batch, err := s.ClaimRelayBatch(ctx, now.Add(time.Hour))
		require.NoError(t, err)
		require.Empty(t, batch.Items)
		_, _, _, err = s.NowPlayingRelayTarget(ctx, 1)
		require.Error(t, err)
	}
	relayReceipt(t, s, 1, "after", now)
	resolveOccurrenceFixture(t, s, nil)
	require.Equal(t, 2, scalar(t, s, "SELECT count(*) FROM outbox"))
	requireRelay268(t, s, 2, true, true)
	// Turning off an absent relay changes nothing, and it never reaches another profile.
	require.NoError(t, s.DisableProfileRelay(ctx, 1))
	requireRelay268(t, s, 1, false, false)
	require.NoError(t, s.DisableProfileRelay(ctx, 2))
	requireRelay268(t, s, 2, true, false)
}

// TestRelayLegacyDraftsTurnOn turns on the drafts of earlier versions at startup, keeps the approved
// relays as they were and does not send what was received before.
func TestRelayLegacyDraftsTurnOn(t *testing.T) {
	s, _ := relayStoreFixture(t)
	ctx := t.Context()
	now := time.Now().Add(time.Minute).UTC()
	require.NoError(t, s.SetProfileRelay(ctx, 2, "https://other.test", "other-fixture"))
	execSQL(t, s, "UPDATE relay_destinations SET awaiting_approval=1 WHERE profile_id=1")
	approved := relayState(t, s, relayState30, 2)
	relayReceipt(t, s, 1, "draft", now)
	resolveOccurrenceFixture(t, s, nil)
	requireRelay268(t, s, 1, true, false)
	for range 2 {
		require.NoError(t, s.activateRelayDelivery(ctx, false, false))
	}
	requireRelay268(t, s, 1, true, true)
	require.Equal(t, approved, relayState(t, s, relayState30, 2))
	require.Zero(t, scalar(t, s, "SELECT count(*) FROM outbox"))
	relayReceipt(t, s, 1, "after", now.Add(time.Minute))
	resolveOccurrenceFixture(t, s, nil)
	batch, err := s.ClaimRelayBatch(ctx, now.Add(time.Hour))
	require.NoError(t, err)
	require.Len(t, batch.Items, 1)
}

// TestRelaySavePauses lifts a pause that waits for the user and keeps the wait asked by the destination.
func TestRelaySavePauses(t *testing.T) {
	s, _ := relayStoreFixture(t)
	ctx := t.Context()
	const url, token = "https://relay.test/prefix", "relay-fixture"
	execSQL(t, s, "UPDATE relay_destinations SET pause_class='policy_blocked:http_not_allowed:',paused_until=NULL,backoff_count=2 WHERE profile_id=1")
	status, err := s.RelayStatus(ctx, 1)
	require.NoError(t, err)
	require.True(t, status.Enabled && status.Paused)
	require.Equal(t, "http_not_allowed", status.Diagnostic.Code)
	version := scalar(t, s, "SELECT config_version FROM relay_destinations WHERE profile_id=1")
	require.NoError(t, s.SetProfileRelay(ctx, 1, url, token))
	require.Equal(t, 1, scalar(t, s, "SELECT count(*) FROM relay_destinations WHERE profile_id=1 AND pause_class IS NULL AND backoff_count=0 AND config_version=?", version+1))
	execSQL(t, s, "UPDATE relay_destinations SET pause_class='rate_limited',paused_until=unixepoch()+600 WHERE profile_id=1")
	require.NoError(t, s.SetProfileRelay(ctx, 1, url, token))
	require.Equal(t, 1, scalar(t, s, "SELECT count(*) FROM relay_destinations WHERE profile_id=1 AND pause_class='rate_limited' AND paused_until>unixepoch()"))
}

// TestRelayResumeRespectsOff keeps the root API from turning on a relay that its owner turned off.
func TestRelayResumeRespectsOff(t *testing.T) {
	s, _ := relayStoreFixture(t)
	ctx := t.Context()
	execSQL(t, s, "UPDATE users SET role='admin',status='active',password=X'01' WHERE id=1")
	root, err := s.SaveSession(ctx, 1, time.Now().Add(time.Hour), false)
	require.NoError(t, err)
	require.NoError(t, s.DisableProfileRelay(ctx, 1))
	require.ErrorIs(t, s.ResumeRelay(ctx, root.ID, 1), db.ErrConflict)
	requireRelay268(t, s, 1, true, false)
}

// TestNowPlayingRelayTarget checks the same state and pause gates as delivery.
func TestNowPlayingRelayTarget(t *testing.T) {
	s, _, _ := migrationDB(t, currentSchemaVersion)
	ctx := t.Context()
	testfixtures.Profile(t, s, 1, "one", "One", 0)
	_, _, _, err := s.NowPlayingRelayTarget(ctx, 1)
	require.Error(t, err)
	require.NoError(t, s.SetProfileRelay(ctx, 1, "http://127.0.0.1:9078", "fictional"))
	base, token, _, err := s.NowPlayingRelayTarget(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, "http://127.0.0.1:9078", base)
	require.Equal(t, "fictional", token)
	execSQL(t, s, "UPDATE relay_destinations SET pause_class='auth',paused_until=NULL WHERE profile_id=1")
	_, _, _, err = s.NowPlayingRelayTarget(ctx, 1)
	require.Error(t, err)
	execSQL(t, s, "UPDATE relay_destinations SET pause_class='transient',paused_until=unixepoch()+60 WHERE profile_id=1")
	_, _, _, err = s.NowPlayingRelayTarget(ctx, 1)
	require.Error(t, err)
	execSQL(t, s, "UPDATE relay_destinations SET paused_until=unixepoch()-1 WHERE profile_id=1")
	_, _, _, err = s.NowPlayingRelayTarget(ctx, 1)
	require.NoError(t, err)
	require.NoError(t, s.DisableProfileRelay(ctx, 1))
	_, _, _, err = s.NowPlayingRelayTarget(ctx, 1)
	require.Error(t, err)
	require.NoError(t, s.SetProfileRelay(ctx, 1, "", ""))
	_, _, _, err = s.NowPlayingRelayTarget(ctx, 1)
	require.Error(t, err)
}
