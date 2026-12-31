package images

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/rs/zerolog"
)

// TestRegistryAcceptsNewProvider exercises the same search loops with a new artist-only source.
func TestRegistryAcceptsNewProvider(t *testing.T) {
	var asked []string
	var stopped []string
	r := &Registry{}
	r.Register(Descriptor{Name: "later", ArtistPriority: 30, AlbumPriority: 10}, providerAdapter{
		artist: func(context.Context, ArtistImageOpts) (string, error) {
			t.Error("artist lookup continued after finding a photo")
			return "", nil
		},
		album: func(context.Context, AlbumImageOpts) (string, error) {
			asked = append(asked, "album")
			return "cover", nil
		},
		stop: func() { stopped = append(stopped, "later") },
	})
	r.Register(Descriptor{Name: "new", ArtistPriority: 20}, providerAdapter{
		artist: func(_ context.Context, opts ArtistImageOpts) (string, error) {
			asked = append(asked, opts.Aliases[0])
			return "photo", nil
		},
		stop: func() { stopped = append(stopped, "new") },
	})
	r.Register(Descriptor{Name: "failing", ArtistPriority: 10}, providerAdapter{
		artist: func(context.Context, ArtistImageOpts) (string, error) {
			asked = append(asked, "failed")
			return "", errors.New("fixture failure")
		},
		stop: func() { stopped = append(stopped, "failing") },
	})

	artist, artistErr := r.GetArtistImage(t.Context(), ArtistImageOpts{Aliases: []string{"Alice"}})
	album, albumErr := r.GetAlbumImage(t.Context(), AlbumImageOpts{})
	if artist != "photo" || album != "cover" || artistErr != nil || albumErr != nil {
		t.Fatalf("artist = %q, %v; album = %q, %v", artist, artistErr, album, albumErr)
	}
	if want := []string{"failed", "Alice", "album"}; !slices.Equal(asked, want) {
		t.Errorf("lookups = %v; want %v", asked, want)
	}
	r.Shutdown()
	if want := []string{"later", "new", "failing"}; !slices.Equal(stopped, want) {
		t.Errorf("shutdowns = %v; want %v", stopped, want)
	}
}

// TestNoImageProvidersWarning covers all startup combinations, including Subsonic alone.
func TestNoImageProvidersWarning(t *testing.T) {
	dir := t.TempDir()
	if err := cfg.Load(func(key string) string {
		if key == cfg.CONFIG_DIR_ENV {
			return dir
		}
		return ""
	}, "test"); err != nil {
		t.Fatal(err)
	}
	for mask := range 16 {
		t.Run(strconv.Itoa(mask), func(t *testing.T) {
			opts := ImageSourceOpts{
				EnableCAA: mask&1 != 0, EnableSubsonic: mask&2 != 0,
				EnableLastFM: mask&4 != 0, EnableDeezer: mask&8 != 0,
			}
			r := NewConfiguredRegistry(opts)
			defer r.Shutdown()
			var logs bytes.Buffer
			log := zerolog.New(&logs).Level(zerolog.WarnLevel)
			ctx, cancel := context.WithCancel(logger.NewContext(&log))
			cancel() // No lookup should reach an external server.
			_, _ = r.GetArtistImage(ctx, ArtistImageOpts{})
			_, _ = r.GetAlbumImage(ctx, AlbumImageOpts{})
			for _, check := range []struct {
				operation string
				want      bool
			}{
				{"GetArtistImage", mask&14 == 0},
				{"GetAlbumImage", mask == 0},
			} {
				got := strings.Contains(logs.String(), check.operation+": No image providers are enabled")
				if got != check.want {
					t.Errorf("%+v: warning for %s = %v; want %v", opts, check.operation, got, check.want)
				}
			}
		})
	}
}
