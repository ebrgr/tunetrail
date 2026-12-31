package enrichment

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	enrichtypes "github.com/ebrgr/tunetrail/internal/enrichment/types"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/settings"
	"golang.org/x/text/unicode/norm"
	"golang.org/x/time/rate"

	"github.com/google/uuid"
)

const sourceSubsonic = enrichtypes.SubsonicSource

// Both caches of a provider keep an answer for ten minutes and are emptied when they fill up.
const (
	lookupCacheSize = 1024
	lookupCacheTTL  = 10 * time.Minute
)

type cachedResult struct {
	result Result
	until  time.Time
}

// detailKey names one album or artist answer. The cache belongs to one server and account, and the
// profile keeps listeners apart.
type detailKey struct {
	profile      int32
	endpoint, id string
}

type cachedDetail struct {
	response subsonicResponse
	until    time.Time
}

// detailScope says whose album and artist answers a lookup may reuse.
type detailScope struct {
	profile int32
	// fresh skips the stored answer and replaces it, for a reconsult or a search the user asked for.
	fresh bool
}

// Subsonic performs bounded, conservative lookups without exposing credentials.
type Subsonic struct {
	endpoint  string
	params    url.Values
	instance  string
	userAgent string
	client    *http.Client
	timeout   time.Duration
	interval  time.Duration
	mu        sync.Mutex
	limiter   *rate.Limiter
	cache     map[string]cachedResult
	// details holds getAlbum and getArtist answers, so the tracks of an album share them (#85).
	details map[detailKey]cachedDetail
	now     func() time.Time // Injectable clock for the cache tests.
}

// NewSubsonic builds a provider from the same URL and normalized parameters as images. The instance
// hashes the sorted parameters, so it stays the same for settings that already worked.
func NewSubsonic(endpoint, params, userAgent string, timeout, interval time.Duration) (*Subsonic, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || timeout <= 0 || interval <= 0 {
		return nil, errors.New("invalid Subsonic configuration")
	}
	query, err := settings.SubsonicQuery(params)
	if err != nil {
		return nil, errors.New("invalid Subsonic parameters")
	}
	auth, err := url.ParseQuery(query)
	if err != nil {
		return nil, errors.New("invalid Subsonic parameters")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	fingerprint := sha256.Sum256([]byte(u.String() + "\x00" + auth.Encode()))
	return &Subsonic{endpoint: u.String(), params: auth, instance: hex.EncodeToString(fingerprint[:]), userAgent: userAgent,
		timeout: timeout, interval: interval, limiter: rate.NewLimiter(rate.Every(interval), 1), cache: make(map[string]cachedResult),
		details: make(map[detailKey]cachedDetail), now: time.Now,
		client: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

// Instance identifies the configuration without retaining credentials in storage.
func (c *Subsonic) Instance() string { return c.instance }

type subsonicArtist struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	MBID string `json:"musicBrainzId"`
}

type subsonicGenre struct {
	Name string `json:"name"`
}

type subsonicDate struct {
	Year  int `json:"year"`
	Month int `json:"month"`
	Day   int `json:"day"`
}

// format preserves the partial precision of a valid OpenSubsonic date.
func (d subsonicDate) format() string {
	if d.Year < 1 || d.Year > 9999 || d.Month < 0 || d.Month > 12 || d.Day < 0 || d.Day > 31 || (d.Month == 0 && d.Day != 0) {
		return ""
	}
	if d.Month == 0 {
		return fmt.Sprintf("%04d", d.Year)
	}
	if d.Day == 0 {
		return fmt.Sprintf("%04d-%02d", d.Year, d.Month)
	}
	t := time.Date(d.Year, time.Month(d.Month), d.Day, 0, 0, 0, 0, time.UTC)
	if t.Month() != time.Month(d.Month) {
		return ""
	}
	return fmt.Sprintf("%04d-%02d-%02d", d.Year, d.Month, d.Day)
}

type subsonicAlbum struct {
	ID                  string          `json:"id"`
	Name                string          `json:"name"`
	MBID                string          `json:"musicBrainzId"`
	Genres              []subsonicGenre `json:"genres"`
	ReleaseDate         subsonicDate    `json:"releaseDate"`
	OriginalReleaseDate subsonicDate    `json:"originalReleaseDate"`
}

type subsonicSong struct {
	ID        string           `json:"id"`
	AlbumID   string           `json:"albumId"`
	Genres    []subsonicGenre  `json:"genres"`
	Year      int              `json:"year"`
	ISRC      []string         `json:"isrc"`
	BPM       int              `json:"bpm"`
	MediaType string           `json:"mediaType"`
	Title     string           `json:"title"`
	Artist    string           `json:"artist"`
	ArtistID  string           `json:"artistId"`
	Album     string           `json:"album"`
	Duration  int64            `json:"duration"`
	Track     int              `json:"track"`
	Disc      int              `json:"discNumber"`
	MBID      string           `json:"musicBrainzId"`
	Artists   []subsonicArtist `json:"artists"`
}

type subsonicResponse struct {
	Response struct {
		Status string `json:"status"`
		Search struct {
			Songs []subsonicSong `json:"song"`
		} `json:"searchResult3"`
		Artist subsonicArtist `json:"artist"`
		Song   subsonicSong   `json:"song"`
		Album  subsonicAlbum  `json:"album"`
	} `json:"subsonic-response"`
}

// call serializes rate reservations and bounds both time and response size.
func (c *Subsonic) call(ctx context.Context, endpoint string, args url.Values) (subsonicResponse, error) {
	var result subsonicResponse
	ingest.ObserveWait(ctx, true)
	defer ingest.ObserveWait(ctx, false)
	// Canceled waits release their reservations instead of pushing later retries further away.
	if err := c.limiter.Wait(ctx); err != nil {
		return result, err
	}
	ingest.ObserveWait(ctx, false)
	form := url.Values{}
	for k, values := range c.params {
		form[k] = append([]string(nil), values...)
	}
	maps.Copy(form, args)
	form.Set("f", "json")
	form.Set("v", "1.16.1")
	form.Set("c", "tunetrail")
	requestCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(requestCtx, http.MethodPost, c.endpoint+"/rest/"+endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return result, errors.New("Subsonic request could not be created")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", c.userAgent)
	resp, err := c.client.Do(req)
	if err != nil {
		return result, errors.New("Subsonic request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return result, errors.New("Subsonic HTTP error")
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	if err != nil || len(body) > 1<<20 {
		return result, errors.New("Subsonic response unavailable")
	}
	if err := json.Unmarshal(body, &result); err != nil || result.Response.Status != "ok" {
		return result, errors.New("invalid Subsonic response")
	}
	return result, nil
}

// detail fetches one album or artist by its server ID and keeps the answer for the other tracks
// that name it (#85). The answer is reused only by the same profile on this server and account,
// within the limits of the result cache. A failed request is never kept, and every caller still
// checks the answer against its own track.
func (c *Subsonic) detail(ctx context.Context, scope detailScope, endpoint, id string) (subsonicResponse, error) {
	key := detailKey{scope.profile, endpoint, id}
	if !scope.fresh {
		c.mu.Lock()
		cached, ok := c.details[key]
		c.mu.Unlock()
		if ok && c.now().Before(cached.until) {
			return cached.response, nil
		}
	}
	response, err := c.call(ctx, endpoint, url.Values{"id": {id}})
	if err != nil {
		return response, err
	}
	c.mu.Lock()
	if len(c.details) >= lookupCacheSize {
		clear(c.details)
	}
	c.details[key] = cachedDetail{response: response, until: c.now().Add(lookupCacheTTL)}
	c.mu.Unlock()
	return response, nil
}

// normalizedSubsonicMetadata ignores accents, case and repeated whitespace, without dropping punctuation.
func normalizedSubsonicMetadata(raw string) string {
	var out strings.Builder
	for _, r := range norm.NFD.String(strings.ToLower(raw)) {
		if !unicode.Is(unicode.Mn, r) {
			out.WriteRune(r)
		}
	}
	return strings.Join(strings.Fields(out.String()), " ")
}

// equalMetadata retains the stricter comparison shared by the other identity providers.
func equalMetadata(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

// equalMetadata permits presentation differences while retaining edition labels.
func equalSubsonicMetadata(a, b string) bool {
	return normalizedSubsonicMetadata(a) == normalizedSubsonicMetadata(b)
}

// artistCreditMatches accepts a complete artist name inside a longer collaboration credit.
func artistCreditMatches(credit, artist string) bool {
	credit, artist = normalizedSubsonicMetadata(credit), normalizedSubsonicMetadata(artist)
	if artist == "" {
		return false
	}
	if credit == artist {
		return true
	}
	for offset := 0; offset < len(credit); {
		i := strings.Index(credit[offset:], artist)
		if i < 0 {
			return false
		}
		i += offset
		end := i + len(artist)
		before, after := strings.TrimSpace(credit[:i]), strings.TrimSpace(credit[end:])
		left, right := i == 0, end == len(credit)
		for _, separator := range []string{",", ";", "&", "/", " featuring", " feat.", " feat", " ft.", " ft", " with", " and", " x"} {
			left = left || strings.HasSuffix(before, separator)
			right = right || strings.HasPrefix(after, strings.TrimSpace(separator)+" ")
		}
		if after != "" && strings.ContainsRune(",;&/", rune(after[0])) {
			right = true
		}
		if left && right {
			return true
		}
		offset = i + 1
	}
	return false
}

// songMismatch explains the first conflicting field without retaining catalog text.
func songMismatch(s ingest.Snapshot, song subsonicSong) string {
	if !equalSubsonicMetadata(s.Title, song.Title) {
		return "title_not_found"
	}
	if !artistCreditMatches(s.Artist, song.Artist) {
		return "artist_differs"
	}
	if !equalSubsonicMetadata(s.Release, song.Album) {
		return "album_differs"
	}
	if s.DurationMS > 0 && (song.Duration <= 0 || song.Duration > math.MaxInt64/1000 || abs64(s.DurationMS-song.Duration*1000) > 2000) {
		return "duration_differs"
	}
	if s.TrackNumber > 0 && s.TrackNumber != song.Track {
		return "track_differs"
	}
	if s.DiscNumber > 0 && s.DiscNumber != song.Disc {
		return "disc_differs"
	}
	return ""
}

// songMatches refuses missing fields and conflicting duration or position evidence.
func songMatches(s ingest.Snapshot, song subsonicSong) bool {
	if song.MediaType != "" && song.MediaType != "song" {
		return false
	}
	if strings.TrimSpace(s.Title) == "" || strings.TrimSpace(s.Artist) == "" || strings.TrimSpace(s.Release) == "" ||
		songMismatch(s, song) != "" {
		return false
	}
	// A returned recording ID must agree with every supplied recording declaration.
	if song.MediaType == "song" && validUUID(song.MBID) {
		for _, known := range []string{s.Recording, s.MappedRecording} {
			if validUUID(known) && !strings.EqualFold(known, song.MBID) {
				return false
			}
		}
	}
	// Compare named IDs and any IDs with proven positions against the same song credit.
	knownArtists := slices.Clone(s.ArtistMbidMappings)
	knownArtists = append(knownArtists, s.PositionalArtistMappings(s.ArtistMBIDs)...)
	knownArtists = append(knownArtists, s.PositionalArtistMappings(s.MappedArtistMBIDs)...)
	for _, mapping := range knownArtists {
		if !validUUID(mapping.MBID) {
			continue
		}
		for _, artist := range song.Artists {
			if equalSubsonicMetadata(mapping.Name, artist.Name) && validUUID(artist.MBID) && !strings.EqualFold(mapping.MBID, artist.MBID) {
				return false
			}
		}
	}
	return true
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

// Lookup never chooses between multiple plausible songs or a truncated page.
func (c *Subsonic) Lookup(ctx context.Context, req Request) Result {
	s := req.Snapshot
	missingRecording := !validUUID(s.Recording) && !validUUID(s.MappedRecording)
	missingArtists := MissingArtistNames(s)
	for _, prior := range req.Prior {
		if prior.Field != "musicbrainz_id" || !validUUID(prior.Value) {
			continue
		}
		if prior.Entity == "recording" {
			missingRecording = false
		}
		if prior.Entity == "artist" {
			missingArtists = slices.DeleteFunc(missingArtists, func(name string) bool { return equalSubsonicMetadata(name, prior.Name) })
		}
	}
	if req.MetadataPresent && !missingRecording && len(missingArtists) == 0 {
		return Result{Status: Absent, Reason: "not_needed"}
	}
	if !missingRecording && len(missingArtists) == 0 && req.Chain != ChainMetadata && req.Chain != ChainIdentity {
		return Result{Status: Absent, Reason: "not_needed"}
	}
	if s.Title == "" || s.Artist == "" || s.Release == "" || s.TruncatedFields > 0 {
		return Result{Status: Absent, Reason: "incomplete_input"}
	}
	// Key by the snapshot and unresolved fields, including those narrowed by prior declarations.
	keyBytes, err := json.Marshal(struct {
		Request   Request
		Recording bool
		Artists   []string
	}{Request: Request{ProfileID: req.ProfileID, Snapshot: ingest.Snapshot{
		Title: s.Title, Artist: s.Artist, Release: s.Release, DurationMS: s.DurationMS,
		DiscNumber: s.DiscNumber, TrackNumber: s.TrackNumber, Recording: s.Recording, MappedRecording: s.MappedRecording,
		ArtistNames: s.ArtistNames, ArtistMBIDs: s.ArtistMBIDs, MappedArtistMBIDs: s.MappedArtistMBIDs, ArtistMbidMappings: s.ArtistMbidMappings,
	}}, Recording: missingRecording, Artists: missingArtists})
	if err != nil {
		return Result{Status: Failed, Reason: "provider_failed"}
	}
	digest := sha256.Sum256(keyBytes)
	key := hex.EncodeToString(digest[:])
	c.mu.Lock()
	cached, ok := c.cache[key]
	if req.BypassCache && ok {
		// A user-requested reconsult removes the previous in-memory answer before consulting the
		// server, so a failed consultation cannot replay it for the next listen.
		delete(c.cache, key)
	}
	c.mu.Unlock()
	if !req.BypassCache && ok && c.now().Before(cached.until) {
		return cached.result
	}
	result := c.lookupQuery(ctx, s, missingRecording, missingArtists, s.Title, detailScope{profile: req.ProfileID, fresh: req.BypassCache})
	// An empty set of open identity fields cannot establish an identity miss.
	result.IdentityAbsent = result.IdentityAbsent && (missingRecording || len(missingArtists) > 0) && ctx.Err() == nil
	// Only a completed network lookup can establish a durable absence.
	trackData := false
	resolvedRecording := !missingRecording
	resolvedArtists := make(map[string]bool)
	for _, declaration := range result.Declarations {
		if declaration.Entity == "recording" && declaration.Field != "musicbrainz_id" {
			trackData = true
		}
		if declaration.Entity == "recording" && declaration.Field == "musicbrainz_id" {
			resolvedRecording = true
		}
		if declaration.Entity == "artist" && declaration.Field == "musicbrainz_id" {
			resolvedArtists[declaration.Name] = true
		}
	}
	allArtists := true
	for _, name := range missingArtists {
		allArtists = allArtists && resolvedArtists[name]
	}
	result.DefinitiveAbsent = !result.Retryable && !result.AmbiguousAnswer && result.Status != Failed && result.Status != Ambiguous && (!trackData || !resolvedRecording || !allArtists)
	if result.Status != Failed && !result.Retryable && ctx.Err() == nil {
		c.mu.Lock()
		if len(c.cache) >= lookupCacheSize {
			clear(c.cache)
		}
		c.cache[key] = cachedResult{result: result, until: c.now().Add(lookupCacheTTL)}
		c.mu.Unlock()
	}
	return result
}

// lookupQuery searches for text and only asks for the artists and the album attached to the
// uniquely matched song, with the normal identity checks. The album and the artists come through
// detail, so tracks that share them share the requests (#85).
func (c *Subsonic) lookupQuery(ctx context.Context, s ingest.Snapshot, recording bool, names []string, text string, scope detailScope) Result {
	const limit = 100
	resp, err := c.call(ctx, "search3", url.Values{"query": {text}, "artistCount": {"0"}, "albumCount": {"0"}, "songCount": {strconv.Itoa(limit)}})
	if err != nil {
		return Result{Status: Failed, Reason: "provider_failed"}
	}
	if len(resp.Response.Search.Songs) >= limit {
		return Result{Status: Ambiguous, Reason: "multiple_results"}
	}
	var matches []subsonicSong
	reason := "title_not_found"
	rank := map[string]int{"title_not_found": 0, "artist_differs": 1, "album_differs": 2, "duration_differs": 3, "track_differs": 4, "disc_differs": 5, "identity_differs": 6}
	for _, song := range resp.Response.Search.Songs {
		if songMatches(s, song) {
			matches = append(matches, song)
		} else {
			mismatch := songMismatch(s, song)
			if mismatch == "" {
				mismatch = "identity_differs"
			}
			if rank[mismatch] > rank[reason] {
				reason = mismatch
			}
		}
	}
	if len(matches) == 0 {
		return Result{Status: Absent, IdentityAbsent: true, Reason: reason}
	}
	if len(matches) != 1 {
		return Result{Status: Ambiguous, Reason: "multiple_results"}
	}
	song := matches[0]
	at := time.Now().UTC()
	result := Result{Status: Absent, Reason: "no_requested_data"}
	if recording && song.MediaType == "song" && validUUID(song.MBID) {
		result.Declarations = append(result.Declarations, Declaration{Entity: "recording", Field: "musicbrainz_id", Value: uuid.MustParse(song.MBID).String(), Source: sourceSubsonic, ObservedAt: at})
	}
	artists := song.Artists
	artistLookupFailed := false
	if len(artists) == 0 && song.ArtistID != "" {
		artists = []subsonicArtist{{ID: song.ArtistID, Name: song.Artist}}
	}
	for _, name := range names {
		var matches []subsonicArtist
		for _, artist := range artists {
			if equalSubsonicMetadata(name, artist.Name) {
				matches = append(matches, artist)
			}
		}
		if len(matches) != 1 {
			continue
		}
		artist := matches[0]
		if !validUUID(artist.MBID) && artist.ID != "" {
			response, err := c.detail(ctx, scope, "getArtist", artist.ID)
			if err != nil {
				artistLookupFailed = true
				continue
			}
			if !equalSubsonicMetadata(name, response.Response.Artist.Name) || (response.Response.Artist.ID != "" && response.Response.Artist.ID != artist.ID) {
				continue
			}
			artist = response.Response.Artist
		}
		if validUUID(artist.MBID) {
			result.Declarations = append(result.Declarations, Declaration{Entity: "artist", Name: name, Field: "musicbrainz_id", Value: uuid.MustParse(artist.MBID).String(), Source: sourceSubsonic, ObservedAt: at})
		}
	}
	// Preserve independently matched claims; only transport failures require another attempt.
	partial := func(status Status, retry bool) Result {
		// A useful partial declaration must not turn an ambiguous response into a durable miss.
		result.AmbiguousAnswer = status == Ambiguous
		if status == Failed {
			result.Reason = "provider_failed"
		}
		if status == Ambiguous {
			result.Reason = "identity_differs"
		}
		if len(result.Declarations) > 0 {
			result.Status = Found
		} else {
			result.Status = status
		}
		result.Retryable = retry || artistLookupFailed
		return result
	}
	// The ID came from the unique, untruncated search result on this server.
	if song.ID != "" {
		detail, err := c.call(ctx, "getSong", url.Values{"id": {song.ID}})
		if err != nil {
			return partial(Failed, true)
		}
		full := detail.Response.Song
		if full.ID != song.ID || !songMatches(s, full) {
			return partial(Ambiguous, false)
		}
		add := func(entity, field, value string) {
			if strings.TrimSpace(value) != "" {
				result.Declarations = append(result.Declarations, Declaration{Entity: entity, Field: field, Value: strings.TrimSpace(value), Source: sourceSubsonic, ObservedAt: at})
			}
		}
		for _, genre := range full.Genres {
			add("recording", "genre", genre.Name)
		}
		if full.Year > 0 && full.Year <= 9999 {
			add("recording", "recording_year", strconv.Itoa(full.Year))
		}
		for _, isrc := range full.ISRC {
			add("recording", "isrc", isrc)
		}
		if full.BPM > 0 {
			add("recording", "bpm", strconv.Itoa(full.BPM))
		}
		if full.AlbumID != "" {
			album, err := c.detail(ctx, scope, "getAlbum", full.AlbumID)
			if err != nil {
				return partial(Failed, true)
			}
			a := album.Response.Album
			if a.ID != full.AlbumID || !equalSubsonicMetadata(a.Name, s.Release) {
				return partial(Ambiguous, false)
			}
			// The album of the uniquely matched song names its own ID (#85).
			if validUUID(a.MBID) {
				add("release", "musicbrainz_id", uuid.MustParse(a.MBID).String())
			}
			for _, genre := range a.Genres {
				add("release", "genre", genre.Name)
			}
			add("release", "release_date", a.ReleaseDate.format())
			add("release", "first_release_date", a.OriginalReleaseDate.format())
		}
	}
	if len(result.Declarations) > 0 {
		result.Status = Found
		result.Reason = "found"
	}
	// A complete unique match can lack all requested identifiers despite having metadata.
	identityFound := false
	for _, declaration := range result.Declarations {
		// The album ID is not one of the requested identifiers (#85).
		if declaration.Field == "musicbrainz_id" && declaration.Entity != "release" {
			identityFound = true
		}
	}
	result.IdentityAbsent = !identityFound && !artistLookupFailed
	if result.IdentityAbsent && result.Status == Found {
		result.Reason = "identity_missing"
	}
	if artistLookupFailed {
		result.Retryable = true
		if len(result.Declarations) == 0 {
			result.Status = Failed
		}
	}
	return result
}

// IdentityCarriesMetadata marks only the combined Subsonic lookup; other providers must not implement it.
func (*Subsonic) IdentityCarriesMetadata() {}

// MissingArtistNames shares aligned identity checks with persistence.
func MissingArtistNames(s ingest.Snapshot) []string { return enrichtypes.MissingArtistNames(s) }

// validUUID uses the same identity validation as the persistence contract.
func validUUID(raw string) bool { return enrichtypes.ValidUUID(raw) }
