package importer

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ebrgr/tunetrail/internal/export"
	"github.com/stretchr/testify/require"
)

// writeStreamDoc drops a document on disk and returns an open handle for the streamer.
func writeStreamDoc(t *testing.T, doc string) *os.File {
	t.Helper()
	path := filepath.Join(t.TempDir(), "archive.json")
	require.NoError(t, os.WriteFile(path, []byte(doc), 0600))
	f, err := os.Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { f.Close() })
	return f
}

// TestStreamKoitoDeliversListensInOrder checks the streamed decode of a well
// formed archive: preamble fields are skipped and every listen arrives with the
// declared version and its ordinal (ISSUE-245).
func TestStreamKoitoDeliversListensInOrder(t *testing.T) {
	doc := `{"version":"2","exported_at":"2026-01-01T00:00:00Z","user":"default","listens":[` +
		`{"listened_at":"2026-01-02T00:00:00Z","client":"first","track":{"duration":10,"aliases":[{"alias":"One","is_primary":true}]},` +
		`"album":{"aliases":[{"alias":"Album","is_primary":true}]},"artists":[{"aliases":[{"alias":"Artist","is_primary":true}]}]},` +
		`{"listened_at":"2026-01-03T00:00:00Z","client":"second","track":{"duration":20,"aliases":[{"alias":"Two","is_primary":true}]},` +
		`"album":{"aliases":[{"alias":"Album","is_primary":true}]},"artists":[{"aliases":[{"alias":"Artist","is_primary":true}]}]}]}`
	var got []string
	version, err := streamKoitoJSON(t.Context(), writeStreamDoc(t, doc), func(version string, ordinal int, listen *export.KoitoListen) error {
		got = append(got, listen.Client)
		require.Equal(t, "2", version)
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, "2", version)
	require.Equal(t, []string{"first", "second"}, got)
}

// TestStreamKoitoRejectsHostileDocuments keeps malformed or hostile archives
// out: structural errors, unknown orderings, oversized values and deep nesting
// are refused before any listen is consumed (ISSUE-245).
func TestStreamKoitoRejectsHostileDocuments(t *testing.T) {
	cases := []struct {
		name, doc, want string
	}{
		{"not an object", `[1,2,3]`, "must be a JSON object"},
		{"truncated document", `{"version":"2","listens":[{"artists":`, "invalid"},
		{"version after listens", `{"listens":[],"version":"2"}`, "must precede listens"},
		{"missing version", `{"listens":[]}`, "must precede listens"},
		{"duplicate field", `{"version":"2","version":"2","listens":[]}`, "duplicate top-level field"},
		{"listens not an array", `{"version":"2","listens":{"a":1}}`, "must be a JSON array"},
		{"non-string key", `{"version":"2",3:4}`, "invalid"},
		{"extra document", `{"version":"2","listens":[]} {"version":"2","listens":[]}`, "extra JSON document"},
		{"deep nesting", `{"version":"2","user":` + strings.Repeat("[", 100) + strings.Repeat("]", 100) + `}`, "depth limit"},
		{"giant string", `{"version":"2","user":"` + strings.Repeat("x", 70<<10) + `"}`, "string exceeds size limit"},
		{"giant listen", `{"version":"2","listens":[{"x":"` + strings.Repeat("y", maxStreamValueBytes+1000) + `"}]}`, "item exceeds size limit"},
		{"listen not an object", `{"version":"2","listens":[1]}`, "invalid"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := streamKoitoJSON(t.Context(), writeStreamDoc(t, tc.doc), func(string, int, *export.KoitoListen) error {
				t.Fatal("no listen may be consumed from a rejected document")
				return nil
			})
			require.ErrorIs(t, err, ErrInvalidFile, tc.name)
			require.ErrorContains(t, err, tc.want)
		})
	}
}

// TestStreamKoitoItemAndSizeLimits bounds the total item count and the whole
// file without reading a byte more than the limits allow (ISSUE-245).
func TestStreamKoitoItemAndSizeLimits(t *testing.T) {
	t.Run("items", func(t *testing.T) {
		var doc strings.Builder
		doc.WriteString(`{"version":"2","listens":[`)
		for i := 0; i < MaxKoitoItems+1; i++ {
			if i != 0 {
				doc.WriteByte(',')
			}
			doc.WriteString(`{}`)
		}
		doc.WriteString(`]}`)
		consumed := 0
		_, err := streamKoitoJSON(t.Context(), writeStreamDoc(t, doc.String()), func(string, int, *export.KoitoListen) error {
			consumed++
			return nil
		})
		require.ErrorIs(t, err, ErrInvalidFile)
		require.ErrorContains(t, err, "too many import items")
		require.Equal(t, MaxKoitoItems, consumed)
	})
	t.Run("file size", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "oversized.json")
		f, err := os.Create(path)
		require.NoError(t, err)
		// A sparse file reports its declared size without consuming disk.
		require.NoError(t, f.Truncate(MaxKoitoJSONBytes+1))
		require.NoError(t, f.Close())
		f, err = os.Open(path)
		require.NoError(t, err)
		defer f.Close()
		_, err = streamKoitoJSON(context.Background(), f, func(string, int, *export.KoitoListen) error { return nil })
		require.ErrorIs(t, err, ErrInvalidFile)
		require.ErrorContains(t, err, "JSON exceeds import limit")
	})
}
