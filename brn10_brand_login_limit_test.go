package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// BRN-10: the only brand login throttle was per client IP, which a caller can
// rotate. Now ten failed attempts per account in fifteen minutes lock that
// account (answer 429) whatever address the next attempt comes from.

func brn10Login(server *Server, email, password string, i int) int {
	rr := doRequestFromIP(server.handleBrandLogin, "/brand/login",
		map[string]string{"email": email, "password": password},
		fmt.Sprintf("10.0.%d.%d:1234", i/250, i%250+1))
	return rr.Code
}

func brn10ResetIPLimiter(t *testing.T) {
	t.Helper()
	clear := func() {
		brandLoginIPLimiter.Range(func(k, _ any) bool { brandLoginIPLimiter.Delete(k); return true })
	}
	clear()
	t.Cleanup(clear)
}

func TestBrandLogin_PerAccountLimitSurvivesIPRotation(t *testing.T) {
	brn10ResetIPLimiter(t)
	server := newTestServer(t)
	brandRegister(t, server, "victim@brand.com", "password1234", "Victim Co")

	for i := 0; i < 10; i++ {
		if code := brn10Login(server, "victim@brand.com", "wrong-guess", i); code != http.StatusUnauthorized {
			t.Fatalf("wrong attempt %d: got %d, want 401", i, code)
		}
	}
	if code := brn10Login(server, "victim@brand.com", "password1234", 100); code != http.StatusTooManyRequests {
		t.Fatalf("11th attempt (correct password, new IP): got %d, want 429", code)
	}
	// Case and spacing in the email do not escape the lock.
	if code := brn10Login(server, "  VICTIM@brand.com ", "password1234", 101); code != http.StatusTooManyRequests {
		t.Fatalf("re-cased email: got %d, want 429", code)
	}
}

func TestBrandLogin_UnknownEmailFailuresCount(t *testing.T) {
	brn10ResetIPLimiter(t)
	server := newTestServer(t)
	for i := 0; i < 10; i++ {
		if code := brn10Login(server, "nobody@brand.com", "whatever1", i); code != http.StatusUnauthorized {
			t.Fatalf("unknown email attempt %d: got %d, want 401", i, code)
		}
	}
	if code := brn10Login(server, "nobody@brand.com", "whatever1", 50); code != http.StatusTooManyRequests {
		t.Fatalf("11th unknown-email attempt: got %d, want 429", code)
	}
}

func TestBrandLogin_OtherAccountUnaffected(t *testing.T) {
	brn10ResetIPLimiter(t)
	server := newTestServer(t)
	brandRegister(t, server, "locked@brand.com", "password1234", "Locked Co")
	brandRegister(t, server, "free@brand.com", "password5678", "Free Co")

	for i := 0; i < 10; i++ {
		brn10Login(server, "locked@brand.com", "wrong-guess", i)
	}
	if code := brn10Login(server, "locked@brand.com", "password1234", 20); code != http.StatusTooManyRequests {
		t.Fatalf("locked account: got %d, want 429", code)
	}
	// Account B logs in from an address used against A.
	if code := brn10Login(server, "free@brand.com", "password5678", 0); code != http.StatusOK {
		t.Fatalf("other account: got %d, want 200", code)
	}
}

func TestBrandLogin_SuccessesDoNotCount(t *testing.T) {
	brn10ResetIPLimiter(t)
	server := newTestServer(t)
	brandRegister(t, server, "busy@brand.com", "password1234", "Busy Co")
	for i := 0; i < 12; i++ {
		if code := brn10Login(server, "busy@brand.com", "password1234", i); code != http.StatusOK {
			t.Fatalf("correct login %d: got %d, want 200", i, code)
		}
	}
}

func TestBrandLogin_WrongPasswordStill401UnderLimit(t *testing.T) {
	brn10ResetIPLimiter(t)
	server := newTestServer(t)
	brandRegister(t, server, "compat@brand.com", "password1234", "Compat Co")
	rr := doRequestFromIP(server.handleBrandLogin, "/brand/login",
		map[string]string{"email": "compat@brand.com", "password": "nope-nope"}, "10.9.9.9:1")
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("wrong password: got %d, want 401", rr.Code)
	}
	if !strings.Contains(rr.Body.String(), "Invalid email or password") {
		t.Fatalf("body = %s, want 'Invalid email or password'", rr.Body.String())
	}
}

func TestBrandLogin_OverlongEmailRejected401(t *testing.T) {
	brn10ResetIPLimiter(t)
	server := newTestServer(t)
	long := strings.Repeat("a", 300) + "@brand.com"
	rr := doRequestFromIP(server.handleBrandLogin, "/brand/login",
		map[string]string{"email": long, "password": "whatever1"}, "10.8.8.8:1")
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("overlong email: got %d, want 401", rr.Code)
	}
	n := 0
	server.parseLimiter.Range(func(k, _ any) bool {
		if s, ok := k.(string); ok && strings.Contains(s, long) {
			n++
		}
		return true
	})
	if n != 0 {
		t.Fatal("overlong email was stored as a limiter key")
	}
}
