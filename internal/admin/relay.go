package admin

import (
	"context"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/ebrgr/tunetrail/internal/relay"
)

// Relay returns sensitive values only to the profile owner or an administrator.
func Relay(ctx context.Context, store db.ProfileStore, user *models.User, id int32, slug string) (string, string, error) {
	if _, err := Profile(ctx, store, user, id, slug); err != nil {
		return "", "", err
	}
	return store.GetProfileRelay(ctx, id)
}

// SaveRelay validates the same destination used by both test and forwarding.
func SaveRelay(ctx context.Context, store db.ProfileStore, user *models.User, id int32, slug, raw, token string) error {
	profileMu.Lock()
	defer profileMu.Unlock()
	if _, err := Profile(ctx, store, user, id, slug); err != nil {
		return err
	}
	raw, token, err := relayDraft(ctx, store, id, raw, token)
	if err != nil {
		return err
	}
	return store.SetProfileRelay(ctx, id, raw, token)
}

// RelayStatusStore reads the relay state of an authorized profile. The method is required:
// without it a configured relay would look as if it did not exist (#106).
type RelayStatusStore interface {
	db.ProfileStore
	RelayStatus(context.Context, int32) (relay.Status, error)
}

// RelayStatus reports whether the profile relay is on, off or not configured (ISSUE-268).
func RelayStatus(ctx context.Context, store RelayStatusStore, user *models.User, id int32, slug string) (relay.Status, error) {
	if _, err := Profile(ctx, store, user, id, slug); err != nil {
		return relay.Status{}, err
	}
	return store.RelayStatus(ctx, id)
}

// DisableRelay stops forwarding and keeps the configuration (ISSUE-268).
func DisableRelay(ctx context.Context, store db.ProfileStore, user *models.User, id int32, slug string) error {
	profileMu.Lock()
	defer profileMu.Unlock()
	if _, err := Profile(ctx, store, user, id, slug); err != nil {
		return err
	}
	return store.DisableProfileRelay(ctx, id)
}

// RemoveRelay prevents future submissions from loading the removed configuration.
func RemoveRelay(ctx context.Context, store db.ProfileStore, user *models.User, id int32, slug string) error {
	profileMu.Lock()
	defer profileMu.Unlock()
	if _, err := Profile(ctx, store, user, id, slug); err != nil {
		return err
	}
	return store.SetProfileRelay(ctx, id, "", "")
}

// RelayPolicyStore supplies the network rules of the profile. The method is required, so that a
// test never silently runs under other rules than the delivery (#106).
type RelayPolicyStore interface {
	db.ProfileStore
	RelayNetworkPolicyForProfile(context.Context, int32) (relay.NetworkPolicy, error)
}

// TestRelay probes the typed destination, under the delivery network rules, without saving anything or
// emitting a listening event (ISSUE-268).
func TestRelay(ctx context.Context, store RelayPolicyStore, user *models.User, id int32, slug, raw, token string, client relay.Client) (string, error) {
	if _, err := Profile(ctx, store, user, id, slug); err != nil {
		return "", err
	}
	raw, token, err := relayDraft(ctx, store, id, raw, token)
	if err != nil {
		return "", err
	}
	// A non-nil transport is a test seam and can bypass the policy dialer.
	// Production adapters must leave it nil, and pass only the identification (#163), so DNS and IP checks stay active.
	if client.Transport != nil {
		return client.Test(ctx, raw, token)
	}
	permissions, err := store.RelayNetworkPolicyForProfile(ctx, id)
	if err != nil {
		return "", err
	}
	return relay.NewDeliverer(client.UserAgent, permissions, nil).Test(ctx, raw, token)
}

// relayDraft reuses a saved credential only for the same endpoint.
func relayDraft(ctx context.Context, store db.ProfileStore, id int32, raw, token string) (string, string, error) {
	if token != "" {
		return relay.Normalize(raw, token)
	}
	base, _, err := relay.Normalize(raw, "placeholder")
	if err != nil {
		return "", "", err
	}
	saved, secret, err := store.GetProfileRelay(ctx, id)
	if err != nil {
		return "", "", err
	}
	if base != saved || secret == "" {
		return "", "", db.ErrInvalidInput
	}
	return relay.Normalize(base, secret)
}
