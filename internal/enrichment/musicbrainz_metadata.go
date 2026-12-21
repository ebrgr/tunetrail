package enrichment

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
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

// metadataCall uses the shared budget and keeps HTTP absence distinct from transport failure.
func (m *MusicBrainz) metadataCall(ctx context.Context, path string, query url.Values, out any) error {
	body, err := m.budget.Do(ctx, func(ctx context.Context, client *http.Client) ([]byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.endpoint+path+"?"+query.Encode(), nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", m.userAgent)
		req.Header.Set("Accept", "application/json")
		c := *client
		c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		resp, err := c.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			return nil, errMetadataNotFound
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, statusError(resp.StatusCode)
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, (8<<20)+1))
		if err != nil {
			return nil, err
		}
		if len(data) > 8<<20 {
			return nil, errors.New("MusicBrainz metadata response too large")
		}
		return data, nil
	})
	if err != nil {
		return err
	}
	return json.Unmarshal(body, out)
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

// lookupMetadata resolves at most four entities without using search by title or artist.
func (m *MusicBrainz) lookupMetadata(ctx context.Context, targets []MetadataTarget) Result {
	result := Result{Status: Absent}
	calls := 0
	for _, target := range targets {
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
		calls++
		err = m.metadataCall(ctx, "/ws/2/"+target.Entity+"/"+id.String(), url.Values{"fmt": {"json"}, "inc": {inc}}, &response)
		if errors.Is(err, errMetadataNotFound) {
			result.MetadataOutcomes = append(result.MetadataOutcomes, MetadataOutcome{Target: target, Empty: true})
			continue
		}
		if err != nil {
			result.Retryable, result.Failure = true, failureCode(err)
			continue
		}
		responseID, err := uuid.Parse(response.ID)
		if err != nil || responseID == uuid.Nil {
			result.Retryable, result.Failure = true, "invalid_response"
			continue
		}
		if responseID != id {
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
	if len(result.Declarations) > 0 {
		result.Status = Found
	} else if result.Retryable {
		result.Status = Failed
	}
	return result
}
