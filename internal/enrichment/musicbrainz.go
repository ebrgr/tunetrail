package enrichment

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	enrichtypes "github.com/ebrgr/tunetrail/internal/enrichment/types"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/google/uuid"
)

const musicBrainzSource = enrichtypes.MusicBrainzSource

var errISRCNotFound = errors.New("ISRC not found")

type mbCredit struct {
	Name   string `json:"name"`
	Artist struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"artist"`
}
type mbRecording struct {
	ID       string     `json:"id"`
	Score    int        `json:"score"`
	Length   *int64     `json:"length"`
	Credits  []mbCredit `json:"artist-credit"`
	Releases []struct {
		Title string `json:"title"`
	} `json:"releases"`
}
type mbResponse struct {
	Count      int           `json:"count"`
	Recordings []mbRecording `json:"recordings"`
}

// MusicBrainz searches through the same budget as the existing resolver.
type MusicBrainz struct {
	endpoint, instance, userAgent string
	budget                        Budget
	mu                            sync.Mutex
	cache                         map[string]cachedResult
	// releases holds albums fetched with their track lists and albums the IDs found by search (#85).
	releases map[releaseKey]cachedRelease
	albums   map[albumKey]cachedAlbum
	// busyStreak counts consecutive refusals and service timeouts.
	busyStreak int
	wait       func(context.Context, time.Duration) error // Injectable for tests.
}

// NewMusicBrainz creates a provider backed exclusively by the shared budget. The endpoint must be
// http or https without an embedded user, query or fragment, like the Subsonic configuration;
// anything else is rejected so a mirror URL can never carry a credential into the stored instance
// or the request path. The error never echoes the endpoint because it may contain a credential.
func NewMusicBrainz(endpoint, userAgent string, budget Budget) (*MusicBrainz, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("invalid MusicBrainz configuration")
	}
	return &MusicBrainz{endpoint: strings.TrimRight(endpoint, "/"), instance: InstanceKey(endpoint), userAgent: userAgent,
		budget: budget, cache: make(map[string]cachedResult), releases: make(map[releaseKey]cachedRelease),
		albums: make(map[albumKey]cachedAlbum), wait: sleepContext}, nil
}

// Instance identifies the configured MusicBrainz server without retaining its URL: the value is a
// hash of the credential-free endpoint, so no part of the configuration reaches stored data.
func (m *MusicBrainz) Instance() string { return m.instance }

// luceneEscape protects the phrase from Lucene operators and quoted-string delimiters.
func luceneEscape(s string) string {
	var b strings.Builder
	for _, r := range s {
		if strings.ContainsRune(`+-&|!(){}[]^"~*?:\/`, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// normalizedMetadata follows the comparison measured in ISSUE-215: case fold, trim and collapsed
// spaces. It deliberately keeps punctuation, so "Help!" and "Help" stay different albums.
func normalizedMetadata(s string) string {
	return strings.Join(strings.Fields(strings.ToLower(s)), " ")
}

// hasWordCharacter reports whether a phrase has a letter or digit. The search analyzer drops a
// phrase made only of punctuation, and the title is not rechecked locally, so such a title would
// silently widen the query to every recording of the artist on the album.
func hasWordCharacter(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return true
		}
	}
	return false
}

// call bounds responses and uses only the HTTP client supplied by the budget.
func (m *MusicBrainz) call(ctx context.Context, path string, query url.Values) (mbResponse, error) {
	var out mbResponse
	var notFound error
	if strings.HasPrefix(path, "/ws/2/isrc/") {
		notFound = errISRCNotFound
	}
	body, _, err := m.fetch(ctx, path, query, notFound)
	if err != nil {
		return out, err
	}
	if err = json.Unmarshal(body, &out); err != nil {
		return out, err
	}
	return out, nil
}

// matches checks the measured score, duration, release and artist-credit conditions.
func (r mbRecording) matches(s ingest.Snapshot, prior []Declaration) bool {
	if !validUUID(r.ID) || r.Score < 95 || strings.TrimSpace(s.Release) == "" || (s.DurationMS > 0 && (r.Length == nil || *r.Length <= 0 || abs64(s.DurationMS-*r.Length) > 5000)) {
		return false
	}
	album := false
	for _, release := range r.Releases {
		if normalizedMetadata(release.Title) != "" && normalizedMetadata(release.Title) == normalizedMetadata(s.Release) {
			album = true
			break
		}
	}
	if !album {
		return false
	}
	for _, name := range s.ArtistCreditNames() {
		found := false
		for _, credit := range r.Credits {
			if equalMetadata(name, credit.Name) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return r.artistIDsConsistent(s, prior) && len(r.Credits) > 0
}

// artistIDsConsistent prevents artist claims when a known credit conflicts.
func (r mbRecording) artistIDsConsistent(s ingest.Snapshot, prior []Declaration) bool {
	known := slices.Clone(s.ArtistMbidMappings)
	known = append(known, s.PositionalArtistMappings(s.ArtistMBIDs)...)
	known = append(known, s.PositionalArtistMappings(s.MappedArtistMBIDs)...)
	for _, p := range prior {
		if p.Entity == "artist" && p.Field == "musicbrainz_id" {
			known = append(known, ingest.ArtistMapping{Name: p.Name, MBID: p.Value})
		}
	}
	for _, k := range known {
		if !validUUID(k.MBID) {
			continue
		}
		for _, c := range r.Credits {
			if equalMetadata(k.Name, c.Name) && validUUID(c.Artist.ID) && !strings.EqualFold(k.MBID, c.Artist.ID) {
				return false
			}
		}
	}
	return true
}

// supportsKnownArtists requires each known artist to appear by name or ID and rejects conflicts.
func (r mbRecording) supportsKnownArtists(s ingest.Snapshot, prior []Declaration) bool {
	known := slices.Clone(s.ArtistMbidMappings)
	known = append(known, s.PositionalArtistMappings(s.ArtistMBIDs)...)
	known = append(known, s.PositionalArtistMappings(s.MappedArtistMBIDs)...)
	for _, p := range prior {
		if p.Entity == "artist" && p.Field == "musicbrainz_id" {
			known = append(known, ingest.ArtistMapping{Name: p.Name, MBID: p.Value})
		}
	}
	// Preserve unaligned received IDs without guessing their positions or names.
	for _, id := range append(slices.Clone(s.ArtistMBIDs), s.MappedArtistMBIDs...) {
		if !validUUID(id) {
			continue
		}
		mapped := false
		for _, k := range known {
			if validUUID(k.MBID) && strings.EqualFold(k.MBID, id) {
				mapped = true
				break
			}
		}
		if !mapped {
			known = append(known, ingest.ArtistMapping{MBID: id})
		}
	}
	for _, k := range known {
		if !validUUID(k.MBID) {
			continue
		}
		found := false
		for _, credit := range r.Credits {
			sameName := strings.TrimSpace(k.Name) != "" && equalMetadata(k.Name, credit.Name)
			if sameName && validUUID(credit.Artist.ID) && !strings.EqualFold(k.MBID, credit.Artist.ID) {
				return false
			}
			if sameName || (validUUID(credit.Artist.ID) && strings.EqualFold(k.MBID, credit.Artist.ID)) {
				found = true
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// Lookup returns only missing declarations and caches bounded successful answers. For historical
// work it first singles out the album of the track (#85): an unambiguous album is declared, its
// track list gives the recording of each track it singles out, and the tracks of the album share
// one request for their metadata. Only a track the album does not answer is searched on its own,
// which includes an album whose search or request failed. An overloaded server and a cancelled
// caller still fail the track, so the pause the server asked for is kept.
func (m *MusicBrainz) Lookup(ctx context.Context, req Request) Result {
	// Only enrichment lookups get the longer HTTP limit and defer on a service timeout.
	ctx = context.WithValue(ctx, mbEnrichmentKey{}, true)
	if req.Chain == ChainMetadata {
		return m.lookupMetadata(ctx, req)
	}
	if !req.ByAlbum {
		return m.lookupTrack(ctx, req)
	}
	album, found, err := m.albumOf(ctx, req)
	if err != nil {
		return Result{Status: Failed, Failure: failureCode(err), BusyUntil: overloadedUntil(err)}
	}
	var result Result
	matched := false
	if missingRecording, names := openIdentity(req); album != "" && (missingRecording || len(names) > 0) {
		if result, matched, err = m.lookupAlbumTrack(ctx, req, album); err != nil {
			return Result{Status: Failed, Failure: failureCode(err), BusyUntil: overloadedUntil(err)}
		}
	}
	if !matched {
		result = m.lookupTrack(ctx, req)
	}
	if !found {
		return result
	}
	// The cached result shares its slice, so the album declaration goes on a copy.
	result.Declarations = append(slices.Clone(result.Declarations), Declaration{Entity: "release", Field: "musicbrainz_id", Value: album, Source: musicBrainzSource, ObservedAt: time.Now().UTC()})
	if result.Status == Absent {
		result.Status = Found
	}
	return result
}

// openIdentity reports whether the recording ID is still missing and which artist names are, after
// what the listen carried and what other sources already stored.
func openIdentity(req Request) (bool, []string) {
	s := req.Snapshot
	missingRecording := !validUUID(s.Recording) && !validUUID(s.MappedRecording)
	names := MissingArtistNames(s)
	for _, p := range req.Prior {
		if p.Field != "musicbrainz_id" || !validUUID(p.Value) {
			continue
		}
		if p.Entity == "recording" {
			missingRecording = false
		}
		if p.Entity == "artist" {
			filtered := names[:0]
			for _, n := range names {
				if !equalMetadata(n, p.Name) {
					filtered = append(filtered, n)
				}
			}
			names = filtered
		}
	}
	return missingRecording, names
}

// lookupTrack looks one track up by its ISRCs and then by title, artist and album.
func (m *MusicBrainz) lookupTrack(ctx context.Context, req Request) Result {
	s := req.Snapshot
	missingRecording, names := openIdentity(req)
	if (!missingRecording && len(names) == 0) || !hasWordCharacter(s.Title) || strings.TrimSpace(s.Artist) == "" || strings.TrimSpace(s.Release) == "" || s.TruncatedFields > 0 {
		return Result{Status: Absent}
	}
	keyBytes, err := json.Marshal(struct {
		Profile   int32
		Snapshot  ingest.Snapshot
		Recording bool
		Names     []string
		Prior     []Declaration
	}{req.ProfileID, ingest.Snapshot{Title: s.Title, Artist: s.Artist, Release: s.Release, DurationMS: s.DurationMS, Recording: s.Recording, MappedRecording: s.MappedRecording, ArtistNames: s.ArtistNames, ArtistMBIDs: s.ArtistMBIDs, MappedArtistMBIDs: s.MappedArtistMBIDs, ArtistMbidMappings: s.ArtistMbidMappings}, missingRecording, names, req.Prior})
	if err != nil {
		return Result{Status: Failed}
	}
	digest := sha256.Sum256(keyBytes)
	key := string(digest[:])
	m.mu.Lock()
	cached, ok := m.cache[key]
	if req.BypassCache && ok {
		// A user-requested reconsult removes the previous in-memory answer before consulting the
		// service, so a failed consultation cannot replay it for the next listen.
		delete(m.cache, key)
	}
	m.mu.Unlock()
	if !req.BypassCache && ok && time.Now().Before(cached.until) {
		return cached.result
	}
	// Bound ISRC lookups to four codes so the shared one-request-per-second budget leaves
	// time for name fallback and other providers within the job's finite lease.
	isrcFailed := false
	isrcFailure := ""
	var isrcBusyUntil time.Time
	if missingRecording {
		unique := map[string]bool{}
		for _, p := range req.Prior {
			if p.Entity == "recording" && p.Field == "isrc" && strings.TrimSpace(p.Value) != "" {
				unique[strings.TrimSpace(p.Value)] = true
			}
		}
		codes := make([]string, 0, len(unique))
		for code := range unique {
			codes = append(codes, code)
		}
		slices.Sort(codes)
		if len(codes) > 4 {
			isrcFailed = true
		} else {
			recordings := map[string]mbRecording{}
			for _, code := range codes {
				list, status, err := m.lookupISRCRecordings(ctx, code)
				if status == Failed {
					until := overloadedUntil(err)
					// Leave the remaining searches for the retry after a timed-out ISRC request.
					if !until.IsZero() && errors.Is(err, context.DeadlineExceeded) {
						if isrcFailed && isrcBusyUntil.IsZero() {
							until = time.Time{}
						}
						return Result{Status: Failed, Failure: failureCode(err), BusyUntil: until}
					}
					if !isrcFailed || !isrcBusyUntil.IsZero() {
						isrcBusyUntil = until
					}
					isrcFailed, isrcFailure = true, failureCode(err)
					continue
				}
				if status == Ambiguous {
					result := Result{Status: Ambiguous}
					if ctx.Err() == nil {
						m.cacheResult(key, result)
					}
					return result
				}
				for _, rec := range list {
					id := uuid.MustParse(rec.ID).String()
					if old, ok := recordings[id]; ok {
						for _, credit := range rec.Credits {
							duplicate := false
							for _, existing := range old.Credits {
								if equalMetadata(existing.Name, credit.Name) && strings.EqualFold(existing.Artist.ID, credit.Artist.ID) {
									duplicate = true
									break
								}
							}
							if !duplicate {
								old.Credits = append(old.Credits, credit)
							}
						}
						recordings[id] = old
					} else {
						recordings[id] = rec
					}
				}
			}
			if !isrcFailed && len(recordings) > 1 {
				result := Result{Status: Ambiguous}
				if ctx.Err() == nil {
					m.cacheResult(key, result)
				}
				return result
			}
			if !isrcFailed && len(recordings) == 1 {
				result := Result{Status: Found}
				for id, rec := range recordings {
					// Existing MusicBrainz identities take precedence over ISRC evidence.
					if !rec.supportsKnownArtists(s, req.Prior) {
						continue
					}
					result.Declarations = append(result.Declarations, Declaration{Entity: "recording", Field: "musicbrainz_id", Value: id, Source: musicBrainzSource, ObservedAt: time.Now().UTC()})
					complete := true
					for _, name := range s.ArtistCreditNames() {
						found := false
						for _, credit := range rec.Credits {
							if equalMetadata(name, credit.Name) {
								found = true
								break
							}
						}
						if !found {
							complete = false
							break
						}
					}
					if !complete {
						continue
					}
					for _, name := range names {
						var matches []mbCredit
						for _, credit := range rec.Credits {
							if equalMetadata(name, credit.Name) {
								matches = append(matches, credit)
							}
						}
						if len(matches) != 1 || !validUUID(matches[0].Artist.ID) {
							continue
						}
						result.Declarations = append(result.Declarations, Declaration{Entity: "artist", Name: name, Field: "musicbrainz_id", Value: uuid.MustParse(matches[0].Artist.ID).String(), Source: musicBrainzSource, ObservedAt: time.Now().UTC()})
					}
				}
				if len(result.Declarations) > 0 {
					if ctx.Err() == nil {
						m.cacheResult(key, result)
					}
					return result
				}
				// Conflicting ISRC evidence is discarded; a name search may still resolve it.
			}
		}
	}
	query := `recording:"` + luceneEscape(s.Title) + `" AND artist:"` + luceneEscape(s.Artist) + `" AND release:"` + luceneEscape(s.Release) + `"`
	response, err := m.call(ctx, "/ws/2/recording", url.Values{"query": {query}, "fmt": {"json"}, "limit": {"100"}})
	if err != nil {
		until := overloadedUntil(err)
		if isrcFailed && isrcBusyUntil.IsZero() {
			until = time.Time{}
		}
		return Result{Status: Failed, Failure: failureCode(err), BusyUntil: until}
	}
	matches := map[string]mbRecording{}
	for _, r := range response.Recordings {
		if r.matches(s, req.Prior) {
			matches[uuid.MustParse(r.ID).String()] = r
		}
	}
	result := Result{Status: Absent}
	if len(response.Recordings) >= 100 || response.Count > len(response.Recordings) {
		result.Status = Ambiguous
	} else if len(matches) > 1 {
		result.Status = Ambiguous
	} else if len(matches) == 1 {
		for id, r := range matches {
			if (validUUID(s.Recording) && !strings.EqualFold(s.Recording, id)) || (validUUID(s.MappedRecording) && !strings.EqualFold(s.MappedRecording, id)) {
				break
			}
			for _, p := range req.Prior {
				if p.Entity == "recording" && p.Field == "musicbrainz_id" && validUUID(p.Value) && !strings.EqualFold(p.Value, id) {
					return Result{Status: Absent}
				}
			}
			at := time.Now().UTC()
			if missingRecording {
				result.Declarations = append(result.Declarations, Declaration{Entity: "recording", Field: "musicbrainz_id", Value: id, Source: musicBrainzSource, ObservedAt: at})
			}
			for _, name := range names {
				var credits []mbCredit
				for _, c := range r.Credits {
					if equalMetadata(name, c.Name) {
						credits = append(credits, c)
					}
				}
				if len(credits) == 1 && validUUID(credits[0].Artist.ID) {
					result.Declarations = append(result.Declarations, Declaration{Entity: "artist", Name: name, Field: "musicbrainz_id", Value: uuid.MustParse(credits[0].Artist.ID).String(), Source: musicBrainzSource, ObservedAt: at})
				}
			}
			if len(result.Declarations) > 0 {
				result.Status = Found
			}
		}
	}
	if isrcFailed && result.Status == Absent {
		return Result{Status: Failed, Failure: cmp.Or(isrcFailure, "too_many_isrcs"), BusyUntil: isrcBusyUntil}
	}
	// Only a completed and unambiguous lookup can establish an identity miss.
	result.IdentityAbsent = result.Status == Absent && ctx.Err() == nil
	if ctx.Err() == nil {
		m.cacheResult(key, result)
	}
	return result
}

// cacheResult retains bounded successful or negative lookup results.
func (m *MusicBrainz) cacheResult(key string, result Result) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.cache) >= lookupCacheSize {
		clear(m.cache)
	}
	m.cache[key] = cachedResult{result: result, until: time.Now().Add(lookupCacheTTL)}
}

// lookupISRCRecordings requests credits and preserves the distinction between 404 and failure. The
// error keeps timeout and overload information for the caller.
func (m *MusicBrainz) lookupISRCRecordings(ctx context.Context, isrc string) ([]mbRecording, Status, error) {
	if strings.TrimSpace(isrc) == "" || strings.ContainsAny(isrc, "/\\") {
		return nil, Absent, nil
	}
	response, err := m.call(ctx, "/ws/2/isrc/"+url.PathEscape(isrc), url.Values{"fmt": {"json"}, "inc": {"artist-credits"}})
	if errors.Is(err, errISRCNotFound) {
		return nil, Absent, nil
	}
	if err != nil {
		return nil, Failed, err
	}
	ids := map[string]mbRecording{}
	for _, rec := range response.Recordings {
		if validUUID(rec.ID) {
			ids[uuid.MustParse(rec.ID).String()] = rec
		}
	}
	if len(ids) > 1 || response.Count > len(response.Recordings) {
		return nil, Ambiguous, nil
	}
	result := make([]mbRecording, 0, len(ids))
	for _, rec := range ids {
		result = append(result, rec)
	}
	if len(result) == 0 {
		return nil, Absent, nil
	}
	return result, Found, nil
}

// lookupISRC keeps the single-code interface used by callers and its existing tests.
func (m *MusicBrainz) lookupISRC(ctx context.Context, isrc string) Result {
	records, status, _ := m.lookupISRCRecordings(ctx, isrc)
	if status != Found {
		return Result{Status: status}
	}
	return Result{Status: Found, Declarations: []Declaration{{Entity: "recording", Field: "musicbrainz_id", Value: uuid.MustParse(records[0].ID).String(), Source: musicBrainzSource, ObservedAt: time.Now().UTC()}}}
}

// InstanceKey preserves the persisted, credential-free endpoint key.
func InstanceKey(raw string) string { return enrichtypes.InstanceKey(raw) }
