package enrichment

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

// A pass is bounded so other work can use the shared one-request-per-second budget.
const metadataCallLimit = 4

var errMetadataNotFound = errors.New("MusicBrainz entity not found")

type mbTag struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

type mbMetadata struct {
	ID               string  `json:"id"`
	Genres           []mbTag `json:"genres"`
	Tags             []mbTag `json:"tags"`
	Date             string  `json:"date"`
	FirstReleaseDate string  `json:"first-release-date"`
	Country          string  `json:"country"`
	ReleaseGroup     *struct {
		ID               string `json:"id"`
		FirstReleaseDate string `json:"first-release-date"`
	} `json:"release-group"`
}

// metadataCall returns the path that answered. It uses the shared budget and keeps HTTP absence distinct from transport failure.
func (m *MusicBrainz) metadataCall(ctx context.Context, path string, query url.Values, out any) (string, error) {
	body, answered, err := m.fetch(ctx, path, query, errMetadataNotFound)
	if err != nil {
		return answered, err
	}
	return answered, json.Unmarshal(body, out)
}

// rankedTags chooses positive-vote names deterministically and excludes duplicate genres from tags.
func rankedTags(tags []mbTag, limit int, exclude map[string]bool) []string {
	slices.SortFunc(tags, func(a, b mbTag) int {
		if a.Count != b.Count {
			return b.Count - a.Count
		}
		return strings.Compare(a.Name, b.Name)
	})
	var result []string
	seen := map[string]bool{}
	for _, t := range tags {
		name := strings.TrimSpace(t.Name)
		key := strings.ToLower(name)
		if name == "" || t.Count <= 0 || exclude[key] || seen[key] {
			continue
		}
		result = append(result, name)
		seen[key] = true
		if len(result) == limit {
			break
		}
	}
	return result
}

// validMetadataDate accepts only real year, month or day precision.
func validMetadataDate(s string) bool {
	for _, layout := range []string{"2006", "2006-01", "2006-01-02"} {
		if len(s) == len(layout) {
			_, err := time.Parse(layout, s)
			return err == nil && !strings.HasPrefix(s, "0000")
		}
	}
	return false
}

// lookupMetadata resolves the targets of a request with at most four requests, without using search
// by title or artist. An album is fetched with its track list, so the recordings of a known album
// are answered by the request that answered the album (#85).
func (m *MusicBrainz) lookupMetadata(ctx context.Context, req Request) Result {
	result := Result{Status: Absent}
	calls := 0
	otherFailure := false
	// A reconsult reads the album again once, not once per target.
	fresh := req.BypassCache
	for _, target := range req.MetadataTargets {
		if calls >= metadataCallLimit {
			result.Retryable = true
			break
		}
		id, err := uuid.Parse(target.MBID)
		if err != nil || id == uuid.Nil || (target.Entity != "recording" && target.Entity != "release" && target.Entity != "release-group" && target.Entity != "artist") {
			continue
		}
		inc := "genres+tags"
		if target.Entity == "release" {
			inc += "+release-groups"
		}
		var response mbMetadata
		var answered string
		fromAlbum, asked, err := m.albumMetadata(ctx, req, target, id, fresh, &response)
		calls += asked
		if asked > 0 {
			fresh = false
		}
		if !fromAlbum && err == nil {
			if calls >= metadataCallLimit {
				result.Retryable = true
				break
			}
			calls++
			answered, err = m.metadataCall(ctx, "/ws/2/"+target.Entity+"/"+id.String(), url.Values{"fmt": {"json"}, "inc": {inc}}, &response)
		}
		if errors.Is(err, errMetadataNotFound) {
			result.MetadataOutcomes = append(result.MetadataOutcomes, MetadataOutcome{Target: target, Empty: true})
			continue
		}
		if err != nil {
			result.Retryable, result.Failure = true, failureCode(err)
			if until := overloadedUntil(err); until.IsZero() {
				otherFailure = true
			} else {
				result.BusyUntil = until
				// Retry the remaining targets later, before the whole lookup deadline expires.
				if errors.Is(err, context.DeadlineExceeded) {
					break
				}
			}
			continue
		}
		responseID, err := uuid.Parse(response.ID)
		if err != nil || responseID == uuid.Nil {
			result.Retryable, result.Failure, otherFailure = true, "invalid_response", true
			continue
		}
		// A merged identifier answers from the entity it was merged into (ISSUE-402). An answer taken
		// from an album already has the ID that was asked for.
		if !fromAlbum && responseID != id && !strings.EqualFold(answered, "/ws/2/"+target.Entity+"/"+responseID.String()) {
			result.MetadataOutcomes = append(result.MetadataOutcomes, MetadataOutcome{Target: target, Empty: true})
			continue
		}
		// The direct recording response contains the earliest publication date.
		before := len(result.Declarations)
		add := func(field, value string) {
			if value != "" {
				entity := target.Entity
				if entity == "release-group" {
					entity = "release"
				}
				result.Declarations = append(result.Declarations, Declaration{Entity: entity, Name: target.Name, Field: field, Value: value, Source: musicBrainzSource, ObservedAt: time.Now().UTC()})
			}
		}
		if target.Entity == "release-group" {
			if validMetadataDate(response.FirstReleaseDate) {
				add("first_release_date", response.FirstReleaseDate)
			}
			result.MetadataOutcomes = append(result.MetadataOutcomes, MetadataOutcome{Target: target, Empty: len(result.Declarations) == before})
			continue
		}
		limit := 2
		if target.Entity == "recording" {
			limit = 1
		}
		genres := rankedTags(response.Genres, limit, nil)
		for _, genre := range genres {
			add("genre", genre)
		}
		if target.Entity != "recording" {
			allGenres := map[string]bool{}
			for _, genre := range response.Genres {
				allGenres[strings.ToLower(strings.TrimSpace(genre.Name))] = true
			}
			for _, tag := range rankedTags(response.Tags, 2, allGenres) {
				add("tag", tag)
			}
		}
		switch target.Entity {
		case "recording":
			if validMetadataDate(response.FirstReleaseDate) {
				add("first_recording_date", response.FirstReleaseDate)
			}
		case "release":
			if validMetadataDate(response.Date) {
				add("release_date", response.Date)
			}
			// A group date alone does not mean the edition itself supplied data.
			emptyEdition := len(result.Declarations) == before
			groupPresent := response.ReleaseGroup != nil && (target.GroupMBID == "" || strings.EqualFold(target.GroupMBID, response.ReleaseGroup.ID)) && validMetadataDate(response.ReleaseGroup.FirstReleaseDate)
			if groupPresent {
				add("first_release_date", response.ReleaseGroup.FirstReleaseDate)
			}
			result.MetadataOutcomes = append(result.MetadataOutcomes, MetadataOutcome{Target: target, Empty: emptyEdition || !groupPresent})
			continue
		case "artist":
			if len(response.Country) == 2 {
				add("artist_origin_country", response.Country)
			}
		}
		result.MetadataOutcomes = append(result.MetadataOutcomes, MetadataOutcome{Target: target, Empty: len(result.Declarations) == before})
	}
	if otherFailure {
		// Another cause also failed, so this pass must spend its attempt (ISSUE-402).
		result.BusyUntil = time.Time{}
	}
	if len(result.Declarations) > 0 {
		result.Status = Found
	} else if result.Retryable {
		result.Status = Failed
	}
	return result
}
