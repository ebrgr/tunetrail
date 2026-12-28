package enrichment

import (
	"context"
	"net/url"
	"strings"
)

// SupportsMetadataSearch covers the entity endpoints that provide descriptive metadata.
func (*MusicBrainz) SupportsMetadataSearch(entity string) bool {
	return entity == "recording" || entity == "release" || entity == "artist"
}

// SearchMetadata requires a unique service answer before fetching its descriptive metadata.
func (m *MusicBrainz) SearchMetadata(ctx context.Context, req Request, text string) Result {
	if len(req.MetadataTargets) != 1 {
		return Result{Status: Absent}
	}
	target := req.MetadataTargets[0]
	if !m.SupportsMetadataSearch(target.Entity) {
		return Result{Status: Absent}
	}
	type match struct {
		ID string `json:"id"`
	}
	var response struct {
		Count      int     `json:"count"`
		Recordings []match `json:"recordings"`
		Releases   []match `json:"releases"`
		Artists    []match `json:"artists"`
	}
	query := luceneEscape(text)
	// MusicBrainz defaults to the entity name, so split our artist/title prefill into named fields.
	if target.Entity == "recording" && req.Snapshot.Artist != "" {
		if title, ok := strings.CutPrefix(text, req.Snapshot.Artist+" "); ok && strings.TrimSpace(title) != "" {
			query = `recording:"` + luceneEscape(strings.TrimSpace(title)) + `" AND artist:"` + luceneEscape(req.Snapshot.Artist) + `"`
		}
	}
	if _, err := m.metadataCall(ctx, "/ws/2/"+target.Entity, url.Values{"query": {query}, "fmt": {"json"}, "limit": {"2"}}, &response); err != nil {
		return Result{Status: Failed}
	}
	matches := response.Recordings
	if target.Entity == "release" {
		matches = response.Releases
	}
	if target.Entity == "artist" {
		matches = response.Artists
	}
	if response.Count > 1 || len(matches) > 1 {
		return Result{Status: Ambiguous}
	}
	if len(matches) == 0 {
		return Result{Status: Absent}
	}
	target.MBID = matches[0].ID
	target.GroupMBID = ""
	return m.lookupMetadata(ctx, Request{ProfileID: req.ProfileID, MetadataTargets: []MetadataTarget{target}, BypassCache: true})
}

// SupportsMetadataSearch keeps Navidrome's song matching scoped to a track.
func (*Subsonic) SupportsMetadataSearch(entity string) bool { return entity == "recording" }

// SearchMetadata reuses the strict title, artist and album matching of the ingest provider. The
// user asked for this search, so the album is read from the server again (#85).
func (c *Subsonic) SearchMetadata(ctx context.Context, req Request, text string) Result {
	return c.lookupQuery(ctx, req.Snapshot, false, nil, text, detailScope{profile: req.ProfileID, fresh: true})
}
