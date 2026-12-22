package webquery

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestTimezoneCookieDecoding preserves old browser cookies and timezone precedence.
func TestTimezoneCookieDecoding(t *testing.T) {
	for _, tc := range []struct {
		name, cookie, query, want string
		forced                    *time.Location
		fallback                  bool
	}{
		{name: "escaped", cookie: "America%2FSao_Paulo", want: "America/Sao_Paulo"},
		{name: "plain", cookie: "America/Sao_Paulo", want: "America/Sao_Paulo"},
		{name: "escaped alias", cookie: "Asia%2FKatmandu", want: "Asia/Kathmandu"},
		{name: "plain alias", cookie: "Asia/Katmandu", want: "Asia/Kathmandu"},
		{name: "escaped plus", cookie: "Etc%2FGMT%2B3", want: "Etc/GMT+3"},
		{name: "plain plus", cookie: "Etc/GMT+3", want: "Etc/GMT+3"},
		{name: "malformed escape", cookie: "America%2", fallback: true},
		{name: "unknown zone", cookie: "Unknown%2FZone", fallback: true},
		{name: "decode only once", cookie: "America%252FSao_Paulo", fallback: true},
		{name: "query wins", cookie: "America%2FSao_Paulo", query: "Asia%2FTokyo", want: "Asia/Tokyo"},
		{name: "forced wins", cookie: "America%2FSao_Paulo", query: "Asia%2FTokyo", forced: time.UTC, want: "UTC"},
		{name: "invalid query falls through", cookie: "America%2FSao_Paulo", query: "Unknown%2FZone", want: "America/Sao_Paulo"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/?tz="+tc.query, nil)
			r.AddCookie(&http.Cookie{Name: "tz", Value: tc.cookie})
			got := TimezoneWithForce(r, tc.forced)
			if tc.fallback {
				if got != time.Local {
					t.Fatalf("invalid cookie resolved to %s instead of server default", got)
				}
			} else if got.String() != tc.want {
				t.Fatalf("timezone = %s, want %s", got, tc.want)
			}
		})
	}
}
