package httpx

import (
	"net/http"
	"net/netip"
)

// RemoteAddress returns the client address of a request, or the zero value when it cannot be read.
// An IPv4 address mapped in IPv6 becomes plain IPv4 and the zone is removed, so that one address has
// one form everywhere (#115).
func RemoteAddress(r *http.Request) netip.Addr {
	if address, err := netip.ParseAddrPort(r.RemoteAddr); err == nil {
		return address.Addr().Unmap().WithZone("")
	}
	address, err := netip.ParseAddr(r.RemoteAddr)
	if err != nil {
		return netip.Addr{}
	}
	return address.Unmap().WithZone("")
}

// ClientKey names the client in every limit counted per client. An IPv6 connection usually receives a
// whole /64, so its addresses count together; IPv4 counts by address (#115).
func ClientKey(r *http.Request) string {
	address := RemoteAddress(r)
	if !address.IsValid() {
		return r.RemoteAddr
	}
	if address.Is6() {
		return netip.PrefixFrom(address, 64).Masked().String()
	}
	return address.String()
}
