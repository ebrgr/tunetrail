package card

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"sync"
	"testing"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/google/uuid"
)

// TestCachedCover099 reads covers from the local cache only: no download, nil when absent.
func TestCachedCover099(t *testing.T) {
	cache := imagecache.New(t.TempDir())
	// covers is the reader that the pages hand to Render (#158).
	covers := func(ctx context.Context, id uuid.UUID, size int) (image.Image, error) {
		return CachedCover(ctx, cache, id, size)
	}
	src := image.NewRGBA(image.Rect(0, 0, 800, 800))
	draw.Draw(src, src.Bounds(), image.NewUniform(color.RGBA{200, 40, 40, 255}), image.Point{}, draw.Src)
	var data bytes.Buffer
	if err := png.Encode(&data, src); err != nil {
		t.Fatal(err)
	}
	id := uuid.New()
	if err := cache.SaveImage(id, &data); err != nil {
		t.Fatal(err)
	}
	for size, want := range map[int]int{136: 300, 380: 640} {
		img, err := covers(context.Background(), id, size)
		if err != nil || img == nil || img.Bounds().Dx() != want {
			t.Fatalf("size %d: %v %v", size, img, err)
		}
	}
	if img, err := covers(context.Background(), uuid.New(), 136); img != nil || err != nil {
		t.Fatal("a missing cover must use the placeholder", err)
	}

	// The share page asks for three cards at once, with real covers going through the
	// image pipeline: all succeed and give the same bytes as a rendering done alone.
	fonts := testFonts(t)
	spec := sample(KindMonth, Feed, yuu)
	for i := range spec.Items {
		spec.Items[i].Cover = id
	}
	gate := NewGate(MaxActive, MaxWaiting, Timeout, MaxOutput)
	one := func() ([]byte, error) {
		return gate.Do(context.Background(), func(ctx context.Context, w io.Writer) error {
			return Render(ctx, w, spec, fonts, covers)
		})
	}
	alone, err := one()
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			if got, err := one(); err != nil || !bytes.Equal(got, alone) {
				t.Error("concurrent card differs or failed", err)
			}
		})
	}
	// A pipeline held by other image work is waited for, not turned into a failure.
	var other sync.WaitGroup
	for range 4 {
		other.Go(func() { _, _ = covers(context.Background(), id, 380) })
	}
	other.Wait()
	wg.Wait()
}
