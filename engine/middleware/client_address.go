package middleware

import (
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"

	"github.com/ebrgr/tunetrail/internal/httpx"
	"github.com/rs/zerolog"
)

const forwardedForHeader = "X-Forwarded-For"

// ClientAddress replaces RemoteAddr with the address of the real client when the connection comes from
// a trusted proxy (#115). Everything after it reads only RemoteAddr. X-Forwarded-For is the only header
// it reads: X-Real-IP, True-Client-IP and Forwarded are ignored, whoever sends them.
func ClientAddress(trusted []netip.Prefix, l *zerolog.Logger) func(http.Handler) http.Handler {
	var notice sync.Once
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if forwarded := r.Header.Values(forwardedForHeader); len(forwarded) > 0 {
				peer := httpx.RemoteAddress(r)
				if client := forwardedClient(peer, forwarded, trusted); client != peer {
					// Keep the usual address:port form; the client's own port is unknown.
					r.RemoteAddr = netip.AddrPortFrom(client, 0).String()
				} else if localNetwork(peer) && !isTrusted(peer, trusted) {
					// One line per process. Only a nearby address can cause it, so that a visitor from
					// the internet cannot spend it and have its own address suggested as a proxy.
					notice.Do(func() {
						l.Warn().Msgf("A request from %s carried the X-Forwarded-For header, which was ignored because that address is not a trusted proxy. "+
							"If it is your reverse proxy, set TUNETRAIL_TRUSTED_PROXIES=%s and restart; until then, everyone behind it shares the same limits, such as sign-in attempts", peer, peer)
					})
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// forwardedClient walks X-Forwarded-For from the end, which is the part written by the nearest proxy,
// for as long as the address reached is a trusted proxy. What a client wrote itself is further left and
// is never reached. An unreadable entry ends the walk at the last trusted proxy; when every address is
// trusted, the client is the first one of the list.
func forwardedClient(peer netip.Addr, forwarded []string, trusted []netip.Prefix) netip.Addr {
	client := peer
	// Several header lines are one list, in the order received.
	for _, line := range slices.Backward(forwarded) {
		for line != "" {
			if !isTrusted(client, trusted) {
				return client
			}
			entry := line
			if comma := strings.LastIndexByte(line, ','); comma >= 0 {
				line, entry = line[:comma], line[comma+1:]
			} else {
				line = ""
			}
			if entry = strings.TrimSpace(entry); entry == "" {
				continue
			}
			hop, ok := parseHop(entry)
			if !ok {
				return client
			}
			client = hop
		}
	}
	return client
}

// parseHop reads an address with an optional port or brackets, in the forms that proxies write.
func parseHop(entry string) (netip.Addr, bool) {
	address, err := netip.ParseAddr(strings.TrimSuffix(strings.TrimPrefix(entry, "["), "]"))
	if err != nil {
		withPort, err := netip.ParseAddrPort(entry)
		if err != nil {
			return netip.Addr{}, false
		}
		address = withPort.Addr()
	}
	// Prefix.Contains never matches a mapped or zoned address, so both forms are reduced first.
	return address.Unmap().WithZone(""), true
}

func isTrusted(address netip.Addr, trusted []netip.Prefix) bool {
	return slices.ContainsFunc(trusted, func(p netip.Prefix) bool { return p.Contains(address) })
}

// localNetwork tells whether an address belongs to this computer or to a private network.
func localNetwork(address netip.Addr) bool {
	return address.IsLoopback() || address.IsPrivate() || address.IsLinkLocalUnicast()
}
