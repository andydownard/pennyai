package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// BRN-8: brand registration was unthrottled and every new account (verified=1,
// no proof of ownership) was due for the weekly digest within the hour. Now:
// five sign-ups per hour per IP, plain addresses only, a fresh account is not
// due for seven days, and the digest goes only to brands with an approved deal.

// countSendGrid stubs http.DefaultClient and counts weekly recap emails sent
// through SendGrid (registration's verify email is not counted).
// Tests using it must not run in parallel.
func countSendGrid(t *testing.T) *int32 {
	t.Helper()
	var n int32
	stubDefaultClient(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "api.sendgrid.com" {
			body, _ := io.ReadAll(r.Body)
			if strings.Contains(string(body), "Weekly Recap") {
				atomic.AddInt32(&n, 1)
			}
		}
		return stubResponse(202, ""), nil
	})
	return &n
}

// doRequestFromIP POSTs JSON to a handler with a chosen RemoteAddr.
func doRequestFromIP(handler http.HandlerFunc, path string, body interface{}, remoteAddr string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	b, _ := json.Marshal(body)
	req := httptest.NewRequest("POST", path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = remoteAddr
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rr := httptest.NewRecorder()
	handler(rr, req)
	return rr
}

func brandUserCountByEmail(t *testing.T, server *Server, email string) int {
	t.Helper()
	var n int
	server.db.QueryRow("SELECT COUNT(*) FROM brand_users WHERE email = ?", email).Scan(&n)
	return n
}

func TestBrandRegister_RateLimitedPerIP(t *testing.T) {
	server := newTestServer(t) // each test server has its own limiter store
	for i := 0; i < 5; i++ {
		brandRegister(t, server, fmt.Sprintf("rl%d@brand.com", i), "password1234", fmt.Sprintf("RL %d", i))
	}
	rr := doRequest(server.handleBrandRegister, "POST", "/brand/register", map[string]string{
		"email":        "rl5@brand.com",
		"password":     "password1234",
		"company_name": "RL 5",
	}, nil)
	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("sixth registration from one IP: got %d, want 429: %s", rr.Code, rr.Body.String())
	}
	if n := brandUserCountByEmail(t, server, "rl5@brand.com"); n != 0 {
		t.Fatalf("throttled registration created %d brand_users rows, want 0", n)
	}

	// A different address is not affected.
	req := map[string]string{"email": "other@brand.com", "password": "password1234", "company_name": "Other"}
	rr2 := doRequestFromIP(server.handleBrandRegister, "/brand/register", req, "198.51.100.7:4321")
	if rr2.Code != http.StatusOK {
		t.Fatalf("registration from another IP: got %d, want 200: %s", rr2.Code, rr2.Body.String())
	}
}

func TestBrandRegister_RejectsDisplayNameAddress(t *testing.T) {
	server := newTestServer(t)
	rr := doRequest(server.handleBrandRegister, "POST", "/brand/register", map[string]string{
		"email":        "Jane <jane@brand.com>",
		"password":     "password1234",
		"company_name": "Jane Co",
	}, nil)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("display-name address: got %d, want 400: %s", rr.Code, rr.Body.String())
	}
	var n int
	server.db.QueryRow("SELECT COUNT(*) FROM brand_users").Scan(&n)
	if n != 0 {
		t.Fatalf("rejected registration created %d rows", n)
	}
}

func TestBrandRegister_PlainAddressStillAccepted(t *testing.T) {
	server := newTestServer(t)
	brandRegister(t, server, "  Plain@Brand.com ", "password1234", "Plain Co")
	if n := brandUserCountByEmail(t, server, "plain@brand.com"); n != 1 {
		t.Fatalf("plain address stored %d times under its normalised form, want 1", n)
	}
}

func TestBrandDigest_NewUnapprovedBrandGetsNoEmail(t *testing.T) {
	server := newTestServer(t)
	server.config.SendGridAPIKey = "test-key"
	sent := countSendGrid(t)

	_, id := brandRegister(t, server, "fresh@brand.com", "password1234", "Fresh Co")
	markBrandVerified(t, server, id) // only the missing approved deal may block it
	server.db.Exec("UPDATE brand_users SET last_digest_at = NULL WHERE id = ?", id)

	server.sendPendingBrandDigests()
	if got := atomic.LoadInt32(sent); got != 0 {
		t.Fatalf("brand with no approved deal got %d digest emails, want 0", got)
	}
}

func TestBrandDigest_UnapprovedDealGetsNoEmail(t *testing.T) {
	server := newTestServer(t)
	server.config.SendGridAPIKey = "test-key"
	sent := countSendGrid(t)

	cookie, id := brandRegister(t, server, "pending@brand.com", "password1234", "Pending Co")
	markBrandVerified(t, server, id)
	dealID := createTestDeal(t, server, cookie)
	server.db.Exec("UPDATE brand_deals SET review_status = 'pending' WHERE id = ?", dealID)
	server.db.Exec("UPDATE brand_users SET last_digest_at = datetime('now', '-8 days') WHERE id = ?", id)

	server.sendPendingBrandDigests()
	if got := atomic.LoadInt32(sent); got != 0 {
		t.Fatalf("brand whose only deal is unapproved got %d digest emails, want 0", got)
	}
}

func TestBrandDigest_ApprovedBrandDueGetsExactlyOne(t *testing.T) {
	server := newTestServer(t)
	server.config.SendGridAPIKey = "test-key"
	sent := countSendGrid(t)

	cookie, id := brandRegister(t, server, "due@brand.com", "password1234", "Due Co")
	createTestDeal(t, server, cookie)
	server.db.Exec("UPDATE brand_users SET last_digest_at = datetime('now', '-8 days') WHERE id = ?", id)
	markBrandVerified(t, server, id)

	// Another approved brand that is not due must not be mailed.
	cookieB, idB := brandRegister(t, server, "notdue@brand.com", "password1234", "NotDue Co")
	markBrandVerified(t, server, idB)
	createTestDeal(t, server, cookieB)

	server.sendPendingBrandDigests()
	server.sendPendingBrandDigests()

	if got := atomic.LoadInt32(sent); got != 1 {
		t.Fatalf("due approved brand: got %d SendGrid requests over two runs, want exactly 1", got)
	}
	var last string
	if err := server.db.QueryRow("SELECT last_digest_at FROM brand_users WHERE id = ?", id).Scan(&last); err != nil {
		t.Fatalf("read last_digest_at: %v", err)
	}
	ts, err := parseDBTime(last)
	if err != nil {
		t.Fatalf("parse last_digest_at %q: %v", last, err)
	}
	if d := time.Since(ts); d > time.Minute || d < -time.Minute {
		t.Fatalf("last_digest_at = %s, want within the last minute", last)
	}
}

func TestBrandDigest_FreshRegistrationNotDue(t *testing.T) {
	server := newTestServer(t)
	server.config.SendGridAPIKey = "test-key"
	sent := countSendGrid(t)

	cookie, id := brandRegister(t, server, "new@brand.com", "password1234", "New Co")
	markBrandVerified(t, server, id)
	createTestDeal(t, server, cookie)

	server.sendPendingBrandDigests()
	if got := atomic.LoadInt32(sent); got != 0 {
		t.Fatalf("freshly registered brand got %d digest emails, want 0", got)
	}
}

func TestBrandDigest_OptOutStillRespected(t *testing.T) {
	server := newTestServer(t)
	server.config.SendGridAPIKey = "test-key"
	sent := countSendGrid(t)

	cookie, id := brandRegister(t, server, "optout@brand.com", "password1234", "OptOut Co")
	markBrandVerified(t, server, id)
	createTestDeal(t, server, cookie)
	server.db.Exec("UPDATE brand_users SET digest_opt_out = 1, last_digest_at = datetime('now', '-8 days') WHERE id = ?", id)

	server.sendPendingBrandDigests()
	if got := atomic.LoadInt32(sent); got != 0 {
		t.Fatalf("opted-out brand got %d digest emails, want 0", got)
	}
}

func TestBrandDigest_SendBrandDigestRefusesUnapprovedBrand(t *testing.T) {
	server := newTestServer(t)
	server.config.SendGridAPIKey = "test-key"
	sent := countSendGrid(t)

	_, id := brandRegister(t, server, "direct@brand.com", "password1234", "Direct Co")
	markBrandVerified(t, server, id)
	server.db.Exec("UPDATE brand_users SET last_digest_at = datetime('now', '-8 days') WHERE id = ?", id)

	if err := server.sendBrandDigest(fmt.Sprint(id), "direct@brand.com", "Direct Co"); err != nil {
		t.Fatalf("sendBrandDigest: %v", err)
	}
	if got := atomic.LoadInt32(sent); got != 0 {
		t.Fatalf("sendBrandDigest mailed a brand with no approved deal (%d requests)", got)
	}
}
