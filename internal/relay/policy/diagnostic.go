package policy

import (
	"errors"
	"net"
	"net/netip"
	"net/url"
	"strings"

	"golang.org/x/net/idna"
)

// Diagnostic contains only configured authority and stable policy codes.
type Diagnostic struct {
	Code, Scheme, Host, Port, Category string
}

// Describe extracts the configured authority without copying request data.
func Describe(endpoint, code, category string) Diagnostic {
	d := Diagnostic{Code: code, Category: category}
	if strings.TrimSpace(endpoint) != "" {
		d.Host = "invalid"
	}
	u, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return d
	}
	d.Scheme, d.Port = u.Scheme, u.Port()
	d.Host = "invalid"
	if host := u.Hostname(); asciiHostname(host) || unzonedIP(host) {
		d.Host = strings.ToLower(host)
	}
	if d.Port == "" {
		if d.Scheme == "http" {
			d.Port = "80"
		} else {
			d.Port = "443"
		}
	}
	return d
}

// relayHostLookup accepts service names with underscores, including Docker Compose aliases.
var relayHostLookup = idna.New(idna.MapForLookup(), idna.StrictDomainName(false), idna.BidiRule())

// CanonicalHost normalizes a configured DNS name or literal IP for exception matching.
func CanonicalHost(host string) (string, error) {
	host = strings.TrimSuffix(host, ".")
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.Zone() == "" {
			return ip.String(), nil
		}
		return "", errors.New("invalid relay host")
	}
	ascii, err := relayHostLookup.ToASCII(host)
	if err != nil || !asciiHostname(ascii) {
		return "", errors.New("invalid relay host")
	}
	return strings.ToLower(ascii), nil
}

// unzonedIP accepts literal addresses without interface or scope information.
func unzonedIP(host string) bool {
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Zone() == ""
}

// asciiHostname accepts ASCII hostname labels, including underscores in service names.
func asciiHostname(host string) bool {
	host = strings.TrimSuffix(host, ".")
	if len(host) > 253 {
		return false
	}
	for label := range strings.SplitSeq(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, ch := range label {
			if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '-' || ch == '_') {
				return false
			}
		}
	}
	return true
}

// HostPort returns the sanitized configured authority.
func (d Diagnostic) HostPort() string {
	if d.Host == "" {
		return ""
	}
	return net.JoinHostPort(d.Host, d.Port)
}

// ValidationError exposes only a stable class and sanitized diagnostic.
type ValidationError struct {
	Class      Class
	Diagnostic Diagnostic
	PublicPeer bool
}

func (e *ValidationError) Error() string { return string(e.Class) }
func (e *ValidationError) Unwrap() error { return ErrUpstream }

// PublicClass is the only diagnostic exposed to non-root callers.
func (e *ValidationError) PublicClass() string {
	if e.Class == Auth && e.PublicPeer {
		return "policy"
	}
	if e.Diagnostic.Code == "url_invalid" || (e.Class == PolicyBlocked && e.Diagnostic.Code == "token_invalid") {
		return "policy"
	}
	return "network"
}
