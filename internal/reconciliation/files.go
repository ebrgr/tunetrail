// Package reconciliation owns private ListenBrainz snapshots and remembered exclusions.
package reconciliation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const MaxStateBytes = 128 << 20

// WithProfile serializes files, confirmation and profile deletion across processes.
// The stable lock lives outside the removable profile directory.
func WithProfile(ctx context.Context, root string, profile int32, fn func(string) error) error {
	if root == "" || profile <= 0 {
		return errors.New("invalid reconciliation storage")
	}
	// The configured root must already exist; never recreate an obsolete configuration directory.
	info, err := os.Stat(root)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("invalid reconciliation root")
	}
	dir := filepath.Join(root, "reconciliation")
	if err := privateDir(dir); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(dir, strconv.Itoa(int(profile))+".lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600) //nolint:gosec // a numeric profile ID inside the data folder
	if err != nil {
		return err
	}
	defer lock.Close()
	for {
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return err
		}
		timer := time.NewTimer(25 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN) //nolint:errcheck // closing the file also releases this process's lock
	if err := ctx.Err(); err != nil {
		return err
	}
	profileDir := filepath.Join(dir, strconv.Itoa(int(profile)))
	if info, err := os.Lstat(profileDir); err == nil {
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("unsafe reconciliation profile")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// No other owner can have a live temporary file while this profile lock is held.
	entries, err := os.ReadDir(profileDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".download-") || strings.HasPrefix(entry.Name(), ".pending-") {
			if err := os.Remove(filepath.Join(profileDir, entry.Name())); err != nil {
				return err
			}
		}
	}
	return fn(profileDir)
}

// privateDir refuses symlinks and preserves owner-only access to history and choices.
func privateDir(dir string) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("unsafe reconciliation directory")
	}
	return os.Chmod(dir, 0700) //nolint:gosec // a folder needs the execute bit; only the owner has access
}

// ReadJSON refuses oversized or linked state; a missing file is the only empty-state case.
func ReadJSON(path string, value any) error {
	f, err := openState(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return readJSONFile(f, value)
}

// openState opens private state without following a link.
func openState(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) //nolint:gosec // constant or hashed names in the private profile folder
}

// readJSONFile validates and decodes an already opened state file.
func readJSONFile(f *os.File, value any) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > MaxStateBytes {
		return errors.New("invalid reconciliation state")
	}
	dec := json.NewDecoder(io.LimitReader(f, MaxStateBytes+1))
	dec.DisallowUnknownFields()
	if err := dec.Decode(value); err != nil {
		return fmt.Errorf("read reconciliation state: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("invalid trailing reconciliation state")
	}
	return nil
}

// WriteJSON publishes a bounded private file only after its contents reach durable storage.
func WriteJSON(path string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if len(data) > MaxStateBytes {
		return errors.New("reconciliation state too large")
	}
	if err := privateDir(filepath.Dir(path)); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".pending-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // Published files have a different name.
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// RemoveProfile serializes account deletion with jobs and removes every account's remembered choices.
func RemoveProfile(ctx context.Context, root string, profile int32, deleteProfile func() error) error {
	if root == "" {
		return deleteProfile()
	}
	if _, err := os.Stat(root); errors.Is(err, os.ErrNotExist) {
		return deleteProfile()
	} else if err != nil {
		return err
	}
	return WithProfile(ctx, root, profile, func(dir string) error {
		if err := deleteProfile(); err != nil {
			return err
		}
		return os.RemoveAll(dir)
	})
}
