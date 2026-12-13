package main

// pts_join_points_test.go — household-join points (PTS-1). A household join
// credits the inviter at most once per joiner for life, inside the join
// transaction, through claimReferralCreditTx: leave/rejoin loops, a second
// inviter and a joiner already referred by code earn nothing more.

import (
	"net/http"
	"testing"
)

// mintInvite has the user behind cookie mint a household invite and returns its code.
func mintInvite(t *testing.T, server *Server, cookie *http.Cookie) string {
	t.Helper()
	rr := doRequest(server.handleInvite, "POST", "/api/settings/invite", map[string]interface{}{}, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK {
		t.Fatalf("invite: got %d; body=%s", rr.Code, rr.Body.String())
	}
	code, _ := parseJSON(rr)["code"].(string)
	if code == "" {
		t.Fatalf("invite: no code in %s", rr.Body.String())
	}
	return code
}

// joinWith has the user behind cookie join with code and requires a 200.
func joinWith(t *testing.T, server *Server, cookie *http.Cookie, code string) {
	t.Helper()
	rr := doRequest(server.handleJoin, "POST", "/api/join", map[string]interface{}{"code": code}, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK {
		t.Fatalf("join: got %d; body=%s", rr.Code, rr.Body.String())
	}
}

func leaveHousehold(t *testing.T, server *Server, cookie *http.Cookie) {
	t.Helper()
	rr := doRequest(server.handleLeaveHousehold, "POST", "/api/settings/leave-household", nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK {
		t.Fatalf("leave: got %d; body=%s", rr.Code, rr.Body.String())
	}
}

func referralPoints(t *testing.T, server *Server, userID string) int {
	t.Helper()
	var p int
	if err := server.db.QueryRow("SELECT COALESCE(referral_points, 0) FROM users WHERE id = ?", userID).Scan(&p); err != nil {
		t.Fatalf("reading points: %v", err)
	}
	return p
}

func TestJoinPoints_FirstJoinCreditsAndRecords(t *testing.T) {
	server := newTestServer(t)
	cookieA, a := loginUser(t, server, "5551110001")
	cookieB, b := loginUser(t, server, "5551110002")

	joinWith(t, server, cookieB, mintInvite(t, server, cookieA))

	if got := referralPoints(t, server, a); got != referralPointsPerInvite {
		t.Errorf("inviter points: got %d want %d", got, referralPointsPerInvite)
	}
	if n := countRows(t, server, "SELECT COUNT(*) FROM referrals WHERE referrer_id = ? AND referred_id = ?", a, b); n != 1 {
		t.Errorf("referrals rows (A,B): got %d want 1", n)
	}
	var referredBy, source string
	if err := server.db.QueryRow("SELECT referred_by, referral_source FROM users WHERE id = ?", b).Scan(&referredBy, &source); err != nil {
		t.Fatalf("reading joiner: %v", err)
	}
	if referredBy != a {
		t.Errorf("joiner referred_by: got %q want %q", referredBy, a)
	}
	if source != "invite" {
		t.Errorf("joiner referral_source: got %q want invite", source)
	}
}

func TestJoinPoints_LeaveRejoinCreditsOnce(t *testing.T) {
	server := newTestServer(t)
	cookieA, a := loginUser(t, server, "5551110001")
	cookieB, b := loginUser(t, server, "5551110002")

	joinWith(t, server, cookieB, mintInvite(t, server, cookieA))
	leaveHousehold(t, server, cookieB)
	joinWith(t, server, cookieB, mintInvite(t, server, cookieA))

	if got := referralPoints(t, server, a); got != referralPointsPerInvite {
		t.Errorf("inviter points after leave/rejoin: got %d want %d", got, referralPointsPerInvite)
	}
	if n := countRows(t, server, "SELECT COUNT(*) FROM referrals WHERE referrer_id = ? AND referred_id = ?", a, b); n != 1 {
		t.Errorf("referrals rows (A,B): got %d want 1", n)
	}
	// The second join itself still succeeded.
	if hid, aHID := getUserHouseholdID(server.db, b), getUserHouseholdID(server.db, a); hid != aHID {
		t.Errorf("joiner household: got %d want inviter's %d", hid, aHID)
	}
}

func TestJoinPoints_SecondInviterNotCredited(t *testing.T) {
	server := newTestServer(t)
	cookieA, a := loginUser(t, server, "5551110001")
	cookieB, b := loginUser(t, server, "5551110002")
	cookieC, c := loginUser(t, server, "5551110003")

	joinWith(t, server, cookieB, mintInvite(t, server, cookieA))
	leaveHousehold(t, server, cookieB)
	joinWith(t, server, cookieB, mintInvite(t, server, cookieC))

	if got := referralPoints(t, server, c); got != 0 {
		t.Errorf("second inviter points: got %d want 0", got)
	}
	if got := referralPoints(t, server, a); got != referralPointsPerInvite {
		t.Errorf("first inviter points: got %d want %d", got, referralPointsPerInvite)
	}
	if hid, cHID := getUserHouseholdID(server.db, b), getUserHouseholdID(server.db, c); hid != cHID {
		t.Errorf("joiner household: got %d want second inviter's %d", hid, cHID)
	}
	if n := countRows(t, server, "SELECT COUNT(*) FROM referrals WHERE referred_id = ?", b); n != 1 {
		t.Errorf("referrals rows for joiner: got %d want 1", n)
	}
}

func TestJoinPoints_ReferredUserJoinDoesNotDoubleCredit(t *testing.T) {
	server := newTestServer(t)
	cookieA, a := loginUser(t, server, "5551110001")
	cookieB, b := loginUser(t, server, "5551110002")

	rr := doRequest(server.handleReferral, "GET", "/api/referral", nil, []*http.Cookie{cookieA})
	code, _ := parseJSON(rr)["code"].(string)
	rr = doRequest(server.handleReferralClaim, "POST", "/api/referral/claim", map[string]string{"code": code}, []*http.Cookie{cookieB})
	if rr.Code != http.StatusOK {
		t.Fatalf("claim: got %d; body=%s", rr.Code, rr.Body.String())
	}

	joinWith(t, server, cookieB, mintInvite(t, server, cookieA))

	if got := referralPoints(t, server, a); got != referralPointsPerInvite {
		t.Errorf("inviter points after code claim then join: got %d want %d", got, referralPointsPerInvite)
	}
	if n := countRows(t, server, "SELECT COUNT(*) FROM referrals WHERE referrer_id = ? AND referred_id = ?", a, b); n != 1 {
		t.Errorf("referrals rows (A,B): got %d want 1", n)
	}
}

func TestJoinPoints_PreSeededReferralRowCreditsNothing(t *testing.T) {
	server := newTestServer(t)
	cookieA, a := loginUser(t, server, "5551110001")
	cookieB, b := loginUser(t, server, "5551110002")

	if _, err := server.db.Exec("INSERT INTO referrals (referrer_id, referred_id) VALUES (?, ?)", a, b); err != nil {
		t.Fatalf("seeding referral: %v", err)
	}
	server.db.Exec("UPDATE users SET referral_points = ? WHERE id = ?", referralPointsPerInvite, a)

	joinWith(t, server, cookieB, mintInvite(t, server, cookieA))

	if got := referralPoints(t, server, a); got != referralPointsPerInvite {
		t.Errorf("inviter points: got %d want %d", got, referralPointsPerInvite)
	}
	if n := countRows(t, server, "SELECT COUNT(*) FROM referrals WHERE referrer_id = ? AND referred_id = ?", a, b); n != 1 {
		t.Errorf("referrals rows (A,B): got %d want 1", n)
	}
}

// TestJoinPoints_JoinerNeverCreditsSomeoneTheyReferred: B referred A, so A's
// invite to B earns A nothing (no mutual credit loop).
func TestJoinPoints_JoinerNeverCreditsSomeoneTheyReferred(t *testing.T) {
	server := newTestServer(t)
	cookieA, a := loginUser(t, server, "5551110001")
	cookieB, b := loginUser(t, server, "5551110002")

	joinWith(t, server, cookieA, mintInvite(t, server, cookieB))
	leaveHousehold(t, server, cookieA)
	joinWith(t, server, cookieB, mintInvite(t, server, cookieA))

	if got := referralPoints(t, server, a); got != 0 {
		t.Errorf("A points: got %d want 0", got)
	}
	if got := referralPoints(t, server, b); got != referralPointsPerInvite {
		t.Errorf("B points: got %d want %d", got, referralPointsPerInvite)
	}
}

func TestJoinPoints_NoSessionIs401AndCreditsNothing(t *testing.T) {
	server := newTestServer(t)
	cookieA, a := loginUser(t, server, "5551110001")
	code := mintInvite(t, server, cookieA)

	rr := doRequest(server.handleJoin, "POST", "/api/join", map[string]interface{}{"code": code}, nil)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("join without session: got %d want 401", rr.Code)
	}
	if got := referralPoints(t, server, a); got != 0 {
		t.Errorf("inviter points: got %d want 0", got)
	}
	if n := countRows(t, server, "SELECT COUNT(*) FROM referrals"); n != 0 {
		t.Errorf("referrals rows: got %d want 0", n)
	}
}

// TestJoinPoints_UsedInviteCreditsNothingForAnotherUser: a cross-user replay of
// an invite already used is refused and pays nobody again.
func TestJoinPoints_UsedInviteCreditsNothingForAnotherUser(t *testing.T) {
	server := newTestServer(t)
	cookieA, a := loginUser(t, server, "5551110001")
	cookieB, _ := loginUser(t, server, "5551110002")
	cookieC, c := loginUser(t, server, "5551110003")

	code := mintInvite(t, server, cookieA)
	joinWith(t, server, cookieB, code)
	rr := doRequest(server.handleJoin, "POST", "/api/join", map[string]interface{}{"code": code}, []*http.Cookie{cookieC})
	if rr.Code != http.StatusGone {
		t.Fatalf("reused invite: got %d want 410", rr.Code)
	}
	if got := referralPoints(t, server, a); got != referralPointsPerInvite {
		t.Errorf("inviter points: got %d want %d", got, referralPointsPerInvite)
	}
	if n := countRows(t, server, "SELECT COUNT(*) FROM referrals WHERE referred_id = ?", c); n != 0 {
		t.Errorf("referrals rows for replayer: got %d want 0", n)
	}
}

// TestJoinPoints_ConcurrentJoinsCreditOnce: two invites from A, B joins with
// both at once. Exactly one credit. Deterministic partner:
// TestJoinPoints_PreSeededReferralRowCreditsNothing.
func TestJoinPoints_ConcurrentJoinsCreditOnce(t *testing.T) {
	server := newTestServer(t)
	cookieA, a := loginUser(t, server, "5551110001")
	cookieB, b := loginUser(t, server, "5551110002")
	codes := []string{mintInvite(t, server, cookieA), mintInvite(t, server, cookieA)}

	done := make(chan int, len(codes))
	for _, code := range codes {
		go func(code string) {
			rr := doRequest(server.handleJoin, "POST", "/api/join", map[string]interface{}{"code": code}, []*http.Cookie{cookieB})
			done <- rr.Code
		}(code)
	}
	for range codes {
		<-done
	}

	if got := referralPoints(t, server, a); got != referralPointsPerInvite {
		t.Errorf("inviter points after concurrent joins: got %d want %d", got, referralPointsPerInvite)
	}
	if n := countRows(t, server, "SELECT COUNT(*) FROM referrals WHERE referred_id = ?", b); n != 1 {
		t.Errorf("referrals rows: got %d want 1", n)
	}
}

func TestSchema_BackfillReferredBy(t *testing.T) {
	server := newTestServer(t)
	_, a := loginUser(t, server, "5551110001")
	_, b := loginUser(t, server, "5551110002")
	_, c := loginUser(t, server, "5551110003")
	_, d := loginUser(t, server, "5551110004")

	if _, err := server.db.Exec("INSERT INTO referrals (referrer_id, referred_id) VALUES (?, ?)", a, b); err != nil {
		t.Fatalf("seeding referral: %v", err)
	}
	if _, err := server.db.Exec("UPDATE household_members SET invited_by = ? WHERE user_id = ?", c, d); err != nil {
		t.Fatalf("seeding invited_by: %v", err)
	}
	if n := countRows(t, server, "SELECT COUNT(*) FROM household_members WHERE user_id = ? AND invited_by = ?", d, c); n != 1 {
		t.Fatalf("household_members row for D: got %d want 1", n)
	}
	if _, err := server.db.Exec("UPDATE users SET referred_by = '' WHERE id IN (?, ?)", b, d); err != nil {
		t.Fatalf("clearing referred_by: %v", err)
	}

	readBy := func(id string) string {
		var v string
		if err := server.db.QueryRow("SELECT referred_by FROM users WHERE id = ?", id).Scan(&v); err != nil {
			t.Fatalf("reading referred_by: %v", err)
		}
		return v
	}

	if err := initDB(server.db.DB); err != nil {
		t.Fatalf("initDB: %v", err)
	}
	if got := readBy(b); got != a {
		t.Errorf("B referred_by: got %q want %q", got, a)
	}
	if got := readBy(d); got != c {
		t.Errorf("D referred_by: got %q want %q", got, c)
	}
	if got := readBy(a); got != "" {
		t.Errorf("A referred_by: got %q want empty", got)
	}

	if err := initDB(server.db.DB); err != nil {
		t.Fatalf("second initDB: %v", err)
	}
	if got := readBy(b); got != a {
		t.Errorf("B referred_by after second initDB: got %q want %q", got, a)
	}
	if got := readBy(d); got != c {
		t.Errorf("D referred_by after second initDB: got %q want %q", got, c)
	}
}
