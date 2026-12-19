package types

import (
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"strings"

	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/google/uuid"
)

// InstanceKey maps a configured or previously stored instance string to the key used for equality.
// URL-shaped values collapse onto the hash of the endpoint without user info, query or fragment,
// so rows recorded by earlier versions — including URLs with embedded credentials — still match
// the validated configuration, and opaque values such as the Subsonic hash pass through unchanged.
func InstanceKey(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw
	}
	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""
	u.Path = strings.TrimRight(u.Path, "/")
	sum := sha256.Sum256([]byte(u.String()))
	return hex.EncodeToString(sum[:])
}

// MissingArtistNames avoids inferring positions from partial or invalid ID lists.
func MissingArtistNames(s ingest.Snapshot) []string {
	// Keep holes in an aligned list and avoid reinterpreting compacted historical lists.
	names := s.ArtistCreditNames()
	if len(names) == 0 || (len(s.ArtistMBIDs) > 0 && len(s.ArtistMBIDs) != len(names)) || (len(s.MappedArtistMBIDs) > 0 && len(s.MappedArtistMBIDs) != len(names)) {
		return nil
	}
	known := make(map[string]bool)
	for _, m := range s.ArtistMbidMappings {
		if ValidUUID(m.MBID) {
			known[m.Name] = true
		}
	}
	for i, name := range names {
		if (len(s.ArtistMBIDs) == len(names) && ValidUUID(s.ArtistMBIDs[i])) || (len(s.MappedArtistMBIDs) == len(names) && ValidUUID(s.MappedArtistMBIDs[i])) {
			known[name] = true
		}
	}
	var missing []string
	seen := make(map[string]bool)
	for _, name := range names {
		key := strings.ToLower(strings.TrimSpace(name))
		if key == "" || seen[key] {
			return nil
		}
		seen[key] = true
		if !known[name] {
			missing = append(missing, name)
		}
	}
	return missing
}

// ValidUUID validates identifiers shared by providers and persistence.
func ValidUUID(raw string) bool { id, err := uuid.Parse(raw); return err == nil && id != uuid.Nil }
