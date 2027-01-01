package sqlite

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/google/uuid"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
	sqlite3 "modernc.org/sqlite"
)

// ISSUE-136: spellings that differ only by letter case join the existing catalog entity. The rule is
// versioned: a change to caseFoldKey needs a new caseFoldRuleVersion.
const (
	caseFoldRuleVersion = "casefold-v1"
	caseFoldReason      = "case_fold_match"
	// foldedSpellingsLimit bounds the spellings that one received name is compared with.
	foldedSpellingsLimit = 33
)

// caseFoldKey is the casefold-v1 key: NFC composition, then language-independent Unicode case
// folding. Accents, punctuation and spaces are kept, so «Até» and «Ate» stay different.
func caseFoldKey(s string) string {
	// ASCII is already NFC and folds to its lower case; this path avoids the Unicode tables for the
	// common case, since SQLite calls the function once per stored spelling.
	ascii, upper := true, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= utf8.RuneSelf {
			ascii = false
			break
		}
		upper = upper || 'A' <= c && c <= 'Z'
	}
	if ascii {
		if !upper {
			return s
		}
		return strings.ToLower(s)
	}
	// A Caser keeps state between calls, so concurrent callers each take their own from the pool.
	caser := foldCasers.Get().(*cases.Caser)
	defer foldCasers.Put(caser)
	return caser.String(norm.NFC.String(s))
}

var foldCasers = sync.Pool{New: func() any { c := cases.Fold(); return &c }}

func init() {
	// ISSUE-136: SQLite's lower() and NOCASE fold ASCII only; this function folds all of Unicode.
	sqlite3.MustRegisterDeterministicScalarFunction("tt_fold", 1,
		func(_ *sqlite3.FunctionContext, values []driver.Value) (driver.Value, error) {
			s, ok := values[0].(string)
			if !ok {
				return values[0], nil
			}
			return caseFoldKey(s), nil
		})
}

// foldedSpellings lists the distinct stored spellings, other than the received one, that share its
// casefold-v1 key. The query is only reached after the exact pass found nothing (ISSUE-136).
func foldedSpellings(ctx context.Context, tx catalogConn, query, received string, args ...any) ([]string, error) {
	//nolint:gosec // query is constant text of the two callers
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT spelling FROM (`+query+`)
		WHERE spelling<>?1 AND tt_fold(spelling)=tt_fold(?1) ORDER BY spelling LIMIT `+strconv.Itoa(foldedSpellingsLimit), append([]any{received}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var spellings []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		spellings = append(spellings, s)
	}
	return spellings, rows.Err()
}

// foldArtist returns the single artist spelling that the received name folds to. An artist declared
// by MBID is never folded, and a stored spelling counts only when it names one artist exactly, so the
// exact resolver run on the substituted name finds that artist (ISSUE-136).
func foldArtist(ctx context.Context, tx catalogConn, store *Sqlite, profile int32, name string) (string, []string, error) {
	lookup := `FROM artist_aliases a WHERE tt_fold(a.alias)=tt_fold(?1)`
	args := []any{name, profile}
	if store != nil {
		names, ready, err := store.foldedArtistSpellings(ctx, tx, name)
		if err != nil {
			return "", nil, err
		}
		if ready {
			if len(names) == 0 {
				return "", nil, nil
			}
			payload, err := json.Marshal(names)
			if err != nil {
				return "", nil, err
			}
			lookup = `FROM artist_aliases a INDEXED BY idx_artist_aliases_alias WHERE a.alias IN (SELECT value FROM json_each(?3))`
			args = append(args, string(payload))
		}
	}
	// The cache narrows the spelling search. The same transaction still checks artist,
	// profile and primary-alias rules, including ambiguity and ordering.
	//nolint:gosec // the condition is built from constants
	rows, err := tx.QueryContext(ctx, `SELECT a.artist_id,a.alias `+lookup+`
		  AND a.alias<>?1
		  AND (a.is_primary=1 OR a.source NOT LIKE 'ProfileImport:%')
		  AND (a.source NOT LIKE 'ProfileImport:%' OR a.source='ProfileImport:'||?2)
		  AND `+standaloneArtistVisible("a.artist_id", "?2")+`
		  AND (SELECT count(DISTINCT b.artist_id) FROM artist_aliases b WHERE b.alias=a.alias
		       AND (b.is_primary=1 OR b.source NOT LIKE 'ProfileImport:%'))=1
		ORDER BY a.artist_id,a.is_primary DESC,a.alias LIMIT 64`, args...)
	if err != nil {
		return "", nil, err
	}
	defer rows.Close()
	var spelling string
	var artists []string
	for rows.Next() {
		var id int64
		var alias string
		if err := rows.Scan(&id, &alias); err != nil {
			return "", nil, err
		}
		key := "artist:" + strconv.FormatInt(id, 10)
		if !slices.Contains(artists, key) {
			artists = append(artists, key)
			spelling = alias
		}
	}
	if err := rows.Err(); err != nil {
		return "", nil, err
	}
	if len(artists) > 1 {
		return "", artists, nil
	}
	return spelling, nil, nil
}

// foldRelease returns the single stored release spelling that folds like the received title and
// resolves to exactly one release with the same credits and release evidence as the exact pass.
func foldRelease(ctx context.Context, tx catalogConn, snapshot ingest.Snapshot, proof occurrenceProof, credits string) (string, []string, error) {
	spellings, err := foldedSpellings(ctx, tx, `SELECT ra.alias AS spelling FROM release_aliases ra WHERE `+
		`(ra.is_primary=1 OR ra.source NOT LIKE 'ProfileImport:%')`, snapshot.Release)
	if err != nil {
		return "", nil, err
	}
	var chosen string
	var releases []string
	for _, spelling := range spellings {
		ids, err := occurrenceReleaseCandidates(ctx, tx, spelling, credits, proof, "")
		if err != nil {
			return "", nil, err
		}
		for _, id := range ids {
			if !slices.Contains(releases, "release:"+id) {
				releases = append(releases, "release:"+id)
				chosen = spelling
			}
		}
	}
	if len(releases) > 1 {
		return "", releases, nil
	}
	return chosen, nil, nil
}

// foldTitle returns the single stored title spelling, among the occurrences that could take the
// listen, that the exact resolver then matches to one occurrence. A spelling whose occurrence the
// exact resolver refuses (another recording MBID, a manual separation) does not count (ISSUE-136).
func foldTitle(ctx context.Context, tx catalogConn, snapshot ingest.Snapshot, proof occurrenceProof, release int64) (ingest.Snapshot, occurrenceIdentity, []string, error) {
	scope, args := `o.release_id IS NULL`, []any{}
	if snapshot.Release != "" {
		if release == 0 {
			return snapshot, occurrenceIdentity{}, nil, nil
		}
		scope, args = `o.release_id=?2`, []any{release}
	}
	var spellings []string
	ready := false
	if snapshot.Release == "" {
		// Only the reconciliation preview has this lookup (#165); it holds the same spellings as the query below.
		titles, found, err := proof.titles.find(ctx, tx, snapshot.Title)
		if err != nil {
			return snapshot, occurrenceIdentity{}, nil, err
		}
		spellings, ready = otherSpellings(titles, snapshot.Title), found
	}
	if !ready {
		var err error
		spellings, err = foldedSpellings(ctx, tx, `SELECT t.alias AS spelling FROM occurrences o JOIN track_aliases t ON t.track_id=o.id
		WHERE `+scope+` AND (t.is_primary=1 OR t.source NOT LIKE 'ProfileImport:%')
		UNION SELECT o.presented_title FROM occurrences o WHERE `+scope+` AND o.presented_title IS NOT NULL`, snapshot.Title, args...)
		if err != nil {
			return snapshot, occurrenceIdentity{}, nil, err
		}
	}
	var found occurrenceIdentity
	var chosen ingest.Snapshot
	var matches []string
	for _, spelling := range spellings {
		candidate := snapshot
		candidate.Title = spelling
		identity, err := identifyExactOccurrence(ctx, tx, candidate, proof)
		if err != nil {
			return snapshot, occurrenceIdentity{}, nil, err
		}
		if identity.reason != "" || identity.match.id == 0 {
			continue
		}
		key := "occurrence:" + strconv.FormatInt(identity.match.id, 10)
		if !slices.Contains(matches, key) {
			matches = append(matches, key)
			found, chosen = identity, candidate
		}
	}
	if len(matches) > 1 {
		return snapshot, occurrenceIdentity{}, matches, nil
	}
	if len(matches) == 0 {
		return snapshot, occurrenceIdentity{}, nil, nil
	}
	return chosen, found, nil, nil
}

// foldOccurrence is the second pass of ISSUE-136, run only when the exact pass would create a new
// occurrence. Artists and the release join their single case-insensitive match even for a new track;
// the title joins only an occurrence the exact resolver accepts. The received spelling stays in the
// receipt; the catalog keeps its first spelling and gains no alias. With several candidates the
// receipt goes to review when the profile reviews, and otherwise keeps the exact result.
func foldOccurrence(ctx context.Context, tx catalogConn, snapshot ingest.Snapshot, proof occurrenceProof, exact occurrenceIdentity) (occurrenceIdentity, error) {
	review, err := ingestReviewEnabled(ctx, tx, proof.profile)
	// Reconciliation treats case-fold ambiguity conservatively without changing the profile policy.
	review = review || proof.strictReconciliation
	if err != nil {
		return exact, err
	}
	ambiguous := func(conflicts []string) occurrenceIdentity {
		if !review {
			return exact
		}
		return occurrenceIdentity{proof: exact.proof, reason: "ambiguous_case_fold", conflicts: conflicts}
	}
	folded := snapshot
	changed := false
	declared := occurrenceArtistDeclarations(snapshot)
	if proof.fileDeclared {
		declared = fileArtistDeclarations(snapshot)
	}
	for _, name := range observedCredits(snapshot) {
		if exact.proof.artists[name] != 0 || declared[name] != uuid.Nil {
			continue
		}
		// The release path links any eligible exact alias, so a known spelling is not folded.
		var known bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM artist_aliases WHERE alias=? COLLATE BINARY
			AND (is_primary=1 OR source NOT LIKE 'ProfileImport:%'))`, name).Scan(&known); err != nil {
			return exact, err
		}
		if known {
			continue
		}
		spelling, conflicts, err := foldArtist(ctx, tx, proof.foldStore, proof.profile, name)
		if err != nil {
			return exact, err
		}
		if len(conflicts) > 0 {
			return ambiguous(conflicts), nil
		}
		if spelling == "" || slices.Contains(observedCredits(folded), spelling) {
			continue
		}
		folded.ArtistNames = slices.Clone(folded.ArtistNames)
		for i := range folded.ArtistNames {
			if folded.ArtistNames[i] == name {
				folded.ArtistNames[i] = spelling
			}
		}
		if folded.Artist == name {
			folded.Artist = spelling
		}
		changed = true
	}
	current := exact
	if changed {
		if current, err = identifyExactOccurrence(ctx, tx, folded, proof); err != nil {
			return exact, err
		}
		if current.reason != "" {
			return exact, nil
		}
	}
	var release int64
	if folded.Release != "" {
		credits, err := occurrenceCreditJSON(folded, current.proof.artists)
		if err != nil {
			return exact, err
		}
		// The spelling fallback retains the exact pass’s alias ranking and redirect evidence.
		ids, err := occurrenceReleaseCandidates(ctx, tx, folded.Release, string(credits), proof, "")
		if err != nil {
			return exact, err
		}
		if len(ids) == 1 {
			release, _ = strconv.ParseInt(ids[0], 10, 64)
		} else if len(ids) == 0 {
			spelling, conflicts, err := foldRelease(ctx, tx, folded, proof, string(credits))
			if err != nil {
				return exact, err
			}
			if len(conflicts) > 0 {
				return ambiguous(conflicts), nil
			}
			if spelling != "" {
				folded.Release = spelling
				changed = true
				if current, err = identifyExactOccurrence(ctx, tx, folded, proof); err != nil {
					return exact, err
				}
				if current.reason != "" {
					return exact, nil
				}
				ids, err = occurrenceReleaseCandidates(ctx, tx, folded.Release, string(credits), proof, "")
				if err != nil {
					return exact, err
				}
				if len(ids) == 1 {
					release, _ = strconv.ParseInt(ids[0], 10, 64)
				}
			}
		}
	}
	if current.match.id == 0 {
		titled, identity, conflicts, err := foldTitle(ctx, tx, folded, proof, release)
		if err != nil {
			return exact, err
		}
		if len(conflicts) > 0 {
			return ambiguous(conflicts), nil
		}
		if identity.match.id != 0 {
			folded, current, changed = titled, identity, true
		}
	}
	if !changed {
		return exact, nil
	}
	current.folded = &folded
	return current, nil
}
