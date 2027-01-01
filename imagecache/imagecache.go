// Package imagecache handles the downloading and cacheing of images.
package imagecache

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ebrgr/tunetrail/internal/imagefetch"
	"github.com/ebrgr/tunetrail/internal/imagepipeline"
	"github.com/ebrgr/tunetrail/internal/imagework"
	"github.com/google/uuid"
)

// Cache is one image folder together with the state that guards it (#158). The engine creates a
// single value and hands it to every package that saves or reads covers, so all of them use the
// same folder and the same publication gate. The package keeps no folder of its own: a nil Cache
// is a wiring mistake and panics on first use instead of writing somewhere else.
type Cache struct {
	dir       string
	userAgent string
	// gate coordinates cache publication with orphan collection.
	gate chan struct{}
	// reservations is accessed only while gate is held.
	reservations map[uuid.UUID]int
	resize       *imagework.Group
}

// New returns the cache stored in the image_cache folder of configDir. Nothing is created on
// disk until the first image is saved.
func New(configDir string) *Cache {
	return NewWithUserAgent(configDir, "")
}

// NewWithUserAgent sets the public client identification for cache downloads.
func NewWithUserAgent(configDir, userAgent string) *Cache {
	return &Cache{
		dir:          filepath.Join(configDir, ImageCacheDir),
		userAgent:    userAgent,
		gate:         make(chan struct{}, 1),
		reservations: make(map[uuid.UUID]int),
		resize:       imagework.New(5, 30*time.Second),
	}
}

// Dir returns the folder that holds the images.
func (c *Cache) Dir() string { return c.dir }

// LockPublication coordinates cache publication with orphan collection.
func (c *Cache) LockPublication() func() {
	unlock, _ := c.LockPublicationContext(context.Background())
	return unlock
}

// LockPublicationContext allows a canceled publication or collection to leave the queue.
func (c *Cache) LockPublicationContext(ctx context.Context) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case c.gate <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-c.gate
			return nil, err
		}
		return func() { <-c.gate }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// ReservePublication protects an in-flight automatic image without holding the
// publication gate during download or database work. Release is idempotent.
func (c *Cache) ReservePublication(ctx context.Context, id uuid.UUID) (func(), error) {
	if id == uuid.Nil {
		return nil, errors.New("cannot reserve a nil image ID")
	}
	unlock, err := c.LockPublicationContext(ctx)
	if err != nil {
		return nil, err
	}
	c.reservations[id]++
	unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			unlock := c.LockPublication()
			defer unlock()
			c.reservations[id]--
			if c.reservations[id] == 0 {
				delete(c.reservations, id)
			}
		})
	}, nil
}

// PublicationReservedLocked must be called while holding LockPublication.
func (c *Cache) PublicationReservedLocked(id uuid.UUID) bool { return c.reservations[id] > 0 }

type ImageSize string

const (
	ImageSizeXS     ImageSize = "64x64"
	ImageSizeSmall  ImageSize = "128x128"
	ImageSizeMedium ImageSize = "300x300"
	ImageSizeLarge  ImageSize = "640x640"
	ImageSizeXL     ImageSize = "1000x1000"
	ImageSizeSource ImageSize = "source"

	ImageCacheDir = "image_cache"
)

func (s ImageSize) Width() int {
	switch s {
	case ImageSizeXS:
		return 64
	case ImageSizeSmall:
		return 128
	case ImageSizeMedium:
		return 300
	case ImageSizeLarge:
		return 640
	case ImageSizeXL:
		return 1000
	case ImageSizeSource:
		return 1200
	default:
		return 0
	}
}

func (s ImageSize) String() string {
	return string(s)
}

// DownloadImage downloads an image from the given URL, then saves it to the cache at source quality.
func (c *Cache) DownloadImage(imgid uuid.UUID, url string) error {
	return c.DownloadImageContext(context.Background(), imgid, url)
}

// DownloadImageContext bounds network I/O and observes request cancellation.
func (c *Cache) DownloadImageContext(ctx context.Context, imgid uuid.UUID, url string) error {
	data, err := imagefetch.Download(ctx, url, c.userAgent)
	if err != nil {
		return fmt.Errorf("DownloadImage: %w", err)
	}
	// The pipeline validates format and dimensions before decoding.
	if err := c.compressAndSaveImageContext(ctx, imgid, ImageSizeSource, bytes.NewReader(data)); err != nil {
		return fmt.Errorf("DownloadImage: %w", err)
	}
	return nil
}

// SaveImage saves the image at source quality to the cache.
func (c *Cache) SaveImage(imgid uuid.UUID, image io.Reader) error {
	return c.SaveImageContext(context.Background(), imgid, image)
}

// SaveImageContext observes cancellation while waiting for processing capacity.
func (c *Cache) SaveImageContext(ctx context.Context, imgid uuid.UUID, image io.Reader) error {
	return c.compressAndSaveImageContext(ctx, imgid, ImageSizeSource, image)
}

type ImageInfo struct {
	Path string
	Mime string
}

// GetImage takes the UUID image id and image filename e.g. "128x128.webp" and returns the path and mime type of the
// image in the cache. If the image does not exist in the cache in either the desired or source sizes,
// returns a fs.ErrNotExist error.
func (c *Cache) GetImage(imgid uuid.UUID, image string) (*ImageInfo, error) {
	return c.GetImageContext(context.Background(), imgid, image)
}

// GetImageContext shares regeneration and opens the source only inside singleflight.
func (c *Cache) GetImageContext(ctx context.Context, imgid uuid.UUID, image string) (*ImageInfo, error) {
	imageSize, err := ParseImageSize(strings.Split(image, ".")[0])
	if err != nil {
		return nil, errors.New("GetImage: failed to parse image size")
	}
	desired := c.BuildImagePath(imgid, imageSize)
	if _, err = os.Stat(desired); errors.Is(err, fs.ErrNotExist) {
		key := imgid.String() + "/" + imageSize.String()
		err = c.resize.Do(ctx, key, func(workCtx context.Context) error {
			// Another request may have published the derivative while we waited.
			if _, err := os.Stat(desired); err == nil {
				return nil
			} else if !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			source, err := os.Open(c.BuildImagePath(imgid, ImageSizeSource))
			if err != nil {
				return fmt.Errorf("GetImage: failed to open source: %w", err)
			}
			defer source.Close()
			return c.compressAndSaveImageContext(workCtx, imgid, imageSize, source)
		})
		if err != nil {
			return nil, fmt.Errorf("GetImage: failed to cache image: %w", err)
		}
	} else if err != nil {
		return nil, fmt.Errorf("GetImage: failed to access image: %w", err)
	}
	return &ImageInfo{Path: desired, Mime: "image/webp"}, nil
}

// Returns the ImageSize from a filename such as "1000x1000.webp", or an error if the size cannot be parsed.
func ParseImageSize(s string) (ImageSize, error) {
	s = strings.Split(s, ".")[0]
	switch ImageSize(s) {
	case ImageSizeXS, ImageSizeSmall, ImageSizeMedium, ImageSizeLarge, ImageSizeXL:
		return ImageSize(s), nil
	default:
		return "", fmt.Errorf("ParseImageSize: invalid image size %q", s)
	}
}

// compressAndSaveImageContext transforms before publishing any cache entry.
func (c *Cache) compressAndSaveImageContext(ctx context.Context, imgid uuid.UUID, size ImageSize, input io.Reader) error {
	px := size.Width()
	if px == 0 {
		return imagepipeline.ErrSize
	}
	if size == ImageSizeSource {
		px = 0
	}
	encoded, average, err := imagepipeline.TransformWithColor(ctx, input, px)
	if err != nil {
		return fmt.Errorf("compress image: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := c.saveImageContext(ctx, imgid, size, bytes.NewReader(encoded)); err != nil {
		return fmt.Errorf("save image: %w", err)
	}
	// Source color belongs to the same immutable image ID as its derivatives.
	if size == ImageSizeSource {
		// The image is back, so an earlier dead address no longer describes it (#18).
		_ = os.Remove(c.gonePath(imgid))
		if err := c.saveColor(ctx, imgid, average); err != nil {
			return err
		}
	}
	return nil
}

// saveImage atomically publishes a complete image without exposing partial writes.
func (c *Cache) saveImage(imgid uuid.UUID, size ImageSize, data io.Reader) error {
	return c.saveImageContext(context.Background(), imgid, size, data)
}

// saveImageContext checks cancellation again before the atomic rename.
func (c *Cache) saveImageContext(ctx context.Context, imgid uuid.UUID, size ImageSize, data io.Reader) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	imagePath := c.BuildImagePath(imgid, size)

	// Ensure the cache directory exists; new folders are private and existing ones keep their mode (#91).
	err := os.MkdirAll(path.Dir(imagePath), 0700)
	if err != nil {
		return fmt.Errorf("saveImage: failed to create full image cache directory: %w", err)
	}

	// Create a file in the cache directory
	file, err := os.CreateTemp(path.Dir(imagePath), ".image-*")
	if err != nil {
		return fmt.Errorf("saveImage: failed to create image file: %w", err)
	}
	temporary := file.Name()
	defer os.Remove(temporary)
	defer file.Close()

	// Save the image to the file
	_, err = io.Copy(file, data)
	if err != nil {
		return fmt.Errorf("saveImage: failed to save image: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("saveImage: close image: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Rename(temporary, imagePath); err != nil {
		return fmt.Errorf("saveImage: publish image: %w", err)
	}

	return nil
}

func (c *Cache) DeleteImage(filename uuid.UUID) error {

	err := os.RemoveAll(filepath.Dir(c.BuildImagePath(filename, ImageSizeSource)))
	if err != nil {
		return fmt.Errorf("DeleteImage: %w", err)
	}

	return nil
}

func (c *Cache) BuildImagePath(imageid uuid.UUID, size ImageSize) string {
	return filepath.Join(c.dir, imageid.String()[:2], imageid.String(), string(size)+".webp")
}

func (c *Cache) ForEachCachedImageID(foreach func(imageID uuid.UUID)) error {
	cacheDir := c.dir
	prefixDirs, err := os.ReadDir(cacheDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("ForEachCachedImage: reading cache dir: %w", err)
	}

	for _, prefixEntry := range prefixDirs {
		if !prefixEntry.IsDir() {
			continue
		}
		prefixPath := filepath.Join(cacheDir, prefixEntry.Name())

		uuidDirs, err := os.ReadDir(prefixPath)
		if err != nil {
			return fmt.Errorf("ForEachCachedImage: reading prefix dir %s: %w", prefixEntry.Name(), err)
		}

		for _, uuidEntry := range uuidDirs {
			if !uuidEntry.IsDir() {
				continue
			}
			uuidStr := uuidEntry.Name()
			imgid, err := uuid.Parse(uuidStr)
			if err != nil {
				// non-uuid filaname -> ignore
				continue
			}
			foreach(imgid)
		}
	}
	return nil
}
