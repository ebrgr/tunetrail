package admin

import (
	"context"
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/memkv"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type cacheMutationStore struct{ replacement int32 }

// GetUserBySession supplies an authenticated actor for the isolated cache test.
func (s cacheMutationStore) GetUserBySession(context.Context, uuid.UUID) (*models.User, error) {
	return &models.User{ID: 1, Role: models.UserRoleAdmin, Status: "active"}, nil
}

// PreviewCatalogMutation satisfies the review interface without performing I/O.
func (s cacheMutationStore) PreviewCatalogMutation(_ context.Context, p db.CatalogPlan) (db.CatalogPlan, error) {
	return p, nil
}

// ApplyCatalogMutation simulates a new playback update during the transaction.
func (s cacheMutationStore) ApplyCatalogMutation(context.Context, db.CatalogPlan) error {
	memkv.Store.Set("now-playing:19001", listening.NowPlayingEntry{TrackID: s.replacement})
	return nil
}

// ListListeningProfiles returns two isolated profiles for cache invalidation.
func (s cacheMutationStore) ListListeningProfiles(context.Context) ([]models.ListeningProfile, error) {
	return []models.ListeningProfile{{ID: 19001}, {ID: 19002}}, nil
}

// TestCatalogMutationKeepsNewPlayback protects even a replacement with the same track ID.
func TestCatalogMutationKeepsNewPlayback(t *testing.T) {
	for _, replacement := range []int32{7, 8} {
		memkv.Store.Set("now-playing:19001", listening.NowPlayingEntry{TrackID: 7})
		memkv.Store.Set("now-playing:19002", listening.NowPlayingEntry{TrackID: 9})
		plan := db.CatalogPlan{Kind: "track", Action: "merge", From: 7, To: 8, AffectedTrackIDs: []int32{7}}
		require.NoError(t, ApplyCatalogMutation(context.Background(), cacheMutationStore{replacement}, &models.User{ID: 1, Status: "active", Role: models.UserRoleAdmin, SessionID: uuid.New()}, plan))
		first, ok := memkv.Store.Get("now-playing:19001")
		require.True(t, ok)
		require.Equal(t, listening.NowPlayingEntry{TrackID: replacement}, first)
		second, ok := memkv.Store.Get("now-playing:19002")
		require.True(t, ok)
		require.Equal(t, listening.NowPlayingEntry{TrackID: 9}, second)
	}
	memkv.Store.Delete("now-playing:19001")
	memkv.Store.Delete("now-playing:19002")
}
