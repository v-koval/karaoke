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

// ClientIP returns the full client address. It is suitable for diagnostics;
// per-IP rate limiters must use RateLimitClient instead.
func (r *ClientIPResolver) ClientIP(req *http.Request) string {
	ip, ok := r.clientAddr(req)
	if !ok {
		return "unknown"
	}
	return ip.String()
}

// RateLimitClient returns the client identity used by every per-IP rate
// limiter. IPv4-mapped IPv6 addresses are unmapped, and IPv6 clients are
// grouped by their /64 prefix: one host usually controls a whole /64, so per
// address keys would let it rotate source addresses past each limit and evict
// other clients' keys.
func (r *ClientIPResolver) RateLimitClient(req *http.Request) string {
	ip, ok := r.clientAddr(req)
	if !ok {
		return "unknown"
	}
	return rateLimitAddr(ip)
}

func rateLimitAddr(ip netip.Addr) string {
	ip = ip.Unmap().WithZone("")
	if ip.Is4() {
		return ip.String()
	}
	return netip.PrefixFrom(ip, 64).Masked().String()
}

func (r *ClientIPResolver) clientAddr(req *http.Request) (netip.Addr, bool) {
	current, ok := remoteIP(req.RemoteAddr)
	if !ok {
		return netip.Addr{}, false
	}
	if !r.isTrusted(current) {
		return current, true
	}
	forwarded := req.Header.Values("X-Forwarded-For")
	if len(forwarded) == 0 {
		return current, true
	}
	parts := strings.Split(strings.Join(forwarded, ","), ",")
	hops := make([]netip.Addr, len(parts))
	for i, part := range parts {
		ip, err := netip.ParseAddr(strings.TrimSpace(part))
		if err != nil {
			return current, true
		}
		hops[i] = ip
	}
	for i := len(hops) - 1; i >= 0 && r.isTrusted(current); i-- {
		current = hops[i]
	}
	return current, true
}
