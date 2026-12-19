package relay

import (
	"net/netip"

	"github.com/ebrgr/tunetrail/internal/relay/policy"
)

type Class = policy.Class
type Result = policy.Result
type Diagnostic = policy.Diagnostic
type ValidationError = policy.ValidationError

const (
	Success       = policy.Success
	BadRequest    = policy.BadRequest
	Auth          = policy.Auth
	Redirect      = policy.Redirect
	Route         = policy.Route
	RateLimited   = policy.RateLimited
	Server        = policy.Server
	Transient     = policy.Transient
	TLS           = policy.TLS
	PolicyBlocked = policy.PolicyBlocked
	ConfigInvalid = policy.ConfigInvalid
)

// Normalize delegates to the canonical stored configuration validation.
func Normalize(raw, token string) (string, string, error) { return policy.Normalize(raw, token) }

// Describe delegates to the shared sanitized diagnostic contract.
func Describe(endpoint, code, category string) Diagnostic {
	return policy.Describe(endpoint, code, category)
}

// CanonicalHost shares the endpoint identity rules with persistence.
func CanonicalHost(host string) (string, error) { return policy.CanonicalHost(host) }

// StoredTargetDiagnostic validates stored data without network access.
func StoredTargetDiagnostic(base, token string) Diagnostic {
	return policy.StoredTargetDiagnostic(base, token)
}

// IsForbiddenAddress shares the non-overridable address policy.
func IsForbiddenAddress(ip netip.Addr) bool { return policy.IsForbiddenAddress(ip) }

// IsReservedAddress shares the reserved-network policy.
func IsReservedAddress(ip netip.Addr) bool { return policy.IsReservedAddress(ip) }

// IsReservedPrefix shares the whole-prefix exception validation.
func IsReservedPrefix(prefix netip.Prefix) bool { return policy.IsReservedPrefix(prefix) }

// ValidExceptionPrefix shares validation of operator exceptions.
func ValidExceptionPrefix(prefix netip.Prefix) bool { return policy.ValidExceptionPrefix(prefix) }
