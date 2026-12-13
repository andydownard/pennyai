package main

import (
	"net/netip"
	"strings"
)

// cloudflareRanges are Cloudflare's published edge ranges
// (https://www.cloudflare.com/ips-v4 and /ips-v6). Production sits behind
// Cloudflare, so the hop Railway appends to X-Forwarded-For is one of these;
// refresh the list if Cloudflare publishes new ranges.
var cloudflareRanges = mustPrefixes(
	"173.245.48.0/20", "103.21.244.0/22", "103.22.200.0/22", "103.31.4.0/22",
	"141.101.64.0/18", "108.162.192.0/18", "190.93.240.0/20", "188.114.96.0/20",
	"197.234.240.0/22", "198.41.128.0/17", "162.158.0.0/15", "104.16.0.0/13",
	"104.24.0.0/14", "172.64.0.0/13", "131.0.72.0/22",
	"2400:cb00::/32", "2606:4700::/32", "2803:f800::/32", "2405:b500::/32",
	"2405:8100::/32", "2a06:98c0::/29", "2c0f:f248::/32",
)

func mustPrefixes(cidrs ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(cidrs))
	for i, c := range cidrs {
		out[i] = netip.MustParsePrefix(c)
	}
	return out
}

// isCloudflareIP reports whether ip is inside a Cloudflare edge range.
func isCloudflareIP(ip string) bool {
	addr, err := netip.ParseAddr(strings.TrimSpace(ip))
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	for _, p := range cloudflareRanges {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// clientBehindCloudflare returns the client for a request whose trusted hop
// is a Cloudflare edge: CF-Connecting-IP when it is a valid address (Cloudflare
// overwrites it), else the nearest hop left of the Cloudflare hops, else edge.
func clientBehindCloudflare(cfConnectingIP string, hops []string, edge string) string {
	if addr, err := netip.ParseAddr(strings.TrimSpace(cfConnectingIP)); err == nil {
		return addr.String()
	}
	for i := len(hops) - 1; i >= 0; i-- {
		if !isCloudflareIP(hops[i]) {
			return hops[i]
		}
	}
	return edge
}
