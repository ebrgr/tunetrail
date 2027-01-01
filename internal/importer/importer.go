package importer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"time"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/export"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/utils"
)

// Importer holds what file imports take from the server configuration (#158). The engine fills
// it once and shares it between the startup import and the upload page.
type Importer struct {
	// ConfigDir is the configuration folder. Files are read from its import folder, staged in
	// import_staging and archived in import_complete.
	ConfigDir string
	// Pause is the wait after each item of a Spotify, Maloja, Last.fm or ListenBrainz file; none when zero.
	Pause time.Duration
	// Before and After bound the listens that are imported; a zero time leaves that side open.
	Before, After time.Time
	// Images receives the covers of an image package. It must be the cache the server reads from.
	Images *imagecache.Cache
}

// ErrInvalidFile marks input rejected before or during parsing.
var ErrInvalidFile = errors.New("invalid import file")

// invalidFile marks err as a refused file. The cause stays opaque: a truncated file ends in io.EOF,
// which the readers of this package take for a normal end.
func invalidFile(err error) error {
	return fmt.Errorf("%w: %v", ErrInvalidFile, err) //nolint:errorlint // the cause must not match io.EOF, see above
}

// HTTP uploads are staged outside the boot import directory and explicitly archived on success.
type uploadSourceKey struct{}

func WithUploadSource(ctx context.Context, filename string) context.Context {
	return context.WithValue(ctx, uploadSourceKey{}, filename)
}
func (im *Importer) importPath(ctx context.Context, filename string) string {
	if source, ok := ctx.Value(uploadSourceKey{}).(string); ok {
		return source
	}
	return path.Join(im.ConfigDir, "import", filename)
}

// MaxImportItems bounds the rows of one Spotify, Last.fm or Maloja file.
const MaxImportItems = 250000

// TuneTrail/Koito archives stream one listen at a time instead of decoding the
// whole document (ISSUE-245): a history of a quarter million listens imports
// within these total and per-value bounds without holding the JSON in memory.
const (
	// MaxKoitoJSONBytes bounds the whole TuneTrail/Koito archive file.
	MaxKoitoJSONBytes int64 = 512 << 20
	// MaxKoitoItems bounds the number of listens in one archive.
	MaxKoitoItems = 1 << 20
	// maxStreamValueBytes bounds one listen and each top-level header value.
	maxStreamValueBytes = 1 << 20
	// maxStreamStringBytes bounds one JSON string inside a streamed value.
	maxStreamStringBytes = 64 << 10
	// maxStreamDepth bounds the nesting inside a streamed value; the export
	// schema stays below ten levels.
	maxStreamDepth = 64
)

// streamKoitoJSON decodes a TuneTrail/Koito export field by field and one
// listen at a time, so the archive is never materialized in memory (ISSUE-245).
// The version field must precede the listens array, as the TuneTrail exporter
// writes it; consume receives every listen together with that version. Header
// fields and listens share the same per-value structural limits, so malformed
// or hostile documents (deep nesting, oversized strings, giant items) are
// still rejected before any value is used.
func streamKoitoJSON(ctx context.Context, file *os.File, consume func(version string, ordinal int, listen *export.KoitoListen) error, feedback ...func(db.RecordingFeedback) error) (string, error) {
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	if info.Size() > MaxKoitoJSONBytes {
		return "", invalidFile(fmt.Errorf("JSON exceeds import limit"))
	}
	// The per-value budget bounds what any single decode can allocate; the
	// decoder stops with budget.N == 0 when a value is larger than the limit.
	budget := &io.LimitedReader{R: &contextReader{ctx: ctx, reader: file}}
	dec := json.NewDecoder(budget)

	budget.N = maxStreamValueBytes + 1
	token, err := dec.Token()
	if err != nil {
		return "", streamValueError(ctx, budget, err)
	}
	if delim, ok := token.(json.Delim); !ok || delim != '{' {
		return "", invalidFile(fmt.Errorf("TuneTrail/Koito export must be a JSON object"))
	}
	version := ""
	seenFields := map[string]bool{}
	for dec.More() {
		budget.N = maxStreamValueBytes + 1
		token, err = dec.Token()
		if err != nil {
			return "", streamValueError(ctx, budget, err)
		}
		key, ok := token.(string)
		if !ok {
			return "", invalidFile(fmt.Errorf("top-level field name must be a string"))
		}
		if len(key) > maxStreamStringBytes {
			return "", invalidFile(fmt.Errorf("top-level field name exceeds size limit"))
		}
		if seenFields[key] {
			return "", invalidFile(fmt.Errorf("duplicate top-level field %q", key))
		}
		seenFields[key] = true
		switch key {
		case "version":
			if err = dec.Decode(&version); err != nil {
				return "", streamValueError(ctx, budget, err)
			}
		// Validate optional v4 preferences in the first pass, then stream them on restore.
		case "favorites":
			if version != "4" {
				return "", invalidFile(fmt.Errorf("favorites require archive version 4"))
			}
			stream := &jsonStream{ctx: ctx, budget: budget, dec: dec}
			n := 0
			err = stream.elements("favorites", func() error {
				n++
				if n > MaxKoitoItems {
					return invalidFile(fmt.Errorf("too many favorites"))
				}
				var f db.RecordingFeedback
				if err := stream.item(&f); err != nil {
					return err
				}
				if err := db.ValidateRecordingFeedback(f); err != nil {
					return invalidFile(err)
				}
				if len(feedback) > 0 {
					return feedback[0](f)
				}
				return nil
			})
			if err != nil {
				return "", err
			}
		case "listens":
			if version == "" {
				return "", invalidFile(fmt.Errorf("the version field must precede listens"))
			}
			token, err = dec.Token()
			if err != nil {
				return "", streamValueError(ctx, budget, err)
			}
			if delim, ok := token.(json.Delim); !ok || delim != '[' {
				return "", invalidFile(fmt.Errorf("listens must be a JSON array"))
			}
			for ordinal := 1; dec.More(); ordinal++ {
				if ordinal > MaxKoitoItems {
					return "", invalidFile(fmt.Errorf("too many import items"))
				}
				budget.N = maxStreamValueBytes + 1
				var raw json.RawMessage
				if err = dec.Decode(&raw); err != nil {
					if budget.N == 0 {
						return "", invalidFile(fmt.Errorf("file item exceeds size limit"))
					}
					return "", streamValueError(ctx, budget, err)
				}
				if len(raw) > maxStreamValueBytes {
					return "", invalidFile(fmt.Errorf("file item exceeds size limit"))
				}
				if err = checkStreamValue(raw); err != nil {
					return "", err
				}
				var listen export.KoitoListen
				if err = json.Unmarshal(raw, &listen); err != nil {
					return "", invalidFile(err)
				}
				if err = consume(version, ordinal, &listen); err != nil {
					return "", err
				}
			}
			if token, err = dec.Token(); err != nil {
				return "", streamValueError(ctx, budget, err)
			}
			if delim, ok := token.(json.Delim); !ok || delim != ']' {
				return "", invalidFile(fmt.Errorf("listens array is not terminated"))
			}
		default:
			var raw json.RawMessage
			if err = dec.Decode(&raw); err != nil {
				if budget.N == 0 {
					return "", invalidFile(fmt.Errorf("header field exceeds size limit"))
				}
				return "", streamValueError(ctx, budget, err)
			}
			if len(raw) > maxStreamValueBytes {
				return "", invalidFile(fmt.Errorf("header field exceeds size limit"))
			}
			if err = checkStreamValue(raw); err != nil {
				return "", err
			}
		}
	}
	if token, err = dec.Token(); err != nil {
		return "", streamValueError(ctx, budget, err)
	}
	if delim, ok := token.(json.Delim); !ok || delim != '}' {
		return "", invalidFile(fmt.Errorf("export object is not terminated"))
	}
	var extra any
	if err = dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return "", invalidFile(fmt.Errorf("extra JSON document"))
		}
		return "", streamValueError(ctx, budget, err)
	}
	return version, ctx.Err()
}

// streamValueError maps a decoder failure to the file error that rejected it,
// including the per-value budget that stopped the decode (ISSUE-245).
func streamValueError(ctx context.Context, budget *io.LimitedReader, err error) error {
	if budget.N == 0 {
		return invalidFile(fmt.Errorf("JSON value exceeds size limit"))
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if _, ok := errors.AsType[*os.PathError](err); ok {
		return err
	}
	return invalidFile(err)
}

// checkStreamValue bounds the structure of one decoded JSON value: nesting
// depth and string size. The per-value budget already bounds its total bytes.
func checkStreamValue(raw json.RawMessage) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	depth := 0
	for {
		token, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return invalidFile(err)
		}
		switch value := token.(type) {
		case json.Delim:
			if value == '{' || value == '[' {
				depth++
				if depth > maxStreamDepth {
					return invalidFile(fmt.Errorf("JSON exceeds depth limit"))
				}
			} else {
				depth--
			}
		case string:
			if len(value) > maxStreamStringBytes {
				return invalidFile(fmt.Errorf("JSON string exceeds size limit"))
			}
		}
	}
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r *contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}

// throttle waits for the configured pause between two items, unless the import is cancelled first.
func (im *Importer) throttle(ctx context.Context) error {
	if im.Pause <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(im.Pause)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// ErrNothingAdmitted marks a file whose rows were all refused before admission (ISSUE-297).
var ErrNothingAdmitted = errors.New("no row matched the expected format")

// countInvalidJSON records a whole-file decode failure under invalid_json.
func countInvalidJSON(ctx context.Context, err error) {
	if errors.Is(err, ErrInvalidFile) {
		if r, ok := ctx.Value(resultKey{}).(*Result); ok {
			r.InvalidJSON++
		}
	}
}

// failIfNothingAdmitted rejects a file that had rows but admitted none of them
// (no receipt admitted; Pending+Imported+Duplicates == 0). A fully duplicated replay has Duplicates > 0
// and stays a success; an empty file has Processed == 0 and also stays a success.
func failIfNothingAdmitted(ctx context.Context, filename string) error {
	r, ok := ctx.Value(resultKey{}).(*Result)
	if !ok || r.Processed == 0 || r.admitted+r.Pending+r.Imported+r.Duplicates > 0 {
		return nil
	}
	summary := r.ReasonSummary()
	logger.FromContext(ctx).Warn().Int("processed", r.Processed).Int("ignored", r.Ignored).Str("reasons", summary).Str("file", path.Base(filename)).Msg("Import refused: no row was admitted")
	return fmt.Errorf("%w: %w: %d rows processed, none admitted (%s)", ErrInvalidFile, ErrNothingAdmitted, r.Processed, summary)
}

// finishImport archives only completed files and reports failures to the caller.
// numProcessed is the number of rows actually submitted for admission.
func (im *Importer) finishImport(ctx context.Context, filename string, numProcessed int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	destination := path.Join(im.ConfigDir, "import_complete", filename)
	if err := os.MkdirAll(path.Dir(destination), 0700); err != nil {
		return fmt.Errorf("prepare archive: %w", err)
	}
	if err := utils.MoveFile(im.importPath(ctx, filename), destination); err != nil {
		return fmt.Errorf("archive import: %w", err)
	}
	// One summary line per file, with the refusal reasons when a Result is attached.
	event := logger.FromContext(ctx).Info().Int("processed", numProcessed)
	if r, ok := ctx.Value(resultKey{}).(*Result); ok {
		event = event.Int("rows", r.Processed).Int("ignored", r.Ignored).Int("duplicates", r.Duplicates).Int("pending", r.Pending).Str("reasons", r.ReasonSummary())
	}
	// Log only when rows were seen or admitted, so empty files do not add noise (ISSUE-297).
	rows := 0
	if r, ok := ctx.Value(resultKey{}).(*Result); ok {
		rows = r.Processed
	}
	if numProcessed > 0 || rows > 0 {
		event.Msg("Import finished")
	}
	return nil
}

// from https://stackoverflow.com/a/55093788 with modification to check for zero values.
// The window comes from the import settings (#158).
func (im *Importer) inImportTimeWindow(check time.Time) bool {
	end, start := im.Before, im.After
	if start.IsZero() && end.IsZero() {
		return true
	}
	if !start.IsZero() && end.IsZero() {
		return !check.Before(start)
	}
	if start.IsZero() && !end.IsZero() {
		return !check.After(end)
	}
	return !check.Before(start) && !check.After(end)
}
