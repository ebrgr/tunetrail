package settings

import (
	"net/url"
	"slices"
	"strings"
)

// subsonicClientKeys are the query fields every Subsonic client of TuneTrail sets by itself.
var subsonicClientKeys = []string{"query", "id", "f", "v", "c", "songCount", "albumCount", "artistCount"}

// SubsonicQuery is the single normalization of subsonic.params, shared by the connection test, the
// image search and the metadata lookup (#97). It drops an optional leading "?" and the fields that
// the clients set themselves, so no request repeats v, c or f. The order of the other fields is
// kept, so u, t and s produce the same cover addresses as before. Errors never carry the input.
func SubsonicQuery(params string) (string, error) {
	params = strings.TrimPrefix(params, "?")
	if _, err := url.ParseQuery(params); err != nil {
		return "", ErrInvalidSettings
	}
	var kept []string
	for field := range strings.SplitSeq(params, "&") {
		if field == "" {
			continue
		}
		key, value, _ := strings.Cut(field, "=")
		// ParseQuery above accepted every field, so unescaping cannot fail here.
		key, _ = url.QueryUnescape(key)
		value, _ = url.QueryUnescape(value)
		if !slices.Contains(subsonicClientKeys, key) {
			kept = append(kept, url.QueryEscape(key)+"="+url.QueryEscape(value))
		}
	}
	return strings.Join(kept, "&"), nil
}
