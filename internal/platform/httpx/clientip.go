package httpx

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// ClientIP returns the address of the client that sent r (docs/framework/07 §6).
//
// trustedProxyHops is how many proxies in front of the process append to
// X-Forwarded-For (environment setting HTTP.TrustedProxyHops). With 0 the TCP peer is
// the client and X-Forwarded-For is ignored. With N > 0 the N-th address from the right
// is the client: everything to its left was written by the client and can be forged.
// When the header has fewer than N addresses the request did not come through the
// expected proxies, so the TCP peer is used.
//
// This is the only place allowed to read X-Forwarded-For.
func ClientIP(r *http.Request, trustedProxyHops int) netip.Addr {
	peer := remoteAddr(r)
	if trustedProxyHops <= 0 {
		return peer
	}
	var hops []string
	for _, v := range r.Header.Values("X-Forwarded-For") {
		for part := range strings.SplitSeq(v, ",") {
			hops = append(hops, strings.TrimSpace(part))
		}
	}
	if len(hops) < trustedProxyHops {
		return peer
	}
	addr, err := netip.ParseAddr(hops[len(hops)-trustedProxyHops])
	if err != nil {
		return peer
	}
	return addr.Unmap()
}

// ClientKey turns a client address into a rate-limit key: IPv4 as is, IPv6 as its /64
// prefix, because one subscriber usually owns a whole /64 (docs/framework/07 §6).
func ClientKey(addr netip.Addr) string {
	if !addr.IsValid() {
		return "unknown"
	}
	if addr.Is4() {
		return addr.String()
	}
	p, err := addr.Prefix(64)
	if err != nil {
		return addr.String()
	}
	return p.String()
}

func remoteAddr(r *http.Request) netip.Addr {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}
	}
	return addr.Unmap()
}
