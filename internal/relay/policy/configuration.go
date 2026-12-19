package policy

import (
	"net/url"
	"strings"

	"github.com/ebrgr/tunetrail/internal/db"
)

// Normalize permits self-hosted HTTP(S) destinations while rejecting credentials in URLs.
func Normalize(raw, token string) (string, string, error) {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	token = strings.TrimSpace(token)
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") || u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "#") || u.Fragment != "" || token == "" || strings.ContainsAny(token, "\r\n") || len(raw) > 2048 || len(token) > 4096 {
		return "", "", db.ErrInvalidInput
	}
	return raw, token, nil
}

// StoredTargetDiagnostic checks local configuration without making a network request.
func StoredTargetDiagnostic(base, token string) Diagnostic {
	if _, _, err := Normalize(base, "placeholder"); err != nil {
		return Describe(base, "url_invalid", "")
	}
	_, normalizedToken, err := Normalize(base, token)
	if err != nil || !ValidAuthorization("Token "+normalizedToken) {
		return Describe(base, "token_invalid", "")
	}
	return Diagnostic{}
}

// ValidAuthorization rejects control bytes that net/http cannot send in a header value.
func ValidAuthorization(value string) bool {
	for i := range len(value) {
		b := value[i]
		if (b < 0x20 && b != '\t') || b == 0x7f {
			return false
		}
	}
	return true
}
