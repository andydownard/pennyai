package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// BRN-10: failed brand logins are limited per account. Failures are counted
// per (account, client IP) so a stranger's wrong guesses can never lock the
// real owner out: ten failures from one address in fifteen minutes lock that
// account for that address only, and the correct password from anywhere else
// still works.

func brn10Login(server *Server, email, password string, i int) int {
	rr := doRequestFromIP(server.handleBrandLogin, "/brand/login",
		map[string]string{"email": email, "password": password},
		fmt.Sprintf("10.0.%d.%d:1234", i/250, i%250+1))
	return rr.Code
}

func brn10ClearIPLimiter() {
	brandLoginIPLimiter.Range(func(k, _ any) bool { brandLoginIPLimiter.Delete(k); return true })
}

func brn10ResetIPLimiter(t *testing.T) {
	t.Helper()
	brn10ClearIPLimiter()
	t.Cleanup(brn10ClearIPLimiter)
}

// brn10ClearBackoff forgets the account-wide backoff (see the backoff tests).
func brn10ClearBackoff(server *Server) {
	server.parseLimiter.Range(func(k, _ any) bool {
		if s, ok := k.(string); ok && strings.HasPrefix(s, brandLoginBackoffPrefix) {
			server.parseLimiter.Delete(k)
		}
		return true
	})
}

// brn10LoginSameIP sends an attempt from addr, clearing the separate per-IP
// limiter and the account backoff first so only the per-(account, IP) count
// is exercised.
func brn10LoginSameIP(server *Server, email, password, addr string) int {
	brn10ClearIPLimiter()
	brn10ClearBackoff(server)
	rr := doRequestFromIP(server.handleBrandLogin, "/brand/login",
		map[string]string{"email": email, "password": password}, addr)
	return rr.Code
}

func TestBrandLogin_PerAccountLimitLocksFailingAddress(t *testing.T) {
	brn10ResetIPLimiter(t)
	server := newTestServer(t)
	brandRegister(t, server, "victim@brand.com", "password1234", "Victim Co")

	for i := 0; i < 10; i++ {
		if code := brn10LoginSameIP(server, "victim@brand.com", "wrong-guess", "10.1.1.1:1"); code != http.StatusUnauthorized {
			t.Fatalf("wrong attempt %d: got %d, want 401", i, code)
		}
	}
	if code := brn10LoginSameIP(server, "victim@brand.com", "wrong-guess", "10.1.1.1:1"); code != http.StatusTooManyRequests {
		t.Fatalf("11th attempt from same address: got %d, want 429", code)
	}
	// Case and spacing in the email do not escape the lock.
	if code := brn10LoginSameIP(server, "  VICTIM@brand.com ", "wrong-guess", "10.1.1.1:1"); code != http.StatusTooManyRequests {
		t.Fatalf("re-cased email: got %d, want 429", code)
	}
}

func TestBrandLogin_OthersFailuresNeverRefuseCorrectPassword(t *testing.T) {
	brn10ResetIPLimiter(t)
	clock := brn10InstallClock(t)
	server := newTestServer(t)
	brandRegister(t, server, "victim@brand.com", "password1234", "Victim Co")

	// An attacker burns failures against the account from several addresses,
	// as fast as the account backoff lets them.
	for i := 0; i < 30; i++ {
		brn10ClearIPLimiter()
		brn10Login(server, "victim@brand.com", "wrong-guess", i%3)
		clock.Advance(30 * time.Second)
	}
	// The owner, from their own address, still gets in (no hard lock).
	brn10ClearIPLimiter()
	if code := brn10Login(server, "victim@brand.com", "password1234", 77); code != http.StatusOK {
		t.Fatalf("owner with correct password: got %d, want 200", code)
	}
}

func TestBrandLogin_UnknownEmailFailuresCount(t *testing.T) {
	brn10ResetIPLimiter(t)
	server := newTestServer(t)
	for i := 0; i < 10; i++ {
		if code := brn10LoginSameIP(server, "nobody@brand.com", "whatever1", "10.2.2.2:1"); code != http.StatusUnauthorized {
			t.Fatalf("unknown email attempt %d: got %d, want 401", i, code)
		}
	}
	if code := brn10LoginSameIP(server, "nobody@brand.com", "whatever1", "10.2.2.2:1"); code != http.StatusTooManyRequests {
		t.Fatalf("11th unknown-email attempt: got %d, want 429", code)
	}
}

func TestBrandLogin_OtherAccountUnaffected(t *testing.T) {
	brn10ResetIPLimiter(t)
	server := newTestServer(t)
	brandRegister(t, server, "locked@brand.com", "password1234", "Locked Co")
	brandRegister(t, server, "free@brand.com", "password5678", "Free Co")

	for i := 0; i < 10; i++ {
		brn10LoginSameIP(server, "locked@brand.com", "wrong-guess", "10.3.3.3:1")
	}
	if code := brn10LoginSameIP(server, "locked@brand.com", "password1234", "10.3.3.3:1"); code != http.StatusTooManyRequests {
		t.Fatalf("locked account: got %d, want 429", code)
	}
	// Account B logs in from the address used against A.
	if code := brn10LoginSameIP(server, "free@brand.com", "password5678", "10.3.3.3:1"); code != http.StatusOK {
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
