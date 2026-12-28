// demo-covers writes fictional, generated cover images into an image cache for `make demo`.
// It never reads or downloads any image: every cover is a gradient derived from its UUID.
package main

import (
	"crypto/sha256"
	"fmt"
	"image"
	"image/color"
	"os"
	"path/filepath"

	webp "github.com/SeriousBug/webp-go-pure/std"
	"github.com/google/uuid"
)

// coverSize is the edge of the generated source image; the server derives smaller sizes from it.
const coverSize = 600

// render draws a deterministic two-color diagonal gradient with a disc, derived from the id only.
func render(id uuid.UUID) image.Image {
	sum := sha256.Sum256(id[:])
	from := color.RGBA{60 + sum[0]%150, 60 + sum[1]%150, 60 + sum[2]%150, 255}
	to := color.RGBA{60 + sum[3]%150, 60 + sum[4]%150, 60 + sum[5]%150, 255}
	disc := color.RGBA{240, 240, 240, 255}
	cx, cy := float64(80+int(sum[6])%440), float64(80+int(sum[7])%440)
	radius := float64(60 + int(sum[8])%120)
	img := image.NewRGBA(image.Rect(0, 0, coverSize, coverSize))
	for y := range coverSize {
		for x := range coverSize {
			if dx, dy := float64(x)-cx, float64(y)-cy; dx*dx+dy*dy < radius*radius {
				img.SetRGBA(x, y, disc)
				continue
			}
			t := float64(x+y) / float64(2*coverSize)
			mix := func(a, b uint8) uint8 { return uint8(float64(a)*(1-t) + float64(b)*t) }
			img.SetRGBA(x, y, color.RGBA{mix(from.R, to.R), mix(from.G, to.G), mix(from.B, to.B), 255})
		}
	}
	return img
}

// write stores the cover where the image cache expects a source image: <dir>/<xx>/<uuid>/source.webp.
func write(cacheDir string, id uuid.UUID) error {
	encoded, err := webp.EncodeBytes(render(id), &webp.Options{Quality: 80, Effort: -1})
	if err != nil {
		return err
	}
	folder := filepath.Join(cacheDir, id.String()[:2], id.String())
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(folder, "source.webp"), encoded, 0o600)
}

func main() {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "usage: demo-covers <image_cache dir> <uuid>...")
		os.Exit(2)
	}
	for _, raw := range os.Args[2:] {
		id, err := uuid.Parse(raw)
		if err == nil {
			err = write(os.Args[1], id)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "demo-covers:", err)
			os.Exit(1)
		}
	}
}
