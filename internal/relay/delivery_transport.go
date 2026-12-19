package relay

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"

	relaypolicy "github.com/ebrgr/tunetrail/internal/relay/policy"
)

// Allowlist grants exceptions by endpoint host:port or resolved IP/CIDR.
// Implementations must be safe for concurrent calls.
type Allowlist interface {
	Allows(scheme, hostPort string, ip netip.Addr) bool
}

var errDialPolicy = errors.New("relay destination blocked by policy")

// dialAllowed checks the address the kernel will actually dial, including mapped IPv4.
func dialAllowed(hostPort, sockaddr string, allow Allowlist, plainHTTP bool) bool {
	return dialPolicy(hostPort, sockaddr, allow, plainHTTP) == nil
}

// dialPolicy classifies a denial using only the category of the resolved address.
func dialPolicy(hostPort, sockaddr string, allow Allowlist, plainHTTP bool) error {
	address, err := netip.ParseAddrPort(sockaddr)
	if err != nil {
		return blockedAddress{"forbidden_range", "reserved"}
	}
	ip := address.Addr().Unmap().WithZone("")
	if IsForbiddenAddress(ip) {
		if relaypolicy.IsMetadataEndpoint(ip) {
			return blockedAddress{"metadata_endpoint", "metadata"}
		}
		return blockedAddress{"forbidden_range", addressCategory(ip)}
	}
	scheme := "https"
	if plainHTTP {
		scheme = "http"
	}
	if allow != nil {
		host, port, err := net.SplitHostPort(hostPort)
		if canonicalHost, hostErr := CanonicalHost(host); err == nil && hostErr == nil && port != "" {
			canonical := net.JoinHostPort(canonicalHost, port)
			if allow.Allows(scheme, canonical, ip) {
				return nil
			}
			if IsReservedAddress(ip) && !allow.Allows("https", canonical, ip) {
				return blockedAddress{"private_network_not_allowed", addressCategory(ip)}
			}
		}
	}
	if plainHTTP {
		return blockedAddress{"http_not_allowed", addressCategory(ip)}
	}
	if IsReservedAddress(ip) {
		return blockedAddress{"private_network_not_allowed", addressCategory(ip)}
	}
	return nil
}

// PublicHTTPSTransport dials public HTTPS addresses without proxy or network exceptions.
func PublicHTTPSTransport() *http.Transport {
	return newDeliveryTransport(nil, net.DefaultResolver, false)
}

// newDeliveryTransport checks each resolved address through Control before connect.
func newDeliveryTransport(allow Allowlist, resolver *net.Resolver, plainHTTP bool) *http.Transport {
	return &http.Transport{
		Proxy:                 nil,
		DisableKeepAlives:     true, // Recheck policy on every attempt.
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: 8 * time.Second,
		DialContext: func(ctx context.Context, network, hostPort string) (net.Conn, error) {
			dialer := net.Dialer{
				Timeout:  5 * time.Second,
				Resolver: resolver,
				Control: func(_ string, sockaddr string, _ syscall.RawConn) error {
					return dialPolicy(hostPort, sockaddr, allow, plainHTTP)
				},
			}
			// DialContext can report the first policy error when a later public address is unreachable.
			return dialer.DialContext(ctx, network, hostPort)
		},
	}
}
