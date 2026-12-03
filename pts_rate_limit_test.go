package main

import (
	"net/http"
	"testing"
)

// PTS-5: join, leave-household, referral claim and redeem each allow
// socialActionsPerUserPerHour calls per user per hour; the next is 429 and
// writes nothing.

func TestLeave_RateLimited(t *testing.T) {
	server := newTestServer(t)
	cookie, _ := loginUser(t, server, "5552300001")

	for i := 0; i < socialActionsPerUserPerHour; i++ {
		rr := doRequest(server.handleLeaveHousehold, "POST", "/api/settings/leave-household", nil, []*http.Cookie{cookie})
		if rr.Code != http.StatusOK {
			t.Fatalf("leave %d: got %d, want 200: %s", i, rr.Code, rr.Body.String())
		}
	}
	before := countRows(t, server, "SELECT COUNT(*) FROM households")
	rr := doRequest(server.handleLeaveHousehold, "POST", "/api/settings/leave-household", nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("leave past the limit: got %d, want 429: %s", rr.Code, rr.Body.String())
	}
	if msg, _ := parseJSON(rr)["error"].(string); msg == "" {
		t.Errorf("429 body has no error: %s", rr.Body.String())
	}
	if after := countRows(t, server, "SELECT COUNT(*) FROM households"); after != before {
		t.Errorf("households grew on the refused call: %d -> %d", before, after)
	}
}

func TestJoin_RateLimited(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552300002")
	var hid int
	server.db.QueryRow("SELECT household_id FROM users WHERE id = ?", userID).Scan(&hid)

	for i := 0; i < socialActionsPerUserPerHour; i++ {
		rr := doRequest(server.handleJoin, "POST", "/api/join", map[string]string{"code": "wrong-code"}, []*http.Cookie{cookie})
		if rr.Code != http.StatusNotFound {
			t.Fatalf("join %d: got %d, want 404: %s", i, rr.Code, rr.Body.String())
		}
	}
	rr := doRequest(server.handleJoin, "POST", "/api/join", map[string]string{"code": "wrong-code"}, []*http.Cookie{cookie})
	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("join past the limit: got %d, want 429: %s", rr.Code, rr.Body.String())
	}
	var after int
	server.db.QueryRow("SELECT household_id FROM users WHERE id = ?", userID).Scan(&after)
	if after != hid {
		t.Errorf("household changed on refused joins: %d -> %d", hid, after)
	}
}

// A limited joiner cannot use even a valid code: the limit runs before the
// invite lookup, so the invite stays unused.
func TestJoin_RateLimitedValidCodeNotConsumed(t *testing.T) {
	server := newTestServer(t)
	inviter, _ := loginUser(t, server, "5552300012")
	joiner, _ := loginUser(t, server, "5552300013")
	code := parseJSON(doRequest(server.handleInvite, "POST", "/api/settings/invite", nil, []*http.Cookie{inviter}))["code"].(string)

	for i := 0; i < socialActionsPerUserPerHour; i++ {
		doRequest(server.handleJoin, "POST", "/api/join", map[string]string{"code": "wrong-code"}, []*http.Cookie{joiner})
	}
	rr := doRequest(server.handleJoin, "POST", "/api/join", map[string]string{"code": code}, []*http.Cookie{joiner})
	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("limited join with a valid code: got %d, want 429", rr.Code)
	}
	if n := countRows(t, server, "SELECT COUNT(*) FROM invites WHERE code = ? AND used_by IS NOT NULL", code); n != 0 {
		t.Errorf("refused join consumed the invite")
	}
}

func TestClaim_RateLimited(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552300003")

	for i := 0; i < socialActionsPerUserPerHour; i++ {
		rr := doRequest(server.handleReferralClaim, "POST", "/api/referral/claim", map[string]string{"code": "NOPE"}, []*http.Cookie{cookie})
		if rr.Code != http.StatusNotFound {
			t.Fatalf("claim %d: got %d, want 404: %s", i, rr.Code, rr.Body.String())
		}
	}
	rr := doRequest(server.handleReferralClaim, "POST", "/api/referral/claim", map[string]string{"code": "NOPE"}, []*http.Cookie{cookie})
	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("claim past the limit: got %d, want 429: %s", rr.Code, rr.Body.String())
	}
	if n := countRows(t, server, "SELECT COUNT(*) FROM referrals WHERE referred_id = ?", userID); n != 0 {
		t.Errorf("referrals: got %d, want 0", n)
	}
}

func TestRedeem_RateLimited(t *testing.T) {
	t.Setenv("REFERRAL_REDEEM_ENABLED", "1")
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552300004")
	server.db.Exec("UPDATE users SET referral_points = 0 WHERE id = ?", userID)

	for i := 0; i < socialActionsPerUserPerHour; i++ {
		rr := doRequest(server.handleReferralRedeem, "POST", "/api/referral/redeem", nil, []*http.Cookie{cookie})
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("redeem %d: got %d, want 400: %s", i, rr.Code, rr.Body.String())
		}
	}
	rr := doRequest(server.handleReferralRedeem, "POST", "/api/referral/redeem", nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("redeem past the limit: got %d, want 429: %s", rr.Code, rr.Body.String())
	}
	if n := countRows(t, server, "SELECT COUNT(*) FROM redemptions WHERE user_id = ?", userID); n != 0 {
		t.Errorf("redemptions: got %d, want 0", n)
	}
}

// A limited user with points cannot redeem past the limit: the 429 comes
// before the deduction.
func TestRedeem_RateLimitedKeepsPoints(t *testing.T) {
	t.Setenv("REFERRAL_REDEEM_ENABLED", "1")
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552300014")
	server.db.Exec("UPDATE users SET referral_points = 0 WHERE id = ?", userID)
	for i := 0; i < socialActionsPerUserPerHour; i++ {
		doRequest(server.handleReferralRedeem, "POST", "/api/referral/redeem", nil, []*http.Cookie{cookie})
	}
	server.db.Exec("UPDATE users SET referral_points = ? WHERE id = ?", referralRedeemThreshold, userID)
	rr := doRequest(server.handleReferralRedeem, "POST", "/api/referral/redeem", nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("limited redeem: got %d, want 429", rr.Code)
	}
	if n := countRows(t, server, "SELECT COALESCE(referral_points, 0) FROM users WHERE id = ?", userID); n != referralRedeemThreshold {
		t.Errorf("points: got %d, want %d", n, referralRedeemThreshold)
	}
}

// The paused check runs before the limiter: while redeeming is paused, calls
// answer 503 and do not use up the allowance.
func TestRedeem_PausedDoesNotConsumeLimit(t *testing.T) {
	t.Setenv("REFERRAL_REDEEM_ENABLED", "")
	server := newTestServer(t)
	cookie, _ := loginUser(t, server, "5552300015")
	for i := 0; i < socialActionsPerUserPerHour+1; i++ {
		rr := doRequest(server.handleReferralRedeem, "POST", "/api/referral/redeem", nil, []*http.Cookie{cookie})
		if rr.Code != http.StatusServiceUnavailable {
			t.Fatalf("paused redeem %d: got %d, want 503", i, rr.Code)
		}
	}
}

func TestSocialLimits_PerUserAndPerAction(t *testing.T) {
	server := newTestServer(t)
	cookieA, _ := loginUser(t, server, "5552300005")
	cookieB, _ := loginUser(t, server, "5552300006")

	for i := 0; i < socialActionsPerUserPerHour; i++ {
		doRequest(server.handleLeaveHousehold, "POST", "/api/settings/leave-household", nil, []*http.Cookie{cookieA})
	}
	if rr := doRequest(server.handleLeaveHousehold, "POST", "/api/settings/leave-household", nil, []*http.Cookie{cookieA}); rr.Code != http.StatusTooManyRequests {
		t.Fatalf("A's leave past the limit: got %d, want 429", rr.Code)
	}

	// Another user is not limited.
	if rr := doRequest(server.handleLeaveHousehold, "POST", "/api/settings/leave-household", nil, []*http.Cookie{cookieB}); rr.Code != http.StatusOK {
		t.Errorf("B's leave: got %d, want 200", rr.Code)
	}
	// Another action of A's is not limited.
	if rr := doRequest(server.handleJoin, "POST", "/api/join", map[string]string{"code": "wrong-code"}, []*http.Cookie{cookieA}); rr.Code != http.StatusNotFound {
		t.Errorf("A's join: got %d, want 404", rr.Code)
	}
	if rr := doRequest(server.handleReferralClaim, "POST", "/api/referral/claim", map[string]string{"code": "NOPE"}, []*http.Cookie{cookieA}); rr.Code != http.StatusNotFound {
		t.Errorf("A's claim: got %d, want 404", rr.Code)
	}
	// A can still mint an invite.
	if rr := doRequest(server.handleInvite, "POST", "/api/settings/invite", nil, []*http.Cookie{cookieA}); rr.Code != http.StatusOK {
		t.Errorf("A's invite: got %d, want 200: %s", rr.Code, rr.Body.String())
	}
}

// Without a session each endpoint answers 401 and uses no allowance.
func TestSocialLimits_NoSessionIs401(t *testing.T) {
	t.Setenv("REFERRAL_REDEEM_ENABLED", "1")
	server := newTestServer(t)
	cases := []struct {
		name    string
		handler http.HandlerFunc
		path    string
		body    interface{}
	}{
		{"leave", server.handleLeaveHousehold, "/api/settings/leave-household", nil},
		{"join", server.handleJoin, "/api/join", map[string]string{"code": "x"}},
		{"claim", server.handleReferralClaim, "/api/referral/claim", map[string]string{"code": "x"}},
		{"redeem", server.handleReferralRedeem, "/api/referral/redeem", nil},
	}
	for _, c := range cases {
		for i := 0; i < socialActionsPerUserPerHour+1; i++ {
			rr := doRequest(c.handler, "POST", c.path, c.body, nil)
			if rr.Code != http.StatusUnauthorized {
				t.Fatalf("%s without session (%d): got %d, want 401", c.name, i, rr.Code)
			}
		}
	}
}
