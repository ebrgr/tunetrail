package enrichment

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

// albumInc asks for an album with its track list, so that one request answers for the album and for
// each of its recordings (#85).
const albumInc = "recordings+artist-credits+release-groups+genres+tags"

// mbRelease is an album with its track list. The embedded fields are the ones a plain release
// lookup returns, and each recording carries the ones a plain recording lookup returns.
type mbRelease struct {
	mbMetadata
	Media []struct {
		Tracks []mbTrack `json:"tracks"`
	} `json:"media"`
}

type mbTrack struct {
	Title     string     `json:"title"`
	Credits   []mbCredit `json:"artist-credit"`
	Recording struct {
		mbMetadata
		Title string `json:"title"`
	} `json:"recording"`
}

type releaseKey struct {
	profile int32
	id      string
}

// cachedRelease keeps a nil release for an album that cannot be used, so its tracks do not ask
// again; missing tells an album that does not exist from one that needs a plain lookup.
type cachedRelease struct {
	release *mbRelease
	missing bool
	until   time.Time
}

type albumKey struct {
	profile       int32
	artist, title string
}

// cachedAlbum keeps an empty ID for an album that the search could not single out.
type cachedAlbum struct {
	release string
	until   time.Time
}

// release fetches an album with its track list and keeps it for the other tracks of the album, per
// profile and within the limits of the result cache (#85). The second result counts the requests
// sent. An album that does not exist returns errMetadataNotFound. A nil album without an error
// means that it cannot be used this way, because it was merged into another ID or is too large;
// the caller then asks per entity as before. Other failures are not kept.
func (m *MusicBrainz) release(ctx context.Context, profile int32, id uuid.UUID, fresh bool) (*mbRelease, int, error) {
	key := releaseKey{profile, id.String()}
	if !fresh {
		m.mu.Lock()
		cached, ok := m.releases[key]
		m.mu.Unlock()
		if ok && time.Now().Before(cached.until) {
			if cached.missing {
				return nil, 0, errMetadataNotFound
			}
			return cached.release, 0, nil
		}
	}
	release, missing := &mbRelease{}, false
	path := "/ws/2/release/" + id.String()
	answered, err := m.metadataCall(ctx, path, url.Values{"fmt": {"json"}, "inc": {albumInc}}, release)
	switch {
	case errors.Is(err, errMetadataNotFound):
		release, missing = nil, true
	case errors.Is(err, errResponseTooLarge):
		release = nil
	case err != nil:
		return nil, 1, err
	case answered != path || !strings.EqualFold(release.ID, id.String()):
		release = nil
	}
	m.mu.Lock()
	if len(m.releases) >= lookupCacheSize {
		clear(m.releases)
	}
	m.releases[key] = cachedRelease{release: release, missing: missing, until: time.Now().Add(lookupCacheTTL)}
	m.mu.Unlock()
	if missing {
		return nil, 1, errMetadataNotFound
	}
	return release, 1, nil
}

// albumMetadata answers a release target, or a recording target of the known album, from the album
// fetched with its tracks (#85). It reports false when the target needs its own lookup. A failure
// to fetch the album is the failure of the target, so an overloaded server is not asked twice, and
// an album that does not exist is the absence of the release target only.
func (m *MusicBrainz) albumMetadata(ctx context.Context, req Request, target MetadataTarget, id uuid.UUID, fresh bool, out *mbMetadata) (bool, int, error) {
	album := id
	if target.Entity == "recording" {
		album, _ = uuid.Parse(req.ReleaseMBID)
	}
	if album == uuid.Nil || (target.Entity != "recording" && target.Entity != "release") {
		return false, 0, nil
	}
	release, asked, err := m.release(ctx, req.ProfileID, album, fresh)
	if target.Entity == "recording" && errors.Is(err, errMetadataNotFound) {
		return false, asked, nil
	}
	if err != nil || release == nil {
		return false, asked, err
	}
	if target.Entity == "release" {
		*out = release.mbMetadata
		return true, asked, nil
	}
	for _, medium := range release.Media {
		for _, track := range medium.Tracks {
			if strings.EqualFold(track.Recording.ID, id.String()) {
				*out = track.Recording.mbMetadata
				return true, asked, nil
			}
		}
	}
	return false, asked, nil
}

// findAlbum searches for the album of a track and returns its ID only when exactly one release has
// that title and is credited to artists of the track alone (#85). Editions that share a title,
// homonymous albums, compilations and a truncated answer all return no ID, and the track is then
// looked up on its own. The answer, including an empty one, is kept for the other tracks of the album.
func (m *MusicBrainz) findAlbum(ctx context.Context, req Request) (string, error) {
	s := req.Snapshot
	// The album usually belongs to the first credited artist; a guest does not name it.
	artist := s.ArtistCreditNames()[0]
	key := albumKey{req.ProfileID, normalizedMetadata(artist), normalizedMetadata(s.Release)}
	if !req.BypassCache {
		m.mu.Lock()
		cached, ok := m.albums[key]
		m.mu.Unlock()
		if ok && time.Now().Before(cached.until) {
			return cached.release, nil
		}
	}
	var response struct {
		Count    int `json:"count"`
		Releases []struct {
			ID      string     `json:"id"`
			Score   int        `json:"score"`
			Title   string     `json:"title"`
			Credits []mbCredit `json:"artist-credit"`
		} `json:"releases"`
	}
	query := `release:"` + luceneEscape(s.Release) + `" AND artist:"` + luceneEscape(artist) + `"`
	if _, err := m.metadataCall(ctx, "/ws/2/release", url.Values{"query": {query}, "fmt": {"json"}, "limit": {"100"}}, &response); err != nil {
		return "", err
	}
	candidates := map[string]bool{}
	for _, release := range response.Releases {
		if validUUID(release.ID) && release.Score >= 95 && sameTitle(release.Title, s.Release) && creditedAmong(release.Credits, s.ArtistCreditNames()) {
			candidates[uuid.MustParse(release.ID).String()] = true
		}
	}
	found := ""
	if len(candidates) == 1 && len(response.Releases) < 100 && response.Count <= len(response.Releases) {
		for id := range candidates {
			found = id
		}
	}
	m.mu.Lock()
	if len(m.albums) >= lookupCacheSize {
		clear(m.albums)
	}
	m.albums[key] = cachedAlbum{release: found, until: time.Now().Add(lookupCacheTTL)}
	m.mu.Unlock()
	return found, nil
}

// creditedAmong reports whether every credit of an album is one of the names credited on the
// track. An album of various artists, or of another artist, is not the album of the track.
func creditedAmong(credits []mbCredit, names []string) bool {
	for _, credit := range credits {
		if !slices.ContainsFunc(names, func(name string) bool { return equalMetadata(name, credit.Name) }) {
			return false
		}
	}
	return len(credits) > 0
}

// tracksTitled returns the tracks of an album that carry the given title, on the track or on its recording.
func (r *mbRelease) tracksTitled(title string) []mbTrack {
	var found []mbTrack
	for _, medium := range r.Media {
		for _, track := range medium.Tracks {
			if validUUID(track.Recording.ID) && (sameTitle(track.Title, title) || sameTitle(track.Recording.Title, title)) {
				found = append(found, track)
			}
		}
	}
	return found
}

// knownRecording returns the recording ID the listen carried or another source stored, or "".
func knownRecording(req Request) string {
	candidates := []string{req.Snapshot.Recording, req.Snapshot.MappedRecording}
	for _, p := range req.Prior {
		if p.Entity == "recording" && p.Field == "musicbrainz_id" {
			candidates = append(candidates, p.Value)
		}
	}
	for _, candidate := range candidates {
		if validUUID(candidate) {
			return uuid.MustParse(candidate).String()
		}
	}
	return ""
}

// hasRecording reports whether the recording is on the track list of the album.
func (r *mbRelease) hasRecording(id string) bool {
	for _, medium := range r.Media {
		for _, track := range medium.Tracks {
			if strings.EqualFold(track.Recording.ID, id) {
				return true
			}
		}
	}
	return false
}

// albumOf returns the album a historical lookup may start from (#85): the one already known, else
// the single album the search finds, and that one only if the track is on its track list, by its
// recording ID when that is known and by its title otherwise. An empty ID without an error means
// that the track is looked up on its own. found reports an album that was not known before and
// has to be declared.
func (m *MusicBrainz) albumOf(ctx context.Context, req Request) (id string, found bool, err error) {
	s := req.Snapshot
	if validUUID(req.ReleaseMBID) {
		return uuid.MustParse(req.ReleaseMBID).String(), false, nil
	}
	if !hasWordCharacter(s.Title) || !hasWordCharacter(s.Release) || strings.TrimSpace(s.Artist) == "" || s.TruncatedFields > 0 {
		return "", false, nil
	}
	id, err = m.findAlbum(ctx, req)
	if err != nil || id == "" {
		return "", false, err
	}
	release, _, err := m.release(ctx, req.ProfileID, uuid.MustParse(id), req.BypassCache)
	if errors.Is(err, errMetadataNotFound) {
		return "", false, nil
	}
	if err != nil || release == nil {
		return "", false, err
	}
	if recording := knownRecording(req); recording != "" {
		found = release.hasRecording(recording)
	} else {
		found = len(release.tracksTitled(s.Title)) > 0
	}
	if !found {
		return "", false, nil
	}
	return id, true, nil
}

// typography maps the typographic quotes and dashes that MusicBrainz prefers onto the plain ones
// that imported files usually have. No other punctuation is touched.
var typography = strings.NewReplacer("’", "'", "‘", "'", "“", `"`, "”", `"`, "‐", "-", "‑", "-", "–", "-", "—", "-", "…", "...")

// sameTitle compares two titles like normalizedMetadata, after folding typographic punctuation.
func sameTitle(a, b string) bool {
	a, b = normalizedMetadata(typography.Replace(a)), normalizedMetadata(typography.Replace(b))
	return a != "" && a == b
}
