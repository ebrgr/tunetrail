package listenbrainz

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

// ValidateSubmit applies api_tools.py validation before any admission or now-playing side effect.
// It returns normalized JSON while retaining unknown metadata for the existing adapter.
func ValidateSubmit(raw []byte, now time.Time) ([]byte, error) {
	if !utf8.Valid(raw) {
		return nil, fmt.Errorf("Cannot parse JSON document: invalid UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("Cannot parse JSON document")
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("Cannot parse JSON document: trailing data")
	}
	if doc == nil {
		return nil, fmt.Errorf("Invalid JSON document submitted.")
	}
	payload, ok := doc["payload"].([]any)
	if !ok {
		return nil, fmt.Errorf("The payload in the JSON document should be a list of listens.")
	}
	if len(payload) == 0 {
		return nil, fmt.Errorf("JSON document does not contain any listens")
	}
	if len(payload) > 1000 {
		return nil, fmt.Errorf("Too many listens. You may not submit more than 1000 listens at once.")
	}
	if len(raw) > len(payload)*10240 {
		return nil, fmt.Errorf("JSON document is too large. Each listens may not be larger than 10240 bytes.")
	}
	kind, _ := doc["listen_type"].(string)
	if kind != "single" && kind != "import" && kind != "playing_now" {
		return nil, fmt.Errorf("JSON document requires a valid listen_type key.")
	}
	if kind != "import" && len(payload) > 1 {
		return nil, fmt.Errorf("JSON document contains more than listen for a single/playing_now. It should contain only one.")
	}
	for _, value := range payload {
		item, ok := value.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("Listen must be an object.")
		}
		if kind != "playing_now" {
			value, exists := item["listened_at"]
			if !exists {
				return nil, fmt.Errorf("JSON document must contain the key listened_at at the top level.")
			}
			ts, err := integer(value)
			if err != nil {
				return nil, fmt.Errorf("JSON document must contain an int value for listened_at.")
			}
			if ts < 1033410600 {
				return nil, fmt.Errorf("Value for key listened_at is too low. listened_at timestamp should be greater than 1033410600 (2002-10-01 00:00:00 UTC).")
			}
			if ts >= now.Unix()+3600 {
				return nil, fmt.Errorf("Value for key listened_at is too high.")
			}
			if _, numeric := value.(json.Number); !numeric {
				item["listened_at"] = ts
			}
			if len(item) > 2 {
				return nil, fmt.Errorf("JSON document may only contain listened_at and track_metadata top level keys")
			}
		} else {
			// Preserve TuneTrail's existing explicit playback-start extension (ISSUE-189).
			for key := range item {
				if key != "track_metadata" && key != "listened_at" {
					return nil, fmt.Errorf("JSON document may only contain track_metadata as top level key when submitting playing_now.")
				}
			}
		}
		meta, ok := item["track_metadata"].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("track_metadata must be an object.")
		}
		for _, key := range []string{"track_name", "artist_name", "release_name"} {
			value, exists := meta[key]
			if !exists {
				if key == "release_name" {
					continue
				}
				return nil, fmt.Errorf("JSON document does not contain required field track_metadata.%s.", key)
			}
			if key == "release_name" && value == nil {
				continue
			}
			name, ok := value.(string)
			if !ok {
				return nil, fmt.Errorf("track_metadata.%s must be a single string.", key)
			}
			name = strings.TrimSpace(name)
			if name == "" && key != "release_name" {
				return nil, fmt.Errorf("field track_metadata.%s is empty.", key)
			}
			// Keep an explicitly empty release for the v1 MSID NULL/empty distinction.
			meta[key] = name
		}
		if value, exists := meta["additional_info"]; exists {
			info, ok := value.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("track_metadata.additional_info must be an object.")
			}
			if err := validateAdditionalInfo(info); err != nil {
				return nil, err
			}
		}
	}
	if containsNull(doc) {
		return nil, fmt.Errorf("JSON document may not contain null characters.")
	}
	normalized, err := json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("normalize ListenBrainz submission: %w", err)
	}
	return normalized, nil
}

// integer mirrors Python int conversion for submitted numeric and string timestamps.
func integer(value any) (int64, error) {
	switch v := value.(type) {
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return n, nil
		}
		f, err := v.Float64()
		if err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && f >= math.MinInt64 && f < math.MaxInt64 {
			return int64(f), nil
		}
	case string:
		return strconv.ParseInt(strings.TrimSpace(v), 10, 64)
	case bool:
		if v {
			return 1, nil
		}
		return 0, nil
	}
	return 0, fmt.Errorf("not an integer")
}

// validateAdditionalInfo preserves empty artist-ID slots required by Navidrome's positional credits.
func validateAdditionalInfo(info map[string]any) error {
	if value, exists := info["tags"]; exists {
		tags, ok := value.([]any)
		if !ok {
			return fmt.Errorf("track_metadata.additional_info.tags must be an array.")
		}
		if len(tags) > 50 {
			return fmt.Errorf("JSON document may not contain more than 50 items in track_metadata.additional_info.tags.")
		}
		for _, value := range tags {
			tag, ok := value.(string)
			if !ok {
				return fmt.Errorf("track_metadata.additional_info.tags entries must be strings.")
			}
			if utf8.RuneCountInString(tag) > 64 {
				return fmt.Errorf("JSON document may not contain track_metadata.additional_info.tags longer than 64 characters.")
			}
		}
	}
	for _, base := range []string{"duration", "duration_played"} {
		_, seconds := info[base]
		_, millis := info[base+"_ms"]
		if seconds && millis {
			return fmt.Errorf("JSON document should not contain both %s and %s_ms.", base, base)
		}
		for _, unit := range []string{"", "_ms"} {
			key := base + unit
			value, exists := info[key]
			if !exists {
				continue
			}
			// Upstream tolerates duration strings and decimals via int(float(value)).
			var text string
			switch v := value.(type) {
			case json.Number:
				text = v.String()
			case string:
				text = v
			case bool:
				if v {
					text = "1"
				} else {
					text = "0"
				}
			}
			f, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
			if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f < 1 {
				return fmt.Errorf("Value for %s is invalid, should be a positive integer.", key)
			}
			limit := int64(24 * 24 * 60 * 60)
			if unit != "" {
				limit *= 1000
			}
			if f >= float64(limit+1) {
				return fmt.Errorf("Value for %s is too large, max permitted value is %d", key, limit)
			}
			info[key] = int64(f)
		}
	}
	for _, key := range []string{"release_mbid", "recording_mbid", "release_group_mbid", "track_mbid"} {
		value, exists := info[key]
		if !exists {
			continue
		}
		if value == nil || value == "" {
			delete(info, key)
			continue
		}
		text, ok := value.(string)
		if !ok {
			return fmt.Errorf("%s MBID format invalid.", key)
		}
		if _, err := uuid.Parse(text); err != nil {
			return fmt.Errorf("%s MBID format invalid.", key)
		}
	}
	for _, key := range []string{"artist_mbids", "work_mbids"} {
		value, exists := info[key]
		if !exists {
			continue
		}
		if value == nil {
			delete(info, key)
			continue
		}
		values, ok := value.([]any)
		if !ok {
			return fmt.Errorf("track_metadata.additional_info.%s must be an array.", key)
		}
		for i, value := range values {
			if value == nil || value == "" {
				values[i] = ""
				continue
			}
			text, ok := value.(string)
			if !ok {
				return fmt.Errorf("%s MBID format invalid.", key)
			}
			if _, err := uuid.Parse(text); err != nil {
				return fmt.Errorf("%s MBID format invalid.", key)
			}
		}
	}
	return nil
}

// containsNull checks keys as well as recursively nested, otherwise unknown metadata.
func containsNull(value any) bool {
	switch v := value.(type) {
	case string:
		return strings.ContainsRune(v, 0)
	case map[string]any:
		for k, x := range v {
			if strings.ContainsRune(k, 0) || containsNull(x) {
				return true
			}
		}
	case []any:
		if slices.ContainsFunc(v, containsNull) {
			return true
		}
	}
	return false
}
