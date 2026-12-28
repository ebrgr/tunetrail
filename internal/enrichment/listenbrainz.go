package enrichment

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	enrichtypes "github.com/ebrgr/tunetrail/internal/enrichment/types"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/lbtraffic"
	"github.com/ebrgr/tunetrail/internal/retry"

	"github.com/ebrgr/tunetrail/internal/relay"
	"github.com/google/uuid"
)

const (
	ListenBrainzBase   = enrichtypes.ListenBrainzBase
	ListenBrainzSource = enrichtypes.ListenBrainzSource
	maxLookupChars     = 250
)

type listenBrainzKey struct {
	profile    int32
	generation int64
	query      string
}

type listenBrainzMatch struct {
	Recording string   `json:"recording_mbid"`
	Title     string   `json:"recording_name"`
	Artist    string   `json:"artist_credit_name"`
	ArtistIDs []string `json:"artist_mbids"`
	Release   string   `json:"release_name"`
	ReleaseID string   `json:"release_mbid"`
	Metadata  struct {
		Artist struct {
			Credits []struct {
				ID   string `json:"artist_mbid"`
				Name string `json:"name"`
			} `json:"artists"`
		} `json:"artist"`
	} `json:"metadata"`
}

type cachedListenBrainzMatch struct {
	match listenBrainzMatch
	at    time.Time
}

// ListenBrainz performs bounded lookups against the official service.
type ListenBrainz struct {
	// Native production traffic shares the relay/reconciliation budget; custom transports are test seams.
	shared    bool
	endpoint  string
	userAgent string
	client    *http.Client
	interval  time.Duration
	gate      chan struct{}
	next      time.Time
	cooldown  time.Time
	cache     map[listenBrainzKey]cachedListenBrainzMatch
	now       func() time.Time // ISSUE-086: injectable clock for cooldown and pacing tests.
}

// NewListenBrainz fixes the credential destination, disables redirects and bypasses proxies.
func NewListenBrainz(userAgent string, transport http.RoundTripper) *ListenBrainz {
	shared := transport == nil
	if transport == nil {
		transport = relay.PublicHTTPSTransport()
	}
	return &ListenBrainz{shared: shared,
		endpoint: ListenBrainzBase + "/metadata/lookup/", userAgent: userAgent,
		client: &http.Client{Timeout: 5 * time.Second, Transport: transport,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		interval: time.Second, gate: make(chan struct{}, 1),
		cache: make(map[listenBrainzKey]cachedListenBrainzMatch), now: time.Now,
	}
}

// SetLimits configures the request interval and timeout before the client is used.
func (c *ListenBrainz) SetLimits(timeout, interval time.Duration) {
	c.client.Timeout = timeout
	c.interval = interval
}

// Lookup sends only text metadata and asks for structured credits when resolving artists.
func (c *ListenBrainz) Lookup(ctx context.Context, token string, request ListenBrainzRequest) Result {
	if token == "" {
		return Result{Status: Disabled}
	}
	s := request.Snapshot
	title, artist, release := strings.TrimSpace(s.Title), strings.TrimSpace(s.Artist), strings.TrimSpace(s.Release)
	if (!request.Recording && len(request.Artists) == 0) || s.TruncatedFields > 0 || title == "" || artist == "" ||
		(!validUUID(s.Recording) && !validUUID(s.MappedRecording) && release == "") ||
		utf8.RuneCountInString(title)+utf8.RuneCountInString(artist)+utf8.RuneCountInString(release) > maxLookupChars {
		return Result{Status: Absent}
	}
	query := url.Values{"artist_name": {artist}, "recording_name": {title}}
	if release != "" {
		query.Set("release_name", release)
	}
	if len(request.Artists) > 0 || len(s.ArtistMbidMappings) > 0 || len(s.ArtistMBIDs) > 0 || len(s.MappedArtistMBIDs) > 0 {
		query.Set("metadata", "true")
		query.Set("inc", "artist")
	}
	cached, failure := c.fetch(ctx, token, listenBrainzKey{request.ProfileID, request.Generation, query.Encode()}, request.BypassCache)
	if failure != "" {
		return Result{Status: Failed, Failure: failure}
	}
	// A successful mapper response is the only path that can establish a miss.
	result := cached.match.declarations(request, cached.at)
	result.IdentityAbsent = result.Status == Absent && ctx.Err() == nil && !cached.match.ambiguousIdentity(request)
	return result
}

// fetch serializes requests across profiles and caches only successful HTTP responses. A bypassed
// fetch removes the previous answer before consulting and still writes the fresh one, so a failure
// leaves nothing to replay and the other listens keep using the refreshed cache. The second result
// is empty on success and a bounded failure code otherwise (ISSUE-397).
func (c *ListenBrainz) fetch(ctx context.Context, token string, key listenBrainzKey, bypass bool) (cachedListenBrainzMatch, string) {
	select {
	case c.gate <- struct{}{}:
		defer func() { <-c.gate }()
	case <-ctx.Done():
		return cachedListenBrainzMatch{}, failureCode(ctx.Err())
	}
	if bypass {
		// A user-requested reconsult removes the previous in-memory answer before consulting the
		// mapper, so a failed or deferred consultation cannot replay it for the next listen.
		delete(c.cache, key)
	} else if cached, ok := c.cache[key]; ok && c.now().Sub(cached.at) < 10*time.Minute {
		return cached, ""
	}
	if c.now().Before(c.cooldown) {
		return cachedListenBrainzMatch{}, "cooldown"
	}
	if wait := c.next.Sub(c.now()); wait > 0 {
		ingest.ObserveWait(ctx, true)
		defer ingest.ObserveWait(ctx, false)
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return cachedListenBrainzMatch{}, failureCode(ctx.Err())
		}
	}
	ingest.ObserveWait(ctx, false)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.endpoint+"?"+key.query, nil)
	if err != nil {
		return cachedListenBrainzMatch{}, "invalid_request"
	}
	req.Header.Set("Authorization", "Token "+token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	c.next = c.now().Add(c.interval)
	// Share the official origin budget in addition to the provider-specific cache and cooldown.
	if c.shared {
		if err := lbtraffic.Wait(ctx, c.endpoint); err != nil {
			return cachedListenBrainzMatch{}, failureCode(err)
		}
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return cachedListenBrainzMatch{}, failureCode(err)
	}
	defer resp.Body.Close()
	if c.shared {
		lbtraffic.Observe(c.endpoint, resp.Header, resp.StatusCode)
	}
	if resp.StatusCode == http.StatusTooManyRequests || resp.Header.Get("X-RateLimit-Remaining") == "0" {
		c.cooldown = lookupCooldown(resp.Header, c.now())
	}
	if resp.StatusCode != http.StatusOK {
		return cachedListenBrainzMatch{}, failureCode(statusError(resp.StatusCode))
	}
	const maxBody = 64 << 10
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	var match listenBrainzMatch
	if err != nil || len(body) > maxBody || json.Unmarshal(body, &match) != nil {
		return cachedListenBrainzMatch{}, "invalid_response"
	}
	cached := cachedListenBrainzMatch{match: match, at: c.now().UTC()}
	if len(c.cache) >= 1024 {
		clear(c.cache)
	}
	c.cache[key] = cached
	return cached, ""
}

// lookupCooldown honors valid server hints and pauses briefly even without headers.
// ISSUE-086: Retry-After and X-RateLimit-Reset-In come from the shared retry.ServerWait parser;
// the absolute X-RateLimit-Reset stays here because only the ListenBrainz lookups use it.
func lookupCooldown(headers http.Header, now time.Time) time.Time {
	const limit = 24 * time.Hour
	end := now.Add(max(time.Second, retry.ServerWait(headers, now, limit)))
	if reset, err := strconv.ParseInt(headers.Get("X-RateLimit-Reset"), 10, 64); err == nil {
		end = latestTime(end, time.Unix(reset, 0))
	}
	return now.Add(min(end.Sub(now), limit))
}

// latestTime keeps the longer of two server-provided waits.
func latestTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// declarations only accepts a corroborated candidate and independently binds named credits.
func (m listenBrainzMatch) declarations(request ListenBrainzRequest, at time.Time) Result {
	s := request.Snapshot
	if m.Recording == "" {
		return Result{Status: Absent}
	}
	if !validUUID(m.Recording) || !equalMetadata(m.Title, s.Title) || !equalMetadata(m.Artist, s.Artist) ||
		(strings.TrimSpace(s.Release) != "" && !equalMetadata(m.Release, s.Release)) {
		return Result{Status: Ambiguous}
	}
	for _, pair := range [][2]string{{s.Recording, m.Recording}, {s.MappedRecording, m.Recording}, {s.ReleaseMBID, m.ReleaseID}, {s.MappedReleaseMBID, m.ReleaseID}} {
		if validUUID(pair[0]) && !sameLookupID(pair[0], pair[1]) {
			return Result{Status: Ambiguous}
		}
	}
	for _, ids := range [][]string{s.ArtistMBIDs, s.MappedArtistMBIDs} {
		for _, id := range ids {
			if validUUID(id) && !slices.ContainsFunc(m.ArtistIDs, func(candidate string) bool { return sameLookupID(id, candidate) }) {
				return Result{Status: Ambiguous}
			}
		}
		// The credited name must match an ID with a proven source position.
		for _, known := range s.PositionalArtistMappings(ids) {
			if validUUID(known.MBID) && !sameLookupID(known.MBID, m.artistID(known.Name)) {
				return Result{Status: Ambiguous}
			}
		}
	}
	for _, known := range s.ArtistMbidMappings {
		if validUUID(known.MBID) && !sameLookupID(known.MBID, m.artistID(known.Name)) {
			return Result{Status: Ambiguous}
		}
	}
	result := Result{Status: Absent}
	add := func(entity, name, id string) {
		result.Declarations = append(result.Declarations, Declaration{
			Entity: entity, Name: name, Field: "musicbrainz_id", Value: uuid.MustParse(id).String(),
			Source: ListenBrainzSource, ObservedAt: at,
		})
		result.Status = Found
	}
	if request.Recording {
		add("recording", "", m.Recording)
	}
	for _, name := range request.Artists {
		if id := m.artistID(name); id != "" {
			add("artist", name, id)
		}
	}
	return result
}

// ambiguousIdentity rejects a negative marker when a matching credit is duplicated or malformed.
func (m listenBrainzMatch) ambiguousIdentity(request ListenBrainzRequest) bool {
	if m.Recording == "" {
		return false
	}
	for _, name := range request.Artists {
		matched := 0
		for _, credit := range m.Metadata.Artist.Credits {
			if equalMetadata(credit.Name, name) {
				matched++
				if !validUUID(credit.ID) || !slices.ContainsFunc(m.ArtistIDs, func(id string) bool { return sameLookupID(id, credit.ID) }) {
					return true
				}
			}
		}
		if matched > 1 {
			return true
		}
	}
	return false
}

// artistID requires one matching credit and verifies its ID against the mapper's artist list.
func (m listenBrainzMatch) artistID(name string) string {
	credits := m.Metadata.Artist.Credits
	if len(credits) == 0 && len(m.ArtistIDs) == 1 && equalMetadata(m.Artist, name) && validUUID(m.ArtistIDs[0]) {
		return m.ArtistIDs[0]
	}
	var id string
	for _, credit := range credits {
		if !equalMetadata(credit.Name, name) {
			continue
		}
		if id != "" || !validUUID(credit.ID) {
			return ""
		}
		id = credit.ID
	}
	if slices.ContainsFunc(m.ArtistIDs, func(candidate string) bool { return sameLookupID(id, candidate) }) {
		return id
	}
	return ""
}

// sameLookupID compares UUIDs independently of their presentation.
func sameLookupID(a, b string) bool {
	left, leftErr := uuid.Parse(a)
	right, rightErr := uuid.Parse(b)
	return leftErr == nil && rightErr == nil && left != uuid.Nil && left == right
}
