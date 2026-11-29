package api

import (
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync"

	"github.com/labstack/echo/v4"
)

// defaultTrustedProxies is the set of peers whose forwarding headers are
// believed when ISMS_TRUSTED_PROXIES is unset: loopback, private and
// link-local addresses, i.e. a reverse proxy on the same host or network.
var defaultTrustedProxies = []string{
	"127.0.0.0/8", "::1/128",
	"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "fc00::/7",
	"169.254.0.0/16", "fe80::/10",
}

// parseTrustedProxies parses a comma-separated list of IPs and CIDRs. An empty
// list (after trimming) yields the default set. A bare IP means a single host.
func parseTrustedProxies(list string) ([]netip.Prefix, error) {
	entries := defaultTrustedProxies
	if strings.TrimSpace(list) != "" {
		entries = strings.Split(list, ",")
	}
	prefixes := make([]netip.Prefix, 0, len(entries))
	for _, e := range entries {
		e = strings.TrimSpace(e)
		var p netip.Prefix
		if parsed, err := netip.ParsePrefix(e); err == nil {
			p = netip.PrefixFrom(parsed.Addr().Unmap(), unmapBits(parsed)).Masked()
		} else if a, err := netip.ParseAddr(e); err == nil {
			a = a.Unmap()
			p = netip.PrefixFrom(a, a.BitLen())
		}
		if !p.IsValid() {
			return nil, fmt.Errorf("ISMS_TRUSTED_PROXIES: invalid entry %q: want an IP or a CIDR", e)
		}
		prefixes = append(prefixes, p)
	}
	return prefixes, nil
}

// unmapBits returns the prefix length of p, adjusted when an IPv4-mapped IPv6
// prefix (::ffff:a.b.c.d/n) is rewritten as plain IPv4.
func unmapBits(p netip.Prefix) int {
	if p.Addr().Is4In6() && p.Bits() >= 96 {
		return p.Bits() - 96
	}
	return p.Bits()
}

// setClientIPExtractor installs the client IP extractor, configured from
// ISMS_TRUSTED_PROXIES and ISMS_TRUST_CLOUDFLARE, on e. c.RealIP() then returns
// the address the server can stand behind.
func setClientIPExtractor(e *echo.Echo) error {
	trusted, err := parseTrustedProxies(os.Getenv("ISMS_TRUSTED_PROXIES"))
	if err != nil {
		return err
	}
	cf := os.Getenv("ISMS_TRUST_CLOUDFLARE")
	e.IPExtractor = clientIPExtractor(trusted, cf == "true" || cf == "1")
	return nil
}

// cloudflareHeaderWarn tells the operator that a trusted proxy sent
// Cf-Connecting-Ip while ISMS_TRUST_CLOUDFLARE is off. It takes the peer only:
// the header value is client-controlled and must not reach the log.
var cloudflareHeaderWarn = func(peer netip.Addr) {
	log.Printf("client IP: CF-Connecting-IP received from trusted proxy %s but ISMS_TRUST_CLOUDFLARE is not set; "+
		"client addresses come from X-Forwarded-For or the proxy address. "+
		"If the server is reachable only through Cloudflare (Tunnel or Authenticated Origin Pulls), set ISMS_TRUST_CLOUDFLARE=1", peer)
}

// clientIPExtractor returns the address the server can stand behind. A peer
// that is not a trusted proxy is the client and every header is ignored. Behind
// a trusted proxy the client is, in order: Cf-Connecting-Ip (when the
// Cloudflare switch is on), the nearest untrusted X-Forwarded-For hop reading
// from the right, X-Real-Ip (only when there is no X-Forwarded-For), the peer.
func clientIPExtractor(trusted []netip.Prefix, cloudflare bool) echo.IPExtractor {
	isTrusted := func(a netip.Addr) bool {
		for _, p := range trusted {
			if p.Contains(a) {
				return true
			}
		}
		return false
	}
	var warnOnce sync.Once
	return func(req *http.Request) string {
		host := req.RemoteAddr
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		peer, ok := parseHeaderIP(host)
		if !ok {
			return ""
		}
		if !isTrusted(peer) {
			return peer.String()
		}
		if cloudflare {
			if a, ok := parseHeaderIP(req.Header.Get("Cf-Connecting-Ip")); ok {
				return a.String()
			}
		} else if req.Header.Get("Cf-Connecting-Ip") != "" {
			warnOnce.Do(func() { cloudflareHeaderWarn(peer) })
		}
		if xffs := req.Header.Values("X-Forwarded-For"); len(xffs) > 0 {
			entries := strings.Split(strings.Join(xffs, ","), ",")
			nearest := peer
			for i := len(entries) - 1; i >= 0; i-- {
				a, ok := parseHeaderIP(entries[i])
				if !ok {
					return nearest.String()
				}
				if !isTrusted(a) {
					return a.String()
				}
				nearest = a
			}
			// Every hop is trusted: nearest is the leftmost, furthest from us.
			return nearest.String()
		}
		if a, ok := parseHeaderIP(req.Header.Get("X-Real-Ip")); ok {
			return a.String()
		}
		return peer.String()
	}
}

// parseHeaderIP parses a header entry: spaces and IPv6 brackets are trimmed
// and an IPv4-mapped IPv6 address is returned as IPv4.
func parseHeaderIP(s string) (netip.Addr, bool) {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "[")
	s = strings.TrimSuffix(s, "]")
	a, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}, false
	}
	return a.Unmap().WithZone(""), true
}
