package api

import (
	"fmt"
	"net/http"
	"net/netip"
	"strings"
)

// ParseTrustedProxies parses willow serve --trusted-proxy values: IP addresses
// or CIDR prefixes, comma separated.
func ParseTrustedProxies(values []string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, v := range values {
		for _, f := range strings.Split(v, ",") {
			if f = strings.TrimSpace(f); f == "" {
				continue
			}
			if p, err := netip.ParsePrefix(f); err == nil {
				out = append(out, p.Masked())
			} else if a, err := netip.ParseAddr(f); err == nil {
				out = append(out, netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen()))
			} else {
				return nil, fmt.Errorf("--trusted-proxy %q is not an IP address or CIDR prefix", f)
			}
		}
	}
	return out, nil
}

// ClientKey names the client a request came from, for limiting failed
// sign-ins: its IP address, or its /64 network for IPv6, where one host
// commonly holds a whole /64. The address is the connection's peer; only when
// the peer is a trusted proxy is X-Forwarded-For read, from the right, past
// further trusted proxies, so a client cannot pick its own key by sending the
// header itself.
func ClientKey(r *http.Request, trusted []netip.Prefix) string {
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	addr := ap.Addr().Unmap()
	isTrusted := func(a netip.Addr) bool {
		for _, p := range trusted {
			if p.Contains(a) {
				return true
			}
		}
		return false
	}
	if isTrusted(addr) {
		var hops []string
		for _, h := range r.Header.Values("X-Forwarded-For") {
			hops = append(hops, strings.Split(h, ",")...)
		}
		for i := len(hops) - 1; i >= 0 && isTrusted(addr); i-- {
			h := strings.TrimSpace(hops[i])
			a, err := netip.ParseAddr(h)
			if err != nil {
				ap, perr := netip.ParseAddrPort(h)
				if perr != nil {
					break
				}
				a = ap.Addr()
			}
			addr = a.Unmap()
		}
	}
	addr = addr.WithZone("")
	if addr.Is6() {
		return netip.PrefixFrom(addr, 64).Masked().String()
	}
	return addr.String()
}
