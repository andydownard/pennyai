package main

import (
	"net/http"
	"testing"
)

// PTS-6: leaving is a no-op for a user already alone in a household, and a
// repeated join by someone already in the household answers 200.

func householdOf(t *testing.T, server *Server, userID string) int {
	t.Helper()
	return countRows(t, server, "SELECT COALESCE(household_id, 0) FROM users WHERE id = ?", userID)
}

// putInHousehold moves userID into household hid, as a join would.
func putInHousehold(t *testing.T, server *Server, userID string, hid int) {
	t.Helper()
	if _, err := server.db.Exec("DELETE FROM household_members WHERE user_id = ?", userID); err != nil {
		t.Fatal(err)
	}
	if _, err := server.db.Exec("UPDATE users SET household_id = ? WHERE id = ?", hid, userID); err != nil {
		t.Fatal(err)
	}
	if _, err := server.db.Exec("INSERT INTO household_members (household_id, user_id, role) VALUES (?, ?, 'member')", hid, userID); err != nil {
		t.Fatal(err)
	}
}

func TestLeave_SoloIsNoOp(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552310001")
	hid := householdOf(t, server, userID)
	households := countRows(t, server, "SELECT COUNT(*) FROM households")

	for i := 0; i < 2; i++ {
		rr := doRequest(server.handleLeaveHousehold, "POST", "/api/settings/leave-household", nil, []*http.Cookie{cookie})
		if rr.Code != http.StatusOK {
			t.Fatalf("leave %d: got %d, want 200: %s", i, rr.Code, rr.Body.String())
		}
		if parseJSON(rr)["success"] != true {
			t.Errorf("leave %d: want success=true, got %s", i, rr.Body.String())
		}
	}
	if got := householdOf(t, server, userID); got != hid {
		t.Errorf("household_id: got %d, want %d (unchanged)", got, hid)
	}
	if n := countRows(t, server, "SELECT COUNT(*) FROM households"); n != households {
		t.Errorf("households: got %d, want %d", n, households)
	}
	if n := countRows(t, server, "SELECT COUNT(*) FROM household_members WHERE user_id = ?", userID); n != 1 {
		t.Errorf("membership rows: got %d, want 1", n)
	}
}

func TestLeave_SharedThenRepeat(t *testing.T) {
	server := newTestServer(t)
	_, userA := loginUser(t, server, "5552310002")
	cookieB, userB := loginUser(t, server, "5552310003")
	hidA := householdOf(t, server, userA)
	putInHousehold(t, server, userB, hidA)

	rr := doRequest(server.handleLeaveHousehold, "POST", "/api/settings/leave-household", nil, []*http.Cookie{cookieB})
	if rr.Code != http.StatusOK {
		t.Fatalf("first leave: got %d, want 200: %s", rr.Code, rr.Body.String())
	}
	hidB := householdOf(t, server, userB)
	if hidB == 0 || hidB == hidA {
		t.Fatalf("B after leaving: household %d, want a new one (A's is %d)", hidB, hidA)
	}
	if got := householdOf(t, server, userA); got != hidA {
		t.Errorf("A's household: got %d, want %d", got, hidA)
	}
	households := countRows(t, server, "SELECT COUNT(*) FROM households")

	rr = doRequest(server.handleLeaveHousehold, "POST", "/api/settings/leave-household", nil, []*http.Cookie{cookieB})
	if rr.Code != http.StatusOK {
		t.Fatalf("second leave: got %d, want 200: %s", rr.Code, rr.Body.String())
	}
	if n := countRows(t, server, "SELECT COUNT(*) FROM households"); n != households {
		t.Errorf("second leave made a household: %d -> %d", households, n)
	}
	if got := householdOf(t, server, userB); got != hidB {
		t.Errorf("B's household after second leave: got %d, want %d", got, hidB)
	}
}

func TestLeave_DoesNotTouchOtherMembers(t *testing.T) {
	server := newTestServer(t)
	_, userA := loginUser(t, server, "5552310004")
	cookieB, userB := loginUser(t, server, "5552310005")
	hidA := householdOf(t, server, userA)
	putInHousehold(t, server, userB, hidA)

	rr := doRequest(server.handleLeaveHousehold, "POST", "/api/settings/leave-household", nil, []*http.Cookie{cookieB})
	if rr.Code != http.StatusOK {
		t.Fatalf("leave: got %d, want 200", rr.Code)
	}
	if got := householdOf(t, server, userA); got != hidA {
		t.Errorf("A's household: got %d, want %d", got, hidA)
	}
	if n := countRows(t, server, "SELECT COUNT(*) FROM household_members WHERE user_id = ? AND household_id = ?", userA, hidA); n != 1 {
		t.Errorf("A's membership rows: got %d, want 1", n)
	}
	if n := countRows(t, server, "SELECT COUNT(*) FROM household_members WHERE user_id = ? AND household_id = ?", userB, hidA); n != 0 {
		t.Errorf("B still a member of A's household")
	}
}

func joinCode(t *testing.T, server *Server, inviter *http.Cookie) string {
	t.Helper()
	rr := doRequest(server.handleInvite, "POST", "/api/settings/invite", nil, []*http.Cookie{inviter})
	if rr.Code != http.StatusOK {
		t.Fatalf("invite: got %d: %s", rr.Code, rr.Body.String())
	}
	return parseJSON(rr)["code"].(string)
}

func TestJoin_RetryAfterSuccessIs200(t *testing.T) {
	server := newTestServer(t)
	cookieA, userA := loginUser(t, server, "5552310006")
	cookieB, userB := loginUser(t, server, "5552310007")
	code := joinCode(t, server, cookieA)

	rr := doRequest(server.handleJoin, "POST", "/api/join", map[string]string{"code": code}, []*http.Cookie{cookieB})
	if rr.Code != http.StatusOK {
		t.Fatalf("join: got %d, want 200: %s", rr.Code, rr.Body.String())
	}
	points := countRows(t, server, "SELECT COALESCE(referral_points, 0) FROM users WHERE id = ?", userA)

	rr = doRequest(server.handleJoin, "POST", "/api/join", map[string]string{"code": code}, []*http.Cookie{cookieB})
	if rr.Code != http.StatusOK {
		t.Fatalf("repeat join: got %d, want 200: %s", rr.Code, rr.Body.String())
	}
	if msg, _ := parseJSON(rr)["message"].(string); msg != "You're already in this household." {
		t.Errorf("repeat join message: got %q", msg)
	}
	if got := countRows(t, server, "SELECT COALESCE(referral_points, 0) FROM users WHERE id = ?", userA); got != points {
		t.Errorf("A's points: got %d, want %d", got, points)
	}
	if n := countRows(t, server, "SELECT COUNT(*) FROM household_members WHERE user_id = ?", userB); n != 1 {
		t.Errorf("B's membership rows: got %d, want 1", n)
	}
	if got := householdOf(t, server, userB); got != householdOf(t, server, userA) {
		t.Errorf("B's household %d, want A's %d", got, householdOf(t, server, userA))
	}
}

func TestJoin_UsedInviteStill410ForOthers(t *testing.T) {
	server := newTestServer(t)
	cookieA, userA := loginUser(t, server, "5552310008")
	cookieB, _ := loginUser(t, server, "5552310009")
	cookieC, userC := loginUser(t, server, "5552310010")
	code := joinCode(t, server, cookieA)
	hidC := householdOf(t, server, userC)

	if rr := doRequest(server.handleJoin, "POST", "/api/join", map[string]string{"code": code}, []*http.Cookie{cookieB}); rr.Code != http.StatusOK {
		t.Fatalf("B's join: got %d, want 200", rr.Code)
	}
	if rr := doRequest(server.handleJoin, "POST", "/api/join", map[string]string{"code": code}, []*http.Cookie{cookieC}); rr.Code != http.StatusGone {
		t.Errorf("C's join with a used code: got %d, want 410", rr.Code)
	}
	if got := householdOf(t, server, userC); got != hidC || got == householdOf(t, server, userA) {
		t.Errorf("C's household changed: %d -> %d", hidC, got)
	}
}
