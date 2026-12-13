package main

import (
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"
)

// BRN-10 (PR 166 review): on top of the per-(account, IP) limit, failed logins
// slow the whole account down, from every address: after three failures each
// further attempt must wait 1s, 2s, 4s ... up to 30s since the last failure.
// It is never a hard lock: once the wait is over the correct password works,
// and a success clears the backoff.

type brn10Clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *brn10Clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *brn10Clock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// brn10InstallClock makes the account backoff read a clock the test moves.
func brn10InstallClock(t *testing.T) *brn10Clock {
	t.Helper()
	c := &brn10Clock{now: time.Now()}
	old := brandLoginNow
	brandLoginNow = c.Now
	t.Cleanup(func() { brandLoginNow = old })
	return c
}

// brn10From sends one attempt from a fresh address each time (i picks it),
// clearing the per-IP limiter so only the account backoff is in play.
func brn10From(server *Server, email, password string, i int) *http.Response {
	brn10ClearIPLimiter()
	rr := doRequestFromIP(server.handleBrandLogin, "/brand/login",
		map[string]string{"email": email, "password": password},
		fmt.Sprintf("10.20.%d.%d:1", i/250, i%250+1))
	return rr.Result()
}

func TestBrandLoginBackoff_CrossIPGuessesAreSlowedAndDouble(t *testing.T) {
	brn10ResetIPLimiter(t)
	clock := brn10InstallClock(t)
	server := newTestServer(t)
	brandRegister(t, server, "slow@brand.com", "password1234", "Slow Co")

	ip := 0
	next := func(pw string) *http.Response { ip++; return brn10From(server, "slow@brand.com", pw, ip) }

	// Three free failures, each from a new address.
	for i := 0; i < 3; i++ {
		if code := next("wrong-guess").StatusCode; code != http.StatusUnauthorized {
			t.Fatalf("free failure %d: got %d, want 401", i, code)
		}
	}
	// Then the wait doubles: 1s, 2s, 4s ... and an early attempt from any
	// address is refused with Retry-After, without testing the password.
	for _, wait := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second} {
		res := next("password1234")
		if res.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("attempt before the %v wait: got %d, want 429", wait, res.StatusCode)
		}
		if ra := res.Header.Get("Retry-After"); ra != fmt.Sprint(int(wait.Seconds())) {
			t.Errorf("Retry-After = %q, want %d", ra, int(wait.Seconds()))
		}
		clock.Advance(wait - time.Millisecond)
		if code := next("wrong-guess").StatusCode; code != http.StatusTooManyRequests {
			t.Fatalf("attempt just before %v: got %d, want 429", wait, code)
		}
		clock.Advance(time.Millisecond)
		if code := next("wrong-guess").StatusCode; code != http.StatusUnauthorized {
			t.Fatalf("attempt after %v: got %d, want 401", wait, code)
		}
	}
}

func TestBrandLoginBackoff_CapsAt30sAndOwnerAlwaysGetsIn(t *testing.T) {
	brn10ResetIPLimiter(t)
	clock := brn10InstallClock(t)
	server := newTestServer(t)
	brandRegister(t, server, "owner@brand.com", "password1234", "Owner Co")

	// A distributed attacker keeps guessing as fast as the backoff allows.
	for i := 0; i < 40; i++ {
		if code := brn10From(server, "owner@brand.com", "wrong-guess", i).StatusCode; code != http.StatusUnauthorized {
			t.Fatalf("paced guess %d: got %d, want 401 (never a hard lock)", i, code)
		}
		clock.Advance(30 * time.Second)
	}
	// The wait never grows past 30s, and the correct password then works.
	if code := brn10From(server, "owner@brand.com", "password1234", 999).StatusCode; code != http.StatusOK {
		t.Fatalf("owner after the capped wait: got %d, want 200", code)
	}
}

func TestBrandLoginBackoff_SuccessResets(t *testing.T) {
	brn10ResetIPLimiter(t)
	clock := brn10InstallClock(t)
	server := newTestServer(t)
	brandRegister(t, server, "reset@brand.com", "password1234", "Reset Co")

	for i := 0; i < 5; i++ {
		brn10From(server, "reset@brand.com", "wrong-guess", i)
		clock.Advance(30 * time.Second)
	}
	if code := brn10From(server, "reset@brand.com", "password1234", 50).StatusCode; code != http.StatusOK {
		t.Fatalf("correct password after the wait: got %d, want 200", code)
	}
	// Cleared: three failures in a row are free again.
	for i := 0; i < 3; i++ {
		if code := brn10From(server, "reset@brand.com", "wrong-guess", 60+i).StatusCode; code != http.StatusUnauthorized {
			t.Fatalf("failure %d after a success: got %d, want 401", i, code)
		}
	}
}

func TestBrandLoginBackoff_ParallelBurstFromManyIPsGetsOneGuess(t *testing.T) {
	brn10ResetIPLimiter(t)
	clock := brn10InstallClock(t)
	server := newTestServer(t)
	brandRegister(t, server, "burst@brand.com", "password1234", "Burst Co")
	for i := 0; i < 3; i++ {
		brn10From(server, "burst@brand.com", "wrong-guess", i)
	}
	clock.Advance(time.Second) // exactly one attempt is now due

	var wg sync.WaitGroup
	codes := make(chan int, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			rr := doRequestFromIP(server.handleBrandLogin, "/brand/login",
				map[string]string{"email": "burst@brand.com", "password": "wrong-guess"},
				fmt.Sprintf("10.30.0.%d:1", i+1))
			codes <- rr.Code
		}(i)
	}
	wg.Wait()
	close(codes)
	tested := 0
	for c := range codes {
		if c != http.StatusTooManyRequests {
			tested++
		}
	}
	if tested != 1 {
		t.Fatalf("%d parallel guesses reached the password check, want exactly 1", tested)
	}
}

func TestBrandLoginBackoff_OtherAccountUnaffected(t *testing.T) {
	brn10ResetIPLimiter(t)
	brn10InstallClock(t)
	server := newTestServer(t)
	brandRegister(t, server, "hit@brand.com", "password1234", "Hit Co")
	brandRegister(t, server, "calm@brand.com", "password5678", "Calm Co")
	for i := 0; i < 8; i++ {
		brn10From(server, "hit@brand.com", "wrong-guess", i)
	}
	if code := brn10From(server, "calm@brand.com", "password5678", 0).StatusCode; code != http.StatusOK {
		t.Fatalf("other account: got %d, want 200", code)
	}
}
