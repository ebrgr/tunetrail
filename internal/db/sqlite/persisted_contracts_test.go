package sqlite

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/enrichment"
	"github.com/ebrgr/tunetrail/internal/relay"
	relaypolicy "github.com/ebrgr/tunetrail/internal/relay/policy"
	"github.com/stretchr/testify/require"
)

// TestPersistedContractValues pins historical strings independently of their package ownership.
func TestPersistedContractValues(t *testing.T) {
	require.Equal(t, []enrichment.Status{"found", "absent", "ambiguous", "disabled", "failed"}, []enrichment.Status{enrichment.Found, enrichment.Absent, enrichment.Ambiguous, enrichment.Disabled, enrichment.Failed})
	require.Equal(t, []enrichment.Chain{"identity", "metadata"}, enrichment.Chains)
	require.Equal(t, []enrichment.Eligibility{"configured", "profile-relay"}, []enrichment.Eligibility{enrichment.EligibleConfigured, enrichment.EligibleProfileRelay})
	require.Equal(t, "https://api.listenbrainz.org/1", enrichment.ListenBrainzBase)
	for _, tc := range []struct {
		actual      enrichment.Descriptor
		id, source  string
		priority    int
		chains      []enrichment.Chain
		eligibility enrichment.Eligibility
	}{
		{enrichment.SubsonicDescriptor, "navidrome-subsonic", "navidrome-subsonic", 100, []enrichment.Chain{"identity", "metadata"}, "configured"},
		{enrichment.MusicBrainzDescriptor, "musicbrainz", "musicbrainz-search", 150, []enrichment.Chain{"identity", "metadata"}, "configured"},
		{enrichment.ListenBrainzDescriptor, "listenbrainz", "listenbrainz-lookup", 200, []enrichment.Chain{"identity"}, "profile-relay"},
	} {
		require.Equal(t, enrichment.Descriptor{ID: tc.id, Source: tc.source, Priority: tc.priority, Chains: tc.chains, Eligibility: tc.eligibility, Commercial: false}, tc.actual)
	}
	require.Equal(t, []relay.Class{"success", "bad_request", "auth", "redirect", "route", "rate_limited", "server", "transient", "tls", "policy_blocked", "config_invalid"}, []relay.Class{relay.Success, relay.BadRequest, relay.Auth, relay.Redirect, relay.Route, relay.RateLimited, relay.Server, relay.Transient, relay.TLS, relay.PolicyBlocked, relay.ConfigInvalid})
}

// TestPersistedRequestJSON excludes runtime evidence from cache keys and stored snapshots.
func TestPersistedRequestJSON(t *testing.T) {
	req := enrichment.Request{ProfileID: 7, Chain: enrichment.ChainMetadata, MetadataPresent: true, MetadataTargets: []enrichment.MetadataTarget{{Name: "target"}}, Credential: "private", Generation: 9, Recording: true, Artists: []string{"artist"}, BypassCache: true, Prior: []enrichment.Declaration{{Value: "prior"}}}
	data, err := json.Marshal(req)
	require.NoError(t, err)
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &fields))
	require.Len(t, fields, 2)
	require.JSONEq(t, "7", string(fields["ProfileID"]))
	require.Contains(t, fields, "Snapshot")
}

// TestPersistedInstanceKeys uses SHA-256 goldens computed with Python hashlib, not InstanceKey.
func TestPersistedInstanceKeys(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"https://musicbrainz.org", "1e79d44e0cb235a363d1db6e387ae2b4ed36dcd86cb1c8e88a3adfe0df8790c9"},
		{"https://user:password@musicbrainz.org/?query=private#fragment", "1e79d44e0cb235a363d1db6e387ae2b4ed36dcd86cb1c8e88a3adfe0df8790c9"},
		{"https://musicbrainz.org/ws/2/", "a8306c5358cfec8af2361262c9efe2d86d84f2ce50464186daf12b959cd4be75"},
		{"opaque-key", "opaque-key"}, {"%invalid", "%invalid"},
	} {
		require.Equal(t, tc.want, enrichment.InstanceKey(tc.raw))
	}
}

// TestRelayContractErrors pins error identity and the public unwrapping contract.
func TestRelayContractErrors(t *testing.T) {
	_, _, err := relay.Normalize("invalid", "token")
	require.ErrorIs(t, err, db.ErrInvalidInput)
	validation := &relay.ValidationError{Class: relay.ConfigInvalid}
	joined := errors.Join(relay.ErrConfigInvalid, validation)
	require.ErrorIs(t, joined, relay.ErrConfigInvalid)
	require.ErrorIs(t, joined, relay.ErrUpstream)
	var got *relay.ValidationError
	require.ErrorAs(t, joined, &got)
	require.Same(t, validation, got)
	require.NotErrorIs(t, joined, relay.ErrSourceInvalid)
	require.Same(t, relaypolicy.ErrConfigInvalid, relay.ErrConfigInvalid)
	require.Same(t, relaypolicy.ErrSourceInvalid, relay.ErrSourceInvalid)
	require.Same(t, relaypolicy.ErrUpstream, relay.ErrUpstream)
	var compatible *relay.ValidationError
	require.ErrorAs(t, &relaypolicy.ValidationError{Class: relaypolicy.Auth}, &compatible)
}

// TestPersistedRelayEvidence exercises the actual writer and pause code, including compound classes.
func TestPersistedRelayEvidence(t *testing.T) {
	for _, tc := range []struct {
		class           relay.Class
		status          int
		diagnostic      relay.Diagnostic
		pause, evidence string
	}{
		{relay.BadRequest, 400, relay.Diagnostic{}, "", `{"class":"bad_request","status":400,"reason":"item_rejected"}`},
		{relay.PolicyBlocked, 0, relay.Diagnostic{Code: "private_address", Category: "rfc1918"}, "policy_blocked:private_address:rfc1918", `{"class":"policy_blocked","status":0,"diagnostic":"private_address","range_category":"rfc1918"}`},
		{relay.Server, 503, relay.Diagnostic{}, "server", `{"class":"server","status":503}`},
	} {
		t.Run(string(tc.class), func(t *testing.T) {
			s, _ := relayStoreFixture(t)
			now := time.Now().UTC().Truncate(time.Second)
			relayReceipt(t, s, 1, "contract", now)
			resolveOccurrenceFixture(t, s, nil)
			batch, err := s.ClaimRelayBatch(t.Context(), now.Add(time.Minute))
			require.NoError(t, err)
			require.Len(t, batch.Items, 1)
			finished, err := s.FinishRelayBatch(t.Context(), batch, batch.Items, relay.Result{Class: tc.class, Status: tc.status, Diagnostic: tc.diagnostic}, now.Add(time.Minute), true)
			require.NoError(t, err)
			require.True(t, finished)
			var evidence, pause string
			require.NoError(t, s.db.QueryRow("SELECT result FROM outbox WHERE profile_id=1 AND id=?", batch.Items[0].ID).Scan(&evidence))
			require.JSONEq(t, tc.evidence, evidence)
			require.NoError(t, s.db.QueryRow("SELECT coalesce(pause_class,'') FROM relay_destinations WHERE profile_id=1").Scan(&pause))
			require.Equal(t, tc.pause, pause)
		})
	}
}
