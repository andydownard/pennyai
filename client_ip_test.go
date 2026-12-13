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
