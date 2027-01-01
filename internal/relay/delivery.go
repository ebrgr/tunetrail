package relay

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ebrgr/tunetrail/internal/lbtraffic"
	relaypolicy "github.com/ebrgr/tunetrail/internal/relay/policy"
	"github.com/ebrgr/tunetrail/internal/retry"
)

// Deliverer makes one bounded delivery attempt. It is safe for concurrent use.
type Deliverer struct {
	userAgent string
	https     *http.Client
	http      *http.Client
	now       func() time.Time
}

// NewDeliverer builds direct transports with an optional operator allowlist and clock. userAgent
// identifies the server in every request and is a parameter so that no caller can forget it (#163).
func NewDeliverer(userAgent string, allow Allowlist, now func() time.Time) *Deliverer {
	return newDeliverer(userAgent, allow, now, nil)
}

// newDeliverer also supports an isolated DNS resolver for transport tests.
func newDeliverer(userAgent string, allow Allowlist, now func() time.Time, resolver *net.Resolver) *Deliverer {
	if allow == nil {
		allow = Permissions(nil)
	}
	if now == nil {
		now = time.Now
	}
	client := func(plainHTTP bool) *http.Client {
		return &http.Client{
			Transport: newDeliveryTransport(allow, resolver, plainHTTP),
			Timeout:   10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	return &Deliverer{userAgent: userAgent, https: client(false), http: client(true), now: now}
}

// Deliver posts to the full submission endpoint and reports only sanitized metadata.
func (d *Deliverer) Deliver(ctx context.Context, endpoint, token string, body []byte) Result {
	resp, class, diagnostic := d.request(ctx, http.MethodPost, endpoint, token, body)
	if resp == nil {
		return Result{Class: class, Diagnostic: diagnostic}
	}
	result := Result{
		Status:        resp.StatusCode,
		Class:         statusClass(resp.StatusCode),
		ServerWait:    retry.ServerWait(resp.Header, d.now(), maxServerWait), // ISSUE-086: shared parser.
		RemainingZero: strings.TrimSpace(resp.Header.Get("X-RateLimit-Remaining")) == "0",
	}
	if result.Class == Redirect {
		result.Diagnostic = Describe(endpoint, "redirect_refused", "")
	}
	if result.Class == Auth {
		result.Diagnostic = Describe(endpoint, "token_invalid", "")
	}
	// The headers settle the attempt. A broken or oversized body cannot undo a 2xx.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, MaxResponse))
	_ = resp.Body.Close() // A close error does not change the HTTP outcome.
	return result
}

// Test validates a credential with the same dialer and permissions as delivery.
func (d *Deliverer) Test(ctx context.Context, base, token string) (string, error) {
	base, token, err := Normalize(base, token)
	if err != nil {
		return "", err
	}
	var publicPeer atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
		address, ok := info.Conn.RemoteAddr().(*net.TCPAddr)
		if !ok {
			return
		}
		ip, ok := netip.AddrFromSlice(address.IP)
		publicPeer.Store(ok && !IsReservedAddress(ip) && !IsForbiddenAddress(ip))
	}})
	resp, class, diagnostic := d.request(ctx, http.MethodGet, base+"/validate-token", token, nil)
	if resp == nil {
		return "", &ValidationError{Class: class, Diagnostic: diagnostic}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		class := statusClass(resp.StatusCode)
		code := ""
		if class == Redirect {
			code = "redirect_refused"
		}
		if class == Auth {
			code = "token_invalid"
		}
		return "", &ValidationError{Class: class, Diagnostic: Describe(base, code, ""), PublicPeer: publicPeer.Load()}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponse+1))
	if err != nil || len(data) > MaxResponse {
		return "", relaypolicy.ErrUpstream
	}
	var result struct {
		Valid    bool   `json:"valid"`
		Username string `json:"user_name"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return "", relaypolicy.ErrUpstream
	}
	if !result.Valid {
		return "", &ValidationError{Class: Auth, Diagnostic: Describe(base, "token_invalid", ""), PublicPeer: publicPeer.Load()}
	}
	return result.Username, nil
}

// request builds a bounded request with TuneTrail's public identity and sanitized errors.
func (d *Deliverer) request(ctx context.Context, method, endpoint, token string, body []byte) (*http.Response, Class, Diagnostic) {
	_, token, err := Normalize(endpoint, token)
	if err != nil {
		return nil, PolicyBlocked, Describe(endpoint, "url_invalid", "")
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSpace(endpoint), bytes.NewReader(body))
	if err != nil {
		return nil, PolicyBlocked, Describe(endpoint, "url_invalid", "")
	}
	authorization := "Token " + token
	if !relaypolicy.ValidAuthorization(authorization) {
		return nil, PolicyBlocked, Describe(endpoint, "token_invalid", "")
	}
	req.Header.Set("Authorization", authorization)
	req.Header.Set("User-Agent", d.userAgent)
	req.Header.Set("Accept", "application/json")
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}

	client := d.https
	if req.URL.Scheme == "http" {
		client = d.http
	}
	// Share the official API budget with historical reconciliation.
	if err := lbtraffic.Wait(ctx, endpoint); err != nil {
		return nil, Transient, Diagnostic{}
	}
	resp, err := client.Do(req)
	if err != nil {
		class := deliveryErrorClass(err)
		return nil, class, transportDiagnostic(endpoint, class, err)
	}
	lbtraffic.Observe(endpoint, resp.Header, resp.StatusCode)
	return resp, "", Diagnostic{}
}

// statusClass maps the HTTP status to a scheduling outcome.
func statusClass(status int) Class {
	switch {
	case status >= 200 && status < 300:
		return Success
	case status >= 300 && status < 400:
		return Redirect
	case status == http.StatusBadRequest || status == http.StatusRequestEntityTooLarge:
		return BadRequest
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return Auth
	case status == http.StatusTooManyRequests:
		return RateLimited
	case status == http.StatusRequestTimeout:
		return Transient
	case status >= 400 && status < 500:
		return Route
	case status >= 500 && status < 600:
		return Server
	default:
		return Transient
	}
}

// deliveryErrorClass discards raw errors, which can contain endpoint details.
func deliveryErrorClass(err error) Class {
	var cert *tls.CertificateVerificationError
	var hostname x509.HostnameError
	var authority x509.UnknownAuthorityError
	var invalid x509.CertificateInvalidError
	var record tls.RecordHeaderError
	var alert tls.AlertError
	var op *net.OpError
	switch {
	case errors.Is(err, errDialPolicy):
		return PolicyBlocked
	case errors.As(err, &cert), errors.As(err, &hostname), errors.As(err, &authority),
		errors.As(err, &invalid), errors.As(err, &record), errors.As(err, &alert):
		return TLS
	case errors.As(err, &op) && op.Op == "remote error":
		return TLS
	default:
		return Transient
	}
}

const maxServerWait = 30 * 24 * time.Hour
