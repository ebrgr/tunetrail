package catalog

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/google/uuid"
)

type associationStore037 struct {
	db.ImageStore
	mu      sync.Mutex
	managed map[uuid.UUID]bool
	checked map[uuid.UUID]int
}

// ImageHasAssociation keeps unrelated test files outside the collector's scope.
func (s *associationStore037) ImageHasAssociation(_ context.Context, id uuid.UUID) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.checked[id]++
	associated, managed := s.managed[id]
	if !managed {
		return true, nil
	}
	return associated, nil
}

// png037 creates a fictional image for loopback providers.
func png037(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 8, 8))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// TestHistoricalRaceWithoutReservation037 demonstrates the original vulnerable ordering.
func TestHistoricalRaceWithoutReservation037(t *testing.T) {
	ctx := context.Background()
	id := uuid.New()
	t.Cleanup(func() { _ = TestCache.DeleteImage(id) })
	store := &associationStore037{managed: map[uuid.UUID]bool{id: false}, checked: make(map[uuid.UUID]int)}
	data := png037(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(data) }))
	defer server.Close()
	if err := TestCache.DownloadImageContext(ctx, id, server.URL); err != nil {
		t.Fatal(err)
	}
	path := TestCache.BuildImagePath(id, imagecache.ImageSizeSource)
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	if err := PruneOrphanedImages(ctx, store, TestCache); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("historical sequence should lose the unassociated file: %v", err)
	}
}

// TestCanceledCollectorWait037 exits without waiting for a held publication gate.
func TestCanceledCollectorWait037(t *testing.T) {
	unlock := TestCache.LockPublication()
	defer unlock()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- PruneOrphanedImages(ctx, &associationStore037{managed: map[uuid.UUID]bool{}, checked: map[uuid.UUID]int{}}, TestCache)
	}()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("collector wait did not cancel")
	}
}
