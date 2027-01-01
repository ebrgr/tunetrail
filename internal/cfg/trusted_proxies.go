package cfg

import (
	"fmt"
	"net/netip"
	"strings"
)

// TRUSTED_PROXIES_ENV lists the reverse proxies allowed to say who the client is (#115). The name is
// new, so it has no KOITO_* alias. Like the other network settings, it is read only from the environment.
const TRUSTED_PROXIES_ENV = "TUNETRAIL_TRUSTED_PROXIES"

// parseTrustedProxies reads a comma-separated list of addresses and networks. Empty items are skipped.
func parseTrustedProxies(list string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for item := range strings.SplitSeq(list, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		prefix, ok := parseProxy(item)
		if !ok {
			return nil, fmt.Errorf("%s: %q is not an IP address or network; use a comma-separated list such as 127.0.0.1,172.18.0.0/16", TRUSTED_PROXIES_ENV, item)
		}
		// Trusting everybody would let any client choose its own address.
		if prefix.Bits() == 0 {
			return nil, fmt.Errorf("%s: %q includes every address, so any client could pretend to be another; list only the addresses of your reverse proxies", TRUSTED_PROXIES_ENV, item)
		}
		out = append(out, prefix)
	}
	return out, nil
}

// parseProxy accepts one address or network, and turns IPv4 mapped in IPv6 into plain IPv4, the form in
// which client addresses are compared.
func parseProxy(item string) (netip.Prefix, bool) {
	prefix, err := netip.ParsePrefix(item)
	if err != nil {
		address, err := netip.ParseAddr(item)
		if err != nil || address.Zone() != "" {
			return netip.Prefix{}, false
		}
		prefix = netip.PrefixFrom(address, address.BitLen())
	}
	if prefix.Addr().Is4In6() && prefix.Bits() >= 96 {
		prefix = netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-96)
	}
	return prefix.Masked(), true
}

// TrustedProxies returns the configured reverse proxies; empty means that forwarded headers are ignored.
func TrustedProxies() []netip.Prefix {
	lock.RLock()
	defer lock.RUnlock()
	return globalConfig.trustedProxies
}
