package engine

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/catalog"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/imagepipeline"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type pausedAvatarStore struct {
	admin.AvatarStore
	staged chan string
	resume chan struct{}
}

func (s pausedAvatarStore) SetProfileAvatar(ctx context.Context, id int32, img, icon, color *string) error {
	if img != nil {
		s.staged <- *img
		<-s.resume
	}
	return s.AvatarStore.SetProfileAvatar(ctx, id, img, icon, color)
}

type failingImageStore struct{ db.ImageStore }

func (s failingImageStore) ImageHasAssociation(context.Context, uuid.UUID) (bool, error) {
	return false, errors.New("injected")
}
func TestAvatarPublicationAndCollectorSafety(t *testing.T) {
	a := newProfileTestApp(t)
	ctx := context.Background()
	user, err := sessionUser160(a)
	require.NoError(t, err)
	var data bytes.Buffer
	require.NoError(t, png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 8, 8))))
	store := pausedAvatarStore{a.store, make(chan string, 1), make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		_, e := admin.SetAvatar(ctx, store, TestImageCache(), user, 2, "second", "", bytes.NewReader(data.Bytes()), nil)
		done <- e
	}()
	var img string
	select {
	case img = <-store.staged:
	case <-time.After(5 * time.Second):
		t.Fatal("avatar not staged")
	}
	id := uuid.MustParse(img)
	path := TestImageCache().BuildImagePath(id, imagecache.ImageSizeSource)
	require.FileExists(t, path)
	pruned := make(chan error, 1)
	go func() { pruned <- catalog.PruneOrphanedImages(ctx, a.store, TestImageCache()) }()
	select {
	case <-pruned: //nolint:errcheck // any result this early is the failure
		t.Fatal("collector ran while avatar was being published")
	case <-time.After(50 * time.Millisecond):
	}
	close(store.resume)
	require.NoError(t, <-done)
	require.NoError(t, <-pruned)
	require.FileExists(t, path)
	// A database error must leave potentially associated images untouched.
	other := uuid.New()
	otherPath := TestImageCache().BuildImagePath(other, imagecache.ImageSizeSource)
	require.NoError(t, os.MkdirAll(filepath.Dir(otherPath), 0755))
	require.NoError(t, os.WriteFile(otherPath, []byte("fixture"), 0600))
	t.Cleanup(func() { _ = TestImageCache().DeleteImage(other) })
	require.Error(t, catalog.PruneOrphanedImages(ctx, failingImageStore{a.store}, TestImageCache()))
	require.FileExists(t, otherPath)
}

// TestUnsupportedAvatar033 preserves the previous profile when the image is rejected.
func TestUnsupportedAvatar033(t *testing.T) {
	a := newProfileTestApp(t)
	ctx := context.Background()
	user, err := sessionUser160(a)
	require.NoError(t, err)
	before, err := a.store.GetListeningProfileByID(ctx, 2)
	require.NoError(t, err)
	_, err = admin.SetAvatar(ctx, a.store, TestImageCache(), user, 2, "second", "", bytes.NewReader([]byte("GIF89a\x01\x00\x01\x00\x00\x00\x00")), nil)
	require.ErrorIs(t, err, imagepipeline.ErrFormat)
	after, err := a.store.GetListeningProfileByID(ctx, 2)
	require.NoError(t, err)
	require.Equal(t, before.AvatarImageID, after.AvatarImageID)
}
