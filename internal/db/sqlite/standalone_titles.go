package sqlite

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/ebrgr/tunetrail/internal/ingest"
)

const (
	// Above either limit the preview drops the whole lookup and runs the ordinary queries, which are
	// slower and give the same result.
	standaloneTitleMaxEntries = 200000
	standaloneTitleMaxBytes   = 32 << 20
)

// standaloneTitle is one stored spelling of a song without album.
type standaloneTitle struct {
	occurrence int64
	spelling   string
}

// standaloneTitles finds songs without album by title during one reconciliation preview (#165). Without
// it, every listen that is not stored yet goes through all of those songs. It reads the catalog once, so
// it is valid only inside one read snapshot: an operation that can change the catalog must not use it.
// It serves one goroutine. A nil lookup is never ready, which keeps the ordinary queries.
type standaloneTitles struct {
	items                []ingest.Item
	maxEntries, maxBytes int
	loaded               bool
	// byKey has the casefold-v1 key of every title in items that has no album, even when no song
	// matches it. It is nil when a limit was reached.
	byKey map[string][]standaloneTitle
}

// storedTitleKey is the key that tt_fold gives to a text: SQLite functions receive it up to the first NUL.
func storedTitleKey(title string) string {
	title, _, _ = strings.Cut(title, "\x00")
	return caseFoldKey(title)
}

// find returns the stored spellings with the same key as the title. The boolean is false when the caller
// must use the ordinary query.
func (l *standaloneTitles) find(ctx context.Context, tx catalogConn, title string) ([]standaloneTitle, bool, error) {
	if l == nil {
		return nil, false, nil
	}
	if !l.loaded {
		// Only a listen that is not stored yet gets here, so a history already present reads nothing.
		byKey, err := l.load(ctx, tx)
		if err != nil {
			return nil, false, err
		}
		l.byKey, l.loaded = byKey, true
	}
	found, ready := l.byKey[storedTitleKey(title)]
	return found, ready, nil
}

// load reads the songs without album once and keeps only those whose title the history asks for.
func (l *standaloneTitles) load(ctx context.Context, tx catalogConn) (map[string][]standaloneTitle, error) {
	byKey := make(map[string][]standaloneTitle)
	entries, size := 0, 0
	for _, item := range l.items {
		if item.Snapshot.Release != "" {
			continue
		}
		key := storedTitleKey(item.Snapshot.Title)
		if _, ok := byKey[key]; ok {
			continue
		}
		byKey[key] = nil
		if size += len(key); size > l.maxBytes {
			return nil, nil
		}
	}
	// The same spellings that foldTitle and standaloneCandidates accept, with the key computed by tt_fold.
	rows, err := tx.QueryContext(ctx, `SELECT o.id,o.presented_title,tt_fold(o.presented_title) FROM occurrences o
		WHERE o.release_id IS NULL AND o.presented_title IS NOT NULL
		UNION ALL SELECT o.id,t.alias,tt_fold(t.alias) FROM occurrences o JOIN track_aliases t ON t.track_id=o.id
		WHERE o.release_id IS NULL AND (t.is_primary=1 OR t.source NOT LIKE 'ProfileImport:%')`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var title standaloneTitle
		var key string
		if err := rows.Scan(&title.occurrence, &title.spelling, &key); err != nil {
			return nil, err
		}
		titles, wanted := byKey[key]
		if !wanted {
			continue
		}
		entries++
		size += len(title.spelling)
		if entries > l.maxEntries || size > l.maxBytes {
			return nil, nil
		}
		byKey[key] = append(titles, title)
	}
	return byKey, rows.Err()
}

// exactTitleIDs lists, as a JSON array, the songs stored with exactly this title. It is empty without any.
func exactTitleIDs(titles []standaloneTitle, title string) (string, error) {
	var ids []int64
	for _, t := range titles {
		if t.spelling == title {
			ids = append(ids, t.occurrence)
		}
	}
	if len(ids) == 0 {
		return "", nil
	}
	data, err := json.Marshal(ids)
	return string(data), err
}

// otherSpellings returns what foldedSpellings reads for a title without album: the distinct spellings other
// than the received one, in byte order and with the same limit.
func otherSpellings(titles []standaloneTitle, received string) []string {
	var spellings []string
	for _, t := range titles {
		if t.spelling != received {
			spellings = append(spellings, t.spelling)
		}
	}
	slices.Sort(spellings)
	spellings = slices.Compact(spellings)
	return spellings[:min(len(spellings), foldedSpellingsLimit)]
}
