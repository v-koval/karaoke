package auth

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// ClientIPResolver derives the client address from a request, trusting
// X-Forwarded-For only across explicitly configured proxy hops.
type ClientIPResolver struct{ trusted []netip.Prefix }

func NewClientIPResolver(trusted []netip.Prefix) *ClientIPResolver {
	return &ClientIPResolver{trusted: append([]netip.Prefix(nil), trusted...)}
}

func (r *ClientIPResolver) isTrusted(ip netip.Addr) bool {
	for _, prefix := range r.trusted {
		if prefix.Contains(ip) {
			return true
		}
	}
	return false
}

func remoteIP(remote string) (netip.Addr, bool) {
	if host, _, err := net.SplitHostPort(remote); err == nil {
		ip, err := netip.ParseAddr(host)
		return ip, err == nil
	}
	ip, err := netip.ParseAddr(remote)
	return ip, err == nil
}

func (r *ClientIPResolver) ClientIP(req *http.Request) string {
	current, ok := remoteIP(req.RemoteAddr)
	if !ok {
		return "unknown"
	}
	if !r.isTrusted(current) {
		return current.String()
	}
	forwarded := req.Header.Values("X-Forwarded-For")
	if len(forwarded) == 0 {
		return current.String()
	}
	parts := strings.Split(strings.Join(forwarded, ","), ",")
	hops := make([]netip.Addr, len(parts))
	for i, part := range parts {
		ip, err := netip.ParseAddr(strings.TrimSpace(part))
		if err != nil {
			return current.String()
		}
		hops[i] = ip
	}
	for i := len(hops) - 1; i >= 0 && r.isTrusted(current); i-- {
		current = hops[i]
	}
	return current.String()
}
