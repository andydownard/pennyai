package main

// pts_redeem_test.go — PTS-2: points redemption is paused unless
// REFERRAL_REDEEM_ENABLED is exactly "1". TestMain sets it to "1" so the
// older redeem tests keep exercising the enabled path; the paused path is
// covered only here, so keep these tests.

import (
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
)

const redeemPausedError = "Redeeming points is paused. Your points are safe."

func redeemPoints(t *testing.T, server *Server, userID string) int {
	t.Helper()
	var p int
	if err := server.db.QueryRow("SELECT COALESCE(referral_points, 0) FROM users WHERE id = ?", userID).Scan(&p); err != nil {
		t.Fatalf("reading points: %v", err)
	}
	return p
}

func setRedeemPoints(t *testing.T, server *Server, userID string, points int) {
	t.Helper()
	if _, err := server.db.Exec("UPDATE users SET referral_points = ? WHERE id = ?", points, userID); err != nil {
		t.Fatalf("seeding points: %v", err)
	}
}

func postRedeem(server *Server, cookie *http.Cookie) (int, map[string]interface{}) {
	var cookies []*http.Cookie
	if cookie != nil {
		cookies = []*http.Cookie{cookie}
	}
	rr := doRequest(server.handleReferralRedeem, "POST", "/api/referral/redeem", nil, cookies)
	return rr.Code, parseJSON(rr)
}

// assertPausedBody checks the body is exactly {"error": redeemPausedError}.
func assertPausedBody(t *testing.T, body map[string]interface{}) {
	t.Helper()
	if len(body) != 1 || body["error"] != redeemPausedError {
		t.Errorf("body: got %v, want exactly {\"error\": %q}", body, redeemPausedError)
	}
	if _, ok := body["message"]; ok {
		t.Errorf("paused body must have no message key: %v", body)
	}
}

func TestRedeem_PausedByDefault_BurnsNothing(t *testing.T) {
	for _, start := range []int{referralRedeemThreshold, 0, 250} {
		server := newTestServer(t)
		t.Setenv("REFERRAL_REDEEM_ENABLED", "")
		cookie, userID := loginUser(t, server, "5550700001")
		setRedeemPoints(t, server, userID, start)

		code, body := postRedeem(server, cookie)
		if code != http.StatusServiceUnavailable {
			t.Errorf("start %d: status got %d want 503 (body %v)", start, code, body)
		}
		assertPausedBody(t, body)
		if p := redeemPoints(t, server, userID); p != start {
			t.Errorf("start %d: points got %d, want unchanged", start, p)
		}
		if n := countRows(t, server, "SELECT COUNT(*) FROM redemptions"); n != 0 {
			t.Errorf("start %d: redemptions rows got %d want 0", start, n)
		}
	}
}

func TestRedeem_PausedUnsetOrNotExactlyOne(t *testing.T) {
	for _, val := range []string{"<unset>", "true", "TRUE", "yes", "0"} {
		server := newTestServer(t)
		t.Setenv("REFERRAL_REDEEM_ENABLED", "1") // restored at cleanup
		if val == "<unset>" {
			os.Unsetenv("REFERRAL_REDEEM_ENABLED")
		} else {
			os.Setenv("REFERRAL_REDEEM_ENABLED", val)
		}
		cookie, userID := loginUser(t, server, "5550700002")
		setRedeemPoints(t, server, userID, referralRedeemThreshold)

		code, body := postRedeem(server, cookie)
		if code != http.StatusServiceUnavailable {
			t.Errorf("env %q: status got %d want 503", val, code)
		}
		assertPausedBody(t, body)
		if p := redeemPoints(t, server, userID); p != referralRedeemThreshold {
			t.Errorf("env %q: points got %d want %d", val, p, referralRedeemThreshold)
		}
		if n := countRows(t, server, "SELECT COUNT(*) FROM redemptions"); n != 0 {
			t.Errorf("env %q: redemptions rows got %d want 0", val, n)
		}
	}
}

func TestRedeem_PausedTwice_StillNothing(t *testing.T) {
	server := newTestServer(t)
	t.Setenv("REFERRAL_REDEEM_ENABLED", "")
	cookie, userID := loginUser(t, server, "5550700003")
	setRedeemPoints(t, server, userID, referralRedeemThreshold)

	for i := 0; i < 2; i++ {
		code, body := postRedeem(server, cookie)
		if code != http.StatusServiceUnavailable {
			t.Errorf("call %d: status got %d want 503", i+1, code)
		}
		assertPausedBody(t, body)
	}
	if p := redeemPoints(t, server, userID); p != referralRedeemThreshold {
		t.Errorf("points got %d want %d", p, referralRedeemThreshold)
	}
	if n := countRows(t, server, "SELECT COUNT(*) FROM redemptions"); n != 0 {
		t.Errorf("redemptions rows got %d want 0", n)
	}
}

func TestRedeem_Paused_AuthStillFirst(t *testing.T) {
	server := newTestServer(t)
	t.Setenv("REFERRAL_REDEEM_ENABLED", "")
	cookie, _ := loginUser(t, server, "5550700004")

	if code, _ := postRedeem(server, nil); code != http.StatusUnauthorized {
		t.Errorf("no cookie: got %d want 401", code)
	}
	rr := doRequest(server.handleReferralRedeem, "GET", "/api/referral/redeem", nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET: got %d want 405", rr.Code)
	}
}

func TestRedeem_Enabled_NoVenmoNoNumber(t *testing.T) {
	server := newTestServer(t)
	t.Setenv("REFERRAL_REDEEM_ENABLED", "1")
	cookie, userID := loginUser(t, server, "5550700005")
	setRedeemPoints(t, server, userID, referralRedeemThreshold)

	code, body := postRedeem(server, cookie)
	if code != http.StatusOK {
		t.Fatalf("status got %d want 200 (body %v)", code, body)
	}
	msg, _ := body["message"].(string)
	if msg != "100 points redeemed." {
		t.Errorf("message got %q want %q", msg, "100 points redeemed.")
	}
	lower := strings.ToLower(msg)
	for _, bad := range []string{"venmo", "number", "$", "paid", "sent", "cash"} {
		if strings.Contains(lower, bad) {
			t.Errorf("message %q must not contain %q", msg, bad)
		}
	}
	if p := redeemPoints(t, server, userID); p != 0 {
		t.Errorf("points got %d want 0", p)
	}
	if n := countRows(t, server,
		"SELECT COUNT(*) FROM redemptions WHERE user_id = ? AND points = ? AND amount_cents = ? AND status = 'pending'",
		userID, referralRedeemThreshold, referralRedeemCents); n != 1 {
		t.Errorf("matching redemptions rows got %d want 1", n)
	}
}

// Fix step 3: a failed ledger INSERT must fail the request and keep the points.
func TestRedeem_Enabled_LedgerInsertFails_PointsRestored(t *testing.T) {
	server := newTestServer(t)
	t.Setenv("REFERRAL_REDEEM_ENABLED", "1")
	cookie, userID := loginUser(t, server, "5550700006")
	setRedeemPoints(t, server, userID, referralRedeemThreshold)
	// Per-test database clone: no row can satisfy this constraint.
	if _, err := server.db.Exec("ALTER TABLE redemptions ADD CONSTRAINT test_force_fail CHECK (points < 0)"); err != nil {
		t.Fatalf("adding constraint: %v", err)
	}

	code, body := postRedeem(server, cookie)
	if code != http.StatusInternalServerError {
		t.Errorf("status got %d want 500 (body %v)", code, body)
	}
	if body["error"] != "We couldn't process your redemption. Please try again." {
		t.Errorf("error got %v", body["error"])
	}
	if p := redeemPoints(t, server, userID); p != referralRedeemThreshold {
		t.Errorf("points got %d want %d", p, referralRedeemThreshold)
	}
	if n := countRows(t, server, "SELECT COUNT(*) FROM redemptions"); n != 0 {
		t.Errorf("redemptions rows got %d want 0", n)
	}
}

func TestRedeem_Enabled_DoubleRedeemOneRow(t *testing.T) {
	server := newTestServer(t)
	t.Setenv("REFERRAL_REDEEM_ENABLED", "1")
	cookie, userID := loginUser(t, server, "5550700007")
	setRedeemPoints(t, server, userID, referralRedeemThreshold)

	var mu sync.Mutex
	codes := map[int]int{}
	hammer(t, 6, func(int) {
		code, _ := postRedeem(server, cookie)
		mu.Lock()
		codes[code]++
		mu.Unlock()
	})
	if codes[http.StatusOK] != 1 || codes[http.StatusBadRequest] != 5 {
		t.Errorf("codes got %v want one 200 and five 400", codes)
	}
	if p := redeemPoints(t, server, userID); p != 0 {
		t.Errorf("points got %d want 0", p)
	}
	if n := countRows(t, server, "SELECT COUNT(*) FROM redemptions WHERE user_id = ?", userID); n != 1 {
		t.Errorf("redemptions rows got %d want 1", n)
	}

	// Deterministic partner: a sequential second redeem is refused.
	if code, _ := postRedeem(server, cookie); code != http.StatusBadRequest {
		t.Errorf("sequential second redeem got %d want 400", code)
	}
	if n := countRows(t, server, "SELECT COUNT(*) FROM redemptions WHERE user_id = ?", userID); n != 1 {
		t.Errorf("redemptions rows after second got %d want 1", n)
	}
}

func TestRedeem_Enabled_CrossUser(t *testing.T) {
	server := newTestServer(t)
	t.Setenv("REFERRAL_REDEEM_ENABLED", "1")
	_, aID := loginUser(t, server, "5550700008")
	bCookie, bID := loginUser(t, server, "5550700009")
	setRedeemPoints(t, server, aID, referralRedeemThreshold)
	setRedeemPoints(t, server, bID, 0)

	if code, _ := postRedeem(server, bCookie); code != http.StatusBadRequest {
		t.Errorf("B redeem got %d want 400", code)
	}
	if p := redeemPoints(t, server, aID); p != referralRedeemThreshold {
		t.Errorf("A points got %d want %d", p, referralRedeemThreshold)
	}
	if n := countRows(t, server, "SELECT COUNT(*) FROM redemptions"); n != 0 {
		t.Errorf("redemptions rows got %d want 0", n)
	}
}

func TestReferralRedeemEnabled_OnlyExactOne(t *testing.T) {
	t.Setenv("REFERRAL_REDEEM_ENABLED", "1") // restored at cleanup
	os.Unsetenv("REFERRAL_REDEEM_ENABLED")
	if referralRedeemEnabled() {
		t.Error("unset: got enabled")
	}
	for _, val := range []string{"", "0", "true", "TRUE", " 1", "1 "} {
		os.Setenv("REFERRAL_REDEEM_ENABLED", val)
		if referralRedeemEnabled() {
			t.Errorf("%q: got enabled", val)
		}
	}
	os.Setenv("REFERRAL_REDEEM_ENABLED", "1")
	if !referralRedeemEnabled() {
		t.Error(`"1": got disabled`)
	}
}
