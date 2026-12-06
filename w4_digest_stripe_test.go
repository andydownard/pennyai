package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// HYG-10 remainder: the brand digest goes out exactly once per seven-day
// period, even when runs overlap, and never to a brand-new account; the Stripe
// Checkout call has a bounded client. B-R4: no test reaches a real host
// (egress_guard_test.go).

// dueDigestBrand registers a brand with an approved deal whose last digest
// went out eight days ago, so it is due now.
func dueDigestBrand(t *testing.T, server *Server, email string) int {
	t.Helper()
	cookie, id := brandRegister(t, server, email, "password1234", "Due Co")
	createTestDeal(t, server, cookie)
	if _, err := server.db.Exec("UPDATE brand_users SET last_digest_at = datetime('now', '-8 days') WHERE id = ?", id); err != nil {
		t.Fatalf("backdate last_digest_at: %v", err)
	}
	return id
}

func TestBrandDigest_ConcurrentRunsSendOnce(t *testing.T) {
	server := newTestServer(t)
	server.config.SendGridAPIKey = "test-key"
	sent := countSendGrid(t)
	dueDigestBrand(t, server, "race@brand.com")

	// Paired with TestBrandDigest_ApprovedBrandDueGetsExactlyOne (two runs in
	// a row), which proves the same guard deterministically.
	hammer(t, 5, func(int) { server.sendPendingBrandDigests() })

	if got := atomic.LoadInt32(sent); got != 1 {
		t.Fatalf("five overlapping digest runs sent %d emails, want exactly 1", got)
	}
}

func TestBrandDigest_OncePerPeriod(t *testing.T) {
	server := newTestServer(t)
	server.config.SendGridAPIKey = "test-key"
	sent := countSendGrid(t)
	id := dueDigestBrand(t, server, "period@brand.com")

	server.sendPendingBrandDigests()
	server.sendPendingBrandDigests()
	if got := atomic.LoadInt32(sent); got != 1 {
		t.Fatalf("first period: %d emails, want 1", got)
	}

	// Six days later the brand is still inside the period: nothing goes out.
	server.db.Exec("UPDATE brand_users SET last_digest_at = datetime('now', '-6 days') WHERE id = ?", id)
	server.sendPendingBrandDigests()
	if got := atomic.LoadInt32(sent); got != 1 {
		t.Fatalf("six days after a digest: %d emails in total, want still 1", got)
	}

	// Once the period has passed, the next run sends exactly one more.
	server.db.Exec("UPDATE brand_users SET last_digest_at = datetime('now', '-8 days') WHERE id = ?", id)
	server.sendPendingBrandDigests()
	server.sendPendingBrandDigests()
	if got := atomic.LoadInt32(sent); got != 2 {
		t.Fatalf("second period: %d emails in total, want 2", got)
	}
}

// A brand registered moments ago whose deal is approved at once (the admin
// fast path) is still not mailed: registration stamps last_digest_at, so the
// first recap is due a week later. Concurrent runs do not change that.
func TestBrandDigest_BrandNewApprovedAccountNotMailedEvenConcurrently(t *testing.T) {
	server := newTestServer(t)
	server.config.SendGridAPIKey = "test-key"
	sent := countSendGrid(t)
	cookie, id := brandRegister(t, server, "brandnew@brand.com", "password1234", "BrandNew Co")
	createTestDeal(t, server, cookie)

	hammer(t, 3, func(int) { server.sendPendingBrandDigests() })
	if err := server.sendBrandDigest(fmt.Sprint(id), "brandnew@brand.com", "BrandNew Co"); err != nil {
		t.Fatalf("sendBrandDigest: %v", err)
	}
	if got := atomic.LoadInt32(sent); got != 0 {
		t.Fatalf("brand-new account got %d digest emails, want 0", got)
	}
}

// =============================================================================
// Stripe Checkout client timeout
// =============================================================================

func TestStripeHTTPClient_HasBoundedTimeout(t *testing.T) {
	if stripeHTTPClient.Timeout <= 0 || stripeHTTPClient.Timeout > 30*time.Second {
		t.Fatalf("stripeHTTPClient.Timeout = %v, want a bound between 0 and 30s", stripeHTTPClient.Timeout)
	}
}

func TestBrandDeposit_StalledStripeTimesOut(t *testing.T) {
	server := newTestServer(t)
	server.config.StripeSecretKey = "sk_test_stub"
	cookie, id := brandRegister(t, server, "dep-stall@brand.com", "password1234", "StallCo")

	old := stripeHTTPClient.Timeout
	stripeHTTPClient.Timeout = 100 * time.Millisecond
	t.Cleanup(func() { stripeHTTPClient.Timeout = old })

	var calls int32
	stubDefaultClient(t, func(r *http.Request) (*http.Response, error) {
		atomic.AddInt32(&calls, 1)
		select {
		case <-r.Context().Done():
			return nil, r.Context().Err()
		case <-time.After(3 * time.Second):
			return stubResponse(200, `{"id":"cs_late","url":"https://checkout.stripe.com/c/pay/cs_late"}`), nil
		}
	})

	start := time.Now()
	rr := doRequest(server.handleBrandDeposit, "POST", "/brand/deposit", map[string]int{"amount_cents": 10000}, []*http.Cookie{cookie})
	elapsed := time.Since(start)

	if elapsed > 2*time.Second {
		t.Fatalf("deposit waited %v on a stalled Stripe, want the client timeout to end it", elapsed)
	}
	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("stalled Stripe: got %d, want 500: %s", rr.Code, rr.Body.String())
	}
	if n := atomic.LoadInt32(&calls); n != 1 {
		t.Fatalf("Stripe saw %d requests, want 1", n)
	}
	if b := brandBalance(t, server, id); b != 0 {
		t.Fatalf("balance moved to %d on a failed checkout", b)
	}
	if n := brandTxnCount(t, server, id); n != 0 {
		t.Fatalf("%d ledger rows written on a failed checkout", n)
	}
}

// =============================================================================
// Egress guard
// =============================================================================

type countingTransport struct{ n int32 }

func (c *countingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	atomic.AddInt32(&c.n, 1)
	return stubResponse(200, "ok"), nil
}

func TestEgressGuard_BlocksExternalHosts(t *testing.T) {
	next := &countingTransport{}
	g := &egressGuard{next: next, blocked: map[string]int{}}
	for _, u := range []string{
		"https://api.sendgrid.com/v3/mail/send",
		"https://api.stripe.com/v1/checkout/sessions",
		"https://api.anthropic.com/v1/messages",
		"https://generativelanguage.googleapis.com/v1beta/models",
		"https://api.openai.com/v1/chat/completions",
		"https://places.googleapis.com/v1/places:autocomplete",
		"https://img.logo.dev/example.com",
		"https://api.bluecartapi.com/request",
		"http://10.0.0.1/internal",
	} {
		req := httptest.NewRequest("POST", u, nil)
		if _, err := g.RoundTrip(req); err == nil {
			t.Errorf("%s: guard let the request through", u)
		}
	}
	if n := atomic.LoadInt32(&next.n); n != 0 {
		t.Fatalf("guard forwarded %d external requests, want 0", n)
	}
	if v := g.violations(); len(v) != 9 {
		t.Fatalf("guard recorded %d violations, want 9: %v", len(v), v)
	}
}

func TestEgressGuard_AllowsLoopback(t *testing.T) {
	next := &countingTransport{}
	g := &egressGuard{next: next, blocked: map[string]int{}}
	for _, u := range []string{"http://127.0.0.1:8080/x", "http://localhost:9/x", "http://[::1]:7/x"} {
		req := httptest.NewRequest("GET", u, nil)
		if _, err := g.RoundTrip(req); err != nil {
			t.Errorf("%s: %v", u, err)
		}
	}
	if n := atomic.LoadInt32(&next.n); n != 3 {
		t.Fatalf("guard forwarded %d loopback requests, want 3", n)
	}
	if v := g.violations(); len(v) != 0 {
		t.Fatalf("loopback recorded as violations: %v", v)
	}
}

func TestEgressGuard_IsInstalled(t *testing.T) {
	if http.DefaultTransport != http.RoundTripper(testEgressGuard) {
		t.Fatalf("http.DefaultTransport is %T, want the test egress guard", http.DefaultTransport)
	}
	// A real local server is still reachable through the default client.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	defer srv.Close()
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatalf("loopback request through the guard: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 204 {
		t.Fatalf("status %d, want 204", resp.StatusCode)
	}
}

// stubAsyncAnthropic points anthropicBaseURL at a local server that answers
// 500, for tests whose handler starts an async Anthropic call (the enhanced
// receipt pass). Each request arriving is signalled on the returned channel.
// Pair it with awaitAsyncAnthropic so the test waits for the call before the
// cleanup restores anthropicBaseURL.
func stubAsyncAnthropic(t *testing.T) chan struct{} {
	t.Helper()
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")
	arrived := make(chan struct{}, 16)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"error":"stub"}`))
		arrived <- struct{}{}
	}))
	t.Cleanup(srv.Close)
	old := anthropicBaseURL
	anthropicBaseURL = srv.URL
	t.Cleanup(func() { anthropicBaseURL = old })
	return arrived
}

// awaitAsyncAnthropic waits until the stub has seen one request.
func awaitAsyncAnthropic(t *testing.T, arrived chan struct{}) {
	t.Helper()
	select {
	case <-arrived:
	case <-time.After(10 * time.Second):
		t.Errorf("the async Anthropic call never reached the local stub")
	}
}
