package main

// pts_referral_claim_test.go — PTS-3: a referral code credits its referrer
// only once per referred user, never reciprocally, and only when the claimer's
// account is new (referralClaimWindow).

import (
	"fmt"
	"net/http"
	"sync"
	"testing"
)

func claimRefCode(t *testing.T, server *Server, cookie *http.Cookie) string {
	t.Helper()
	rr := doRequest(server.handleReferral, "GET", "/api/referral", nil, []*http.Cookie{cookie})
	code, _ := parseJSON(rr)["code"].(string)
	if code == "" {
		t.Fatalf("no referral code (status %d)", rr.Code)
	}
	return code
}

func postClaim(server *Server, cookie *http.Cookie, code string) int {
	var cookies []*http.Cookie
	if cookie != nil {
		cookies = []*http.Cookie{cookie}
	}
	rr := doRequest(server.handleReferralClaim, "POST", "/api/referral/claim", map[string]string{"code": code}, cookies)
	return rr.Code
}

func claimPoints(t *testing.T, server *Server, userID string) int {
	t.Helper()
	var p int
	if err := server.db.QueryRow("SELECT COALESCE(referral_points, 0) FROM users WHERE id = ?", userID).Scan(&p); err != nil {
		t.Fatalf("reading points: %v", err)
	}
	return p
}

func TestClaim_SecondReferrerNotCredited(t *testing.T) {
	server := newTestServer(t)
	aCookie, aID := loginUser(t, server, "5550710001")
	bCookie, bID := loginUser(t, server, "5550710002")
	cCookie, cID := loginUser(t, server, "5550710003")

	if code := postClaim(server, cCookie, claimRefCode(t, server, aCookie)); code != http.StatusOK {
		t.Fatalf("claim A: got %d want 200", code)
	}
	if code := postClaim(server, cCookie, claimRefCode(t, server, bCookie)); code != http.StatusOK {
		t.Fatalf("claim B: got %d want 200", code)
	}
	if p := claimPoints(t, server, aID); p != referralPointsPerInvite {
		t.Errorf("A points got %d want %d", p, referralPointsPerInvite)
	}
	if p := claimPoints(t, server, bID); p != 0 {
		t.Errorf("B points got %d want 0", p)
	}
	if n := countRows(t, server, "SELECT COUNT(*) FROM referrals WHERE referred_id = ?", cID); n != 1 {
		t.Errorf("referrals rows for C got %d want 1", n)
	}
}

func TestClaim_ReciprocalNotCredited(t *testing.T) {
	server := newTestServer(t)
	aCookie, aID := loginUser(t, server, "5550710011")
	bCookie, bID := loginUser(t, server, "5550710012")

	if code := postClaim(server, bCookie, claimRefCode(t, server, aCookie)); code != http.StatusOK {
		t.Fatalf("B claims A: got %d want 200", code)
	}
	if p := claimPoints(t, server, aID); p != referralPointsPerInvite {
		t.Fatalf("A points got %d want %d", p, referralPointsPerInvite)
	}
	if code := postClaim(server, aCookie, claimRefCode(t, server, bCookie)); code != http.StatusOK {
		t.Fatalf("A claims B: got %d want 200", code)
	}
	if p := claimPoints(t, server, bID); p != 0 {
		t.Errorf("B points got %d want 0", p)
	}
	if n := countRows(t, server, "SELECT COUNT(*) FROM referrals WHERE referrer_id = ? AND referred_id = ?", bID, aID); n != 0 {
		t.Errorf("(B,A) referrals rows got %d want 0", n)
	}
}

func TestClaim_OldAccountNotCredited(t *testing.T) {
	server := newTestServer(t)
	aCookie, aID := loginUser(t, server, "5550710021")
	cCookie, cID := loginUser(t, server, "5550710022")
	if _, err := server.db.Exec("UPDATE users SET created_at = NOW() - INTERVAL '30 days' WHERE id = ?", cID); err != nil {
		t.Fatalf("ageing account: %v", err)
	}
	var srcBefore string
	server.db.QueryRow("SELECT COALESCE(referral_source, '') FROM users WHERE id = ?", cID).Scan(&srcBefore)

	if code := postClaim(server, cCookie, claimRefCode(t, server, aCookie)); code != http.StatusOK {
		t.Fatalf("claim: got %d want 200", code)
	}
	if p := claimPoints(t, server, aID); p != 0 {
		t.Errorf("A points got %d want 0", p)
	}
	if n := countRows(t, server, "SELECT COUNT(*) FROM referrals"); n != 0 {
		t.Errorf("referrals rows got %d want 0", n)
	}
	var srcAfter string
	server.db.QueryRow("SELECT COALESCE(referral_source, '') FROM users WHERE id = ?", cID).Scan(&srcAfter)
	if srcAfter != srcBefore {
		t.Errorf("referral_source changed: %q -> %q", srcBefore, srcAfter)
	}
	if n := countRows(t, server, "SELECT COUNT(*) FROM users WHERE id = ? AND COALESCE(referred_by, '') <> ''", cID); n != 0 {
		t.Errorf("old account got a referred_by")
	}
}

func TestClaim_NewAccountCredited(t *testing.T) {
	server := newTestServer(t)
	aCookie, aID := loginUser(t, server, "5550710031")
	cCookie, cID := loginUser(t, server, "5550710032")

	if code := postClaim(server, cCookie, claimRefCode(t, server, aCookie)); code != http.StatusOK {
		t.Fatalf("claim: got %d want 200", code)
	}
	if p := claimPoints(t, server, aID); p != referralPointsPerInvite {
		t.Errorf("A points got %d want %d", p, referralPointsPerInvite)
	}
	if n := countRows(t, server, "SELECT COUNT(*) FROM referrals WHERE referrer_id = ? AND referred_id = ?", aID, cID); n != 1 {
		t.Errorf("referrals rows got %d want 1", n)
	}
	var referredBy, source string
	server.db.QueryRow("SELECT COALESCE(referred_by, ''), COALESCE(referral_source, '') FROM users WHERE id = ?", cID).Scan(&referredBy, &source)
	if referredBy != aID {
		t.Errorf("referred_by got %q want %q", referredBy, aID)
	}
	if source != "referral" {
		t.Errorf("referral_source got %q want referral", source)
	}
}

func TestClaim_ConcurrentDifferentCodesCreditOne(t *testing.T) {
	server := newTestServer(t)
	aCookie, aID := loginUser(t, server, "5550710041")
	bCookie, bID := loginUser(t, server, "5550710042")
	cCookie, cID := loginUser(t, server, "5550710043")
	codes := []string{claimRefCode(t, server, aCookie), claimRefCode(t, server, bCookie)}

	var mu sync.Mutex
	statuses := map[int]int{}
	hammer(t, 8, func(i int) {
		code := postClaim(server, cCookie, codes[i%2])
		mu.Lock()
		statuses[code]++
		mu.Unlock()
	})
	if statuses[http.StatusOK] != 8 {
		t.Errorf("statuses got %v want eight 200", statuses)
	}
	if total := claimPoints(t, server, aID) + claimPoints(t, server, bID); total != referralPointsPerInvite {
		t.Errorf("A+B points got %d want %d", total, referralPointsPerInvite)
	}
	if n := countRows(t, server, "SELECT COUNT(*) FROM referrals WHERE referred_id = ?", cID); n != 1 {
		t.Errorf("referrals rows for C got %d want 1", n)
	}
}

// Deterministic partner of the hammer test: C is already bound to A.
func TestClaim_AlreadyReferredSecondCodeNotCredited(t *testing.T) {
	server := newTestServer(t)
	_, aID := loginUser(t, server, "5550710051")
	bCookie, bID := loginUser(t, server, "5550710052")
	cCookie, cID := loginUser(t, server, "5550710053")
	if _, err := server.db.Exec("UPDATE users SET referred_by = ? WHERE id = ?", aID, cID); err != nil {
		t.Fatalf("pre-binding: %v", err)
	}

	if code := postClaim(server, cCookie, claimRefCode(t, server, bCookie)); code != http.StatusOK {
		t.Fatalf("claim B: got %d want 200", code)
	}
	if p := claimPoints(t, server, bID); p != 0 {
		t.Errorf("B points got %d want 0", p)
	}
	if n := countRows(t, server, "SELECT COUNT(*) FROM referrals WHERE referred_id = ?", cID); n != 0 {
		t.Errorf("referrals rows for C got %d want 0", n)
	}
}

func TestClaim_Unauthenticated(t *testing.T) {
	server := newTestServer(t)
	aCookie, aID := loginUser(t, server, "5550710061")
	code := claimRefCode(t, server, aCookie)

	if status := postClaim(server, nil, code); status != http.StatusUnauthorized {
		t.Errorf("no cookie: got %d want 401", status)
	}
	if n := countRows(t, server, "SELECT COUNT(*) FROM referrals"); n != 0 {
		t.Errorf("referrals rows got %d want 0", n)
	}
	if p := claimPoints(t, server, aID); p != 0 {
		t.Errorf("A points got %d want 0", p)
	}
}

// A claims B's code while B claims A's code, at the same moment. Without a
// lock both binds read the other row from an old snapshot (both credited) or
// lock the two users rows in opposite order (deadlock, 500). Exactly one of
// the pair is credited and both answer the idempotent 200.
func TestClaim_ConcurrentReciprocalCreditsOne(t *testing.T) {
	server := newTestServer(t)
	for round := 0; round < 25; round++ {
		aCookie, aID := loginUser(t, server, fmt.Sprintf("55507150%02d", round*2))
		bCookie, bID := loginUser(t, server, fmt.Sprintf("55507150%02d", round*2+1))
		aCode, bCode := claimRefCode(t, server, aCookie), claimRefCode(t, server, bCookie)

		var mu sync.Mutex
		statuses := map[int]int{}
		hammer(t, 2, func(i int) {
			var code int
			if i == 0 {
				code = postClaim(server, aCookie, bCode)
			} else {
				code = postClaim(server, bCookie, aCode)
			}
			mu.Lock()
			statuses[code]++
			mu.Unlock()
		})
		if statuses[http.StatusOK] != 2 {
			t.Errorf("round %d: statuses got %v want two 200", round, statuses)
		}
		if total := claimPoints(t, server, aID) + claimPoints(t, server, bID); total != referralPointsPerInvite {
			t.Errorf("round %d: A+B points got %d want %d", round, total, referralPointsPerInvite)
		}
		if n := countRows(t, server, "SELECT COUNT(*) FROM referrals WHERE (referrer_id = ? AND referred_id = ?) OR (referrer_id = ? AND referred_id = ?)", aID, bID, bID, aID); n != 1 {
			t.Errorf("round %d: referrals rows between the pair got %d want 1", round, n)
		}
	}
}
