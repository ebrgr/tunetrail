package importer

import (
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"strings"

	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/google/uuid"
)

// MaxUploadBytes bounds an HTTP import upload, including multipart overhead.
// A 250,000-listen TuneTrail archive fits comfortably (ISSUE-245).
const MaxUploadBytes int64 = 512 << 20

// Result distinguishes newly stored listens from duplicates and skipped entries.
type Result struct {
	IgnoredMBIDConflicts                             int  `json:",omitempty"`
	RejectedOversizedItems                           int  `json:",omitempty"`
	TruncatedFields                                  int  `json:",omitempty"`
	IgnoredAliasLimit                                int  `json:",omitempty"`
	IgnoredAliasConflicts                            int  `json:",omitempty"`
	Active                                           bool `json:",omitempty"`
	Processed, Imported, Duplicates, Ignored, Errors int
	Pending                                          int // Active receipts awaiting a decision, or shadow reviews in legacy mode.
	// Per-reason counters for rows refused before admission (ISSUE-297). Each is
	// also part of Ignored. The "oversized" reason is RejectedOversizedItems.
	InvalidJSON   int `json:",omitempty"`
	MissingArtist int `json:",omitempty"`
	MissingTitle  int `json:",omitempty"`
	BadDate       int `json:",omitempty"`
	OutsideWindow int `json:",omitempty"`
	NotTrackDone  int `json:",omitempty"`
	// admitted counts every receipt handed back by admission, whatever its state.
	admitted int
}

// Reasons for refusing a row before admission.
type ignoreReason int

const (
	reasonInvalidJSON ignoreReason = iota
	reasonMissingArtist
	reasonMissingTitle
	reasonBadDate
	reasonOutsideWindow
	reasonNotTrackDone
)

// WithResult attaches a fresh Result so folder and startup imports can report counters (ISSUE-297).
func WithResult(ctx context.Context) (context.Context, *Result) {
	result := new(Result)
	return context.WithValue(ctx, resultKey{}, result), result
}

// admittedCount reports how many rows reached receipt admission in this import.
func admittedCount(ctx context.Context) int {
	if r, ok := ctx.Value(resultKey{}).(*Result); ok {
		return r.admitted
	}
	return 0
}

// ReasonSummary lists the non-zero refusal counters, e.g. "not_trackdone=3, bad_date=1".
func (r Result) ReasonSummary() string {
	var parts []string
	for _, reason := range []struct {
		name  string
		count int
	}{{"invalid_json", r.InvalidJSON}, {"missing_artist", r.MissingArtist}, {"missing_title", r.MissingTitle}, {"bad_date", r.BadDate},
		{"outside_window", r.OutsideWindow}, {"not_trackdone", r.NotTrackDone}, {"oversized", r.RejectedOversizedItems}} {
		if reason.count > 0 {
			parts = append(parts, fmt.Sprintf("%s=%d", reason.name, reason.count))
		}
	}
	return strings.Join(parts, ", ")
}

type resultKey struct{}

// seen advances the absolute file ordinal before validation or filtering.
func seen(ctx context.Context) {
	if shadow, ok := ctx.Value(shadowKey{}).(*fileShadow); ok {
		shadow.ordinal++
	}
	if r, ok := ctx.Value(resultKey{}).(*Result); ok {
		r.Processed++
	}
}

// ignored counts a refused row under Ignored and under its specific reason.
func ignored(ctx context.Context, reason ignoreReason) {
	r, ok := ctx.Value(resultKey{}).(*Result)
	if !ok {
		return
	}
	r.Ignored++
	switch reason {
	case reasonInvalidJSON:
		r.InvalidJSON++
	case reasonMissingArtist:
		r.MissingArtist++
	case reasonMissingTitle:
		r.MissingTitle++
	case reasonBadDate:
		r.BadDate++
	case reasonOutsideWindow:
		r.OutsideWindow++
	case reasonNotTrackDone:
		r.NotTrackDone++
	}
}

type UploadStore interface {
	Store
}
type countingStore struct {
	UploadStore
	result *Result
}

// RestoreArchive forwards the atomic restore and counts idempotent events.
func (s countingStore) RestoreArchive(ctx context.Context, profile int32, items []*db.ExportItem) (int, error) {
	store, ok := s.UploadStore.(archiveRestorer)
	if !ok {
		return 0, fmt.Errorf("archive restore is unavailable")
	}
	count, err := store.RestoreArchive(ctx, profile, items)
	if err == nil {
		s.result.Imported += count
		s.result.Duplicates += len(items) - count
	}
	return count, err
}

var suffixes = map[string]string{"tunetrail": "tunetrail.json", "koito": "koito.json", "spotify": "Streaming_History_Audio.json", "maloja": "maloja.json", "lastfm": "recenttracks.json", "listenbrainz": "listenbrainz.zip"}

// Upload executes synchronously against the selected profile; staged files are never boot inputs.
func Upload(ctx context.Context, store UploadStore, mbzc mbz.MusicBrainzCaller, profileID int32, format, stagedPath string) (result Result, err error) {
	suffix, ok := suffixes[format]
	if !ok || profileID <= 0 || stagedPath == "" {
		result.Errors++
		return result, db.ErrInvalidInput
	}
	source, e := os.Open(stagedPath) //nolint:gosec // the temporary file that the form parser created
	if e != nil {
		result.Errors++
		return result, e
	}
	defer source.Close()
	dir := path.Join(cfg.ConfigDir(), "import_staging")
	if e = os.MkdirAll(dir, 0700); e != nil {
		result.Errors++
		return result, e
	}
	info, e := os.Lstat(dir)
	if e != nil || !info.IsDir() {
		result.Errors++
		return result, fmt.Errorf("invalid staging directory")
	}
	stage, e := os.CreateTemp(dir, "upload-*")
	if e != nil {
		result.Errors++
		return result, e
	}
	stagePath := stage.Name()
	defer os.Remove(stagePath)
	_, e = io.Copy(stage, &contextReader{ctx: ctx, reader: io.LimitReader(source, MaxUploadBytes+1)})
	info, statErr := stage.Stat()
	closeErr := stage.Close()
	if e != nil {
		result.Errors++
		return result, e
	}
	if statErr != nil {
		result.Errors++
		return result, statErr
	}
	if closeErr != nil {
		result.Errors++
		return result, closeErr
	}
	if info.Size() > MaxUploadBytes {
		result.Errors++
		return result, db.ErrInvalidInput
	}
	filename := path.Join(fmt.Sprint(profileID), uuid.NewString()+"-"+suffix)
	ctx = db.WithProfile(WithUploadSource(context.WithValue(ctx, resultKey{}, &result), stagePath), profileID)
	tracked := countingStore{store, &result}
	switch format {
	case "tunetrail", "koito": // same JSON schema (ISSUE-111)
		err = ImportKoitoFile(ctx, tracked, filename)
	case "spotify":
		err = ImportSpotifyFile(ctx, tracked, mbzc, filename)
	case "maloja":
		err = ImportMalojaFile(ctx, tracked, mbzc, filename)
	case "lastfm":
		err = ImportLastFMFile(ctx, tracked, mbzc, filename)
	case "listenbrainz":
		err = ImportListenBrainzExport(ctx, tracked, mbzc, filename)
	}
	if err != nil {
		result.Errors++
	}
	return result, err
}

// SetRecordingFeedback forwards portable preferences through upload accounting.
func (s countingStore) SetRecordingFeedback(ctx context.Context, f db.RecordingFeedback, restore bool) error {
	store, ok := s.UploadStore.(interface {
		SetRecordingFeedback(context.Context, db.RecordingFeedback, bool) error
	})
	if !ok {
		return fmt.Errorf("feedback restore unavailable")
	}
	return store.SetRecordingFeedback(ctx, f, restore)
}
