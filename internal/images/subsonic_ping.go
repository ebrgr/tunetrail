package images

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"
	"time"

	"github.com/ebrgr/tunetrail/internal/settings"
)

// TestSubsonic validates a connection without saving settings or fetching listening history.
func TestSubsonic(ctx context.Context, baseURL, params, userAgent string) error {
	// The same normalization as the image search and the metadata lookup, so a passing test means
	// that they send the same credentials (#97).
	auth, err := settings.SubsonicQuery(params)
	if err != nil {
		return fmt.Errorf("invalid Subsonic parameters")
	}
	// Semantic version, as in subsonic.go; LMS rejects "1" (Koito #211).
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(baseURL, "/")+"/rest/ping.view?"+auth+"&f=json&v=1.13.0&c="+subsonicClient, nil)
	if err != nil {
		return fmt.Errorf("invalid Subsonic address")
	}
	// Identify the connection test with the same client header as the image search.
	req.Header.Set("User-Agent", userAgent)
	client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("Subsonic connection unavailable: %s", connectionFailure(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("Subsonic returned HTTP %d", resp.StatusCode)
	}
	const limit = 8 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(body) > limit {
		return fmt.Errorf("invalid Subsonic response size")
	}
	var result struct {
		Response struct {
			Status string `json:"status"`
			Error  struct {
				Code int `json:"code"`
			} `json:"error"`
		} `json:"subsonic-response"`
	}
	if json.Unmarshal(body, &result) != nil {
		return fmt.Errorf("invalid Subsonic response")
	}
	switch result.Response.Status {
	case "ok":
		return nil
	case "failed":
		return fmt.Errorf("Subsonic refused the request: %s (code %d)", subsonicRefusal(result.Response.Error.Code), result.Response.Error.Code)
	default:
		return fmt.Errorf("invalid Subsonic response")
	}
}

// connectionFailure names the common causes. The original error carries the address with its
// credentials, so it is never returned (#154).
func connectionFailure(err error) string {
	var name *net.DNSError
	var timeout net.Error
	switch {
	case errors.As(err, &name):
		return "the server name was not found"
	case errors.As(err, &timeout) && timeout.Timeout():
		return "the server did not answer in time"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "the server refused the connection"
	default:
		return "the server could not be reached"
	}
}

// subsonicRefusal words the OpenSubsonic error codes. The server's own message is left out, because it may
// repeat what was sent (#154).
func subsonicRefusal(code int) string {
	switch code {
	case 10:
		return "a required parameter is missing"
	case 40:
		return "wrong username or password"
	case 41, 42:
		return "this authentication method is not supported"
	case 43:
		return "more than one authentication method was sent"
	case 44:
		return "invalid API key"
	case 50:
		return "the user is not authorized"
	default:
		return "unexpected error"
	}
}
