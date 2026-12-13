package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

// FIX_LIST row 24: rate limits keyed on the leftmost X-Forwarded-For entry,
// which the client writes. Railway's proxy appends the address it saw, so the
// rightmost entry is the one a client cannot choose.

func TestGetClientIP_UsesRightmostHopBehindRailway(t *testing.T) {
	t.Setenv("RAILWAY_ENVIRONMENT_NAME", "production")
	cases := []struct{ xff, want string }{
		{"203.0.113.5", "203.0.113.5"},
		{"1.1.1.1, 203.0.113.5", "203.0.113.5"},
		{"spoofed, 2.2.2.2 ,  203.0.113.5 ", "203.0.113.5"},
		{"1.1.1.1, ", "1.1.1.1"},
	}
	for _, c := range cases {
		req := httptest.NewRequest("GET", "/", nil)
		req.RemoteAddr = "10.0.0.9:5555"
		req.Header.Set("X-Forwarded-For", c.xff)
		if got := getClientIP(req); got != c.want {
			t.Errorf("XFF %q: got %q, want %q", c.xff, got, c.want)
		}
	}
}

func TestGetClientIP_BlankXFFFallsBackToRemoteAddr(t *testing.T) {
	t.Setenv("RAILWAY_ENVIRONMENT_NAME", "production")
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "10.0.0.9:5555"
	req.Header.Set("X-Forwarded-For", " , ")
	if got := getClientIP(req); got != "10.0.0.9" {
		t.Fatalf("got %q, want RemoteAddr 10.0.0.9", got)
	}
}

// Production sits behind Cloudflare, so Railway's appended (rightmost) hop is
// a Cloudflare edge. Then the client is CF-Connecting-IP, or failing that the
// hop Cloudflare itself appended, just left of its edge.
func TestGetClientIP_BehindCloudflare(t *testing.T) {
	t.Setenv("RAILWAY_ENVIRONMENT_NAME", "production")
	cases := []struct{ name, xff, cfip, want string }{
		{"cf header wins over a spoofed chain", "6.6.6.6, 172.64.1.1", "198.51.100.7", "198.51.100.7"},
		{"no cf header: hop left of the edge", "6.6.6.6, 198.51.100.7, 172.64.1.1", "", "198.51.100.7"},
		{"two cf hops are skipped", "198.51.100.7, 104.16.0.5, 162.158.9.9", "", "198.51.100.7"},
		{"ipv6 edge", "2001:db8::7, 2606:4700::1", "", "2001:db8::7"},
		{"ipv6 cf header", "x, 2606:4700::1", "2001:db8::9", "2001:db8::9"},
		{"unparseable cf header falls back", "198.51.100.7, 172.64.1.1", "not-an-ip", "198.51.100.7"},
		{"only a cf hop", "172.64.1.1", "", "172.64.1.1"},
		{"cf header ignored when not via cloudflare", "203.0.113.5", "1.2.3.4", "203.0.113.5"},
		{"cf header ignored with a spoofed cf hop on the left", "172.64.1.1, 203.0.113.5", "1.2.3.4", "203.0.113.5"},
	}
	for _, c := range cases {
		req := httptest.NewRequest("GET", "/", nil)
		req.RemoteAddr = "10.0.0.9:5555"
		req.Header.Set("X-Forwarded-For", c.xff)
		if c.cfip != "" {
			req.Header.Set("CF-Connecting-IP", c.cfip)
		}
		if got := getClientIP(req); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

// Off Railway the peer is the only trusted hop; a Cloudflare peer still
// yields CF-Connecting-IP, any other peer ignores it.
func TestGetClientIP_CloudflarePeerOffRailway(t *testing.T) {
	t.Setenv("RAILWAY_ENVIRONMENT_NAME", "")
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "172.64.1.1:443"
	req.Header.Set("CF-Connecting-IP", "198.51.100.7")
	if got := getClientIP(req); got != "198.51.100.7" {
		t.Fatalf("cloudflare peer: got %q, want 198.51.100.7", got)
	}
	req2 := httptest.NewRequest("GET", "/", nil)
	req2.RemoteAddr = "192.168.1.1:443"
	req2.Header.Set("CF-Connecting-IP", "198.51.100.7")
	if got := getClientIP(req2); got != "192.168.1.1" {
		t.Fatalf("non-cloudflare peer: got %q, want 192.168.1.1", got)
	}
}

func TestIsCloudflareIP(t *testing.T) {
	for ip, want := range map[string]bool{
		"173.245.48.1": true, "104.16.0.1": true, "172.71.255.255": true, "2a06:98c1::1": true,
		"172.72.0.1": false, "8.8.8.8": false, "2001:db8::1": false, "garbage": false, "": false,
	} {
		if got := isCloudflareIP(ip); got != want {
			t.Errorf("isCloudflareIP(%q) = %v, want %v", ip, got, want)
		}
	}
}

// Shoppers sharing one Cloudflare edge are separate rate-limit keys.
func TestBrandLogin_SharedCloudflareEdgeIsNotOneBucket(t *testing.T) {
	t.Setenv("RAILWAY_ENVIRONMENT_NAME", "production")
	server := newTestServer(t)
	clear := func() {
		for i := 0; i < 12; i++ {
			brandLoginIPLimiter.Delete(fmt.Sprintf("198.51.100.%d", i))
		}
	}
	clear()
	t.Cleanup(clear)
	for i := 0; i < 12; i++ {
		body := []byte(fmt.Sprintf(`{"email":"edge%d@brand.com","password":"wrongpass1"}`, i))
		req := httptest.NewRequest("POST", "/brand/login", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "10.0.0.9:5555"
		req.Header.Set("X-Forwarded-For", fmt.Sprintf("198.51.100.%d, 172.64.1.1", i))
		req.Header.Set("CF-Connecting-IP", fmt.Sprintf("198.51.100.%d", i))
		rr := httptest.NewRecorder()
		server.handleBrandLogin(rr, req)
		if rr.Code == http.StatusTooManyRequests {
			t.Fatalf("login %d from its own address behind a shared edge was throttled", i+1)
		}
	}
}

// Through Cloudflare, rotating a fake leftmost entry does not escape the
// limit either: CF-Connecting-IP stays the client's real address.
func TestBrandLogin_SpoofedLeftmostBehindCloudflareStillLimited(t *testing.T) {
	t.Setenv("RAILWAY_ENVIRONMENT_NAME", "production")
	server := newTestServer(t)
	brandLoginIPLimiter.Delete("198.51.100.88")
	t.Cleanup(func() { brandLoginIPLimiter.Delete("198.51.100.88") })
	var last int
	for i := 0; i < 11; i++ {
		body := []byte(fmt.Sprintf(`{"email":"cfspoof%d@brand.com","password":"wrongpass1"}`, i))
		req := httptest.NewRequest("POST", "/brand/login", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "10.0.0.9:5555"
		req.Header.Set("X-Forwarded-For", fmt.Sprintf("192.0.2.%d, 172.64.1.1", i))
		req.Header.Set("CF-Connecting-IP", "198.51.100.88")
		rr := httptest.NewRecorder()
		server.handleBrandLogin(rr, req)
		last = rr.Code
	}
	if last != http.StatusTooManyRequests {
		t.Fatalf("11th login behind cloudflare with a rotated leftmost XFF: got %d, want 429", last)
	}
}

// A client rotating a fake leftmost entry still hits the brand login limit,
// because every request carries the same proxy-appended rightmost hop.
func TestBrandLogin_SpoofedLeftmostXFFDoesNotEscapeIPLimit(t *testing.T) {
	t.Setenv("RAILWAY_ENVIRONMENT_NAME", "production")
	server := newTestServer(t)
	brandLoginIPLimiter.Delete("198.51.100.77")
	t.Cleanup(func() { brandLoginIPLimiter.Delete("198.51.100.77") })

	var last int
	for i := 0; i < 11; i++ {
		body := []byte(fmt.Sprintf(`{"email":"nobody%d@brand.com","password":"wrongpass1"}`, i))
		req := httptest.NewRequest("POST", "/brand/login", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "10.0.0.9:5555"
		req.Header.Set("X-Forwarded-For", fmt.Sprintf("192.0.2.%d, 198.51.100.77", i))
		rr := httptest.NewRecorder()
		server.handleBrandLogin(rr, req)
		last = rr.Code
	}
	if last != http.StatusTooManyRequests {
		t.Fatalf("11th login with a rotated leftmost XFF: got %d, want 429", last)
	}
}
