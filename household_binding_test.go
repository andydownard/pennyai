package main

// LST-6 (L17-share-invite): an invite or a list share link works only while
// its creator still belongs to the household it points to.

import (
	"net/http"
	"strings"
	"testing"
)

// hbInvite mints a Settings invite for cookie and returns its code.
func hbInvite(t *testing.T, server *Server, cookie *http.Cookie) string {
	t.Helper()
	rr := doRequest(server.handleInvite, "POST", "/api/settings/invite", nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK {
		t.Fatalf("invite: want 200, got %d: %s", rr.Code, rr.Body.String())
	}
	code, _ := parseJSON(rr)["code"].(string)
	return code
}

func hbJoin(t *testing.T, server *Server, cookie *http.Cookie, code string, want int) {
	t.Helper()
	// confirm_leave: a join that leaves a shared household needs the yes.
	rr := doRequest(server.handleJoin, "POST", "/api/join", map[string]interface{}{"code": code, "confirm_leave": true}, []*http.Cookie{cookie})
	if rr.Code != want {
		t.Fatalf("join: want %d, got %d: %s", want, rr.Code, rr.Body.String())
	}
}

func hbLeave(t *testing.T, server *Server, cookie *http.Cookie) {
	t.Helper()
	rr := doRequest(server.handleLeaveHousehold, "POST", "/api/settings/leave-household", nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK {
		t.Fatalf("leave: want 200, got %d: %s", rr.Code, rr.Body.String())
	}
}

// Cross-user: after the sharer moves into B's household, A's old link must not
// show B's list.
func TestSharedView_SharerChangedHousehold_Gone(t *testing.T) {
	server := newTestServer(t)
	cookieA, userA := loginUser(t, server, "5551710001")
	cookieB, userB := loginUser(t, server, "5551710002")
	createListItem(t, server.db, userA, "Milk", "Dairy & Eggs")
	createListItem(t, server.db, userB, "Secret Item", "Pantry")

	share := siShare(t, server, cookieA)
	hbJoin(t, server, cookieA, hbInvite(t, server, cookieB), http.StatusOK)

	for _, c := range []*http.Cookie{nil, cookieB} {
		rr := siView(server, share, c)
		if rr.Code != http.StatusGone {
			t.Fatalf("cookie=%v: want 410, got %d: %s", c != nil, rr.Code, rr.Body.String())
		}
		if strings.Contains(rr.Body.String(), "Secret Item") {
			t.Fatal("stale share link shows the new household's items")
		}
		if got := parseJSON(rr)["error"]; got != "This share link has expired" {
			t.Errorf("error = %v", got)
		}
	}
}

// C2: after the sharer leaves the household, the link offers no join.
func TestSharedView_SharerLeftHousehold_OffersNoJoin(t *testing.T) {
	server := newTestServer(t)
	cookieA, userA := loginUser(t, server, "5551710011")
	cookieB, _ := loginUser(t, server, "5551710012")
	createListItem(t, server.db, userA, "Milk", "Dairy & Eggs")

	share := siShare(t, server, cookieA)
	// A solo leave is a no-op (L23 PTS-6), so A shares the household with C
	// first and the leave is real.
	cookieC, _ := loginUser(t, server, "5551710013")
	hbJoin(t, server, cookieC, hbInvite(t, server, cookieA), http.StatusOK)
	hbLeave(t, server, cookieA)

	for _, c := range []*http.Cookie{nil, cookieB} {
		rr := siView(server, share, c)
		resp := parseJSON(rr)
		if _, ok := resp["invite_code"]; ok {
			t.Errorf("cookie=%v: invite_code offered after the sharer left", c != nil)
		}
		if _, ok := resp["can_join"]; ok {
			t.Errorf("cookie=%v: can_join offered after the sharer left", c != nil)
		}
		if rr.Code != http.StatusGone {
			t.Errorf("cookie=%v: want 410, got %d", c != nil, rr.Code)
		}
	}
}

// Positive: no household change, the link still serves A's items.
func TestSharedView_SharerStillInHousehold_Serves(t *testing.T) {
	server := newTestServer(t)
	cookieA, userA := loginUser(t, server, "5551710021")
	createListItem(t, server.db, userA, "Butter", "Dairy & Eggs")
	share := siShare(t, server, cookieA)

	rr := siView(server, share, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", rr.Code)
	}
	items, _ := parseJSON(rr)["items"].([]interface{})
	if len(items) != 1 || items[0].(map[string]interface{})["name"] != "Butter" {
		t.Errorf("items = %v", items)
	}
}

// Legacy links with no household keep working.
func TestSharedView_LegacyLinkWithoutHousehold_Serves(t *testing.T) {
	server := newTestServer(t)
	cookieA, userA := loginUser(t, server, "5551710031")
	createListItem(t, server.db, userA, "Jam", "Pantry")
	share := siShare(t, server, cookieA)
	server.db.Exec("UPDATE shared_links SET household_id = NULL WHERE code = ?", share)
	if rr := siView(server, share, nil); rr.Code != http.StatusOK {
		t.Fatalf("NULL household: want 200, got %d", rr.Code)
	}
	server.db.Exec("UPDATE shared_links SET household_id = 0 WHERE code = ?", share)
	if rr := siView(server, share, nil); rr.Code != http.StatusOK {
		t.Fatalf("0 household: want 200, got %d", rr.Code)
	}
}

// A and B share H1 (A joined B's). A mints an invite, then leaves. C's join
// with that code fails and C stays where C was.
func TestJoin_InviteFromFormerMemberRejected(t *testing.T) {
	server := newTestServer(t)
	cookieA, _ := loginUser(t, server, "5551710041")
	cookieB, _ := loginUser(t, server, "5551710042")
	cookieC, userC := loginUser(t, server, "5551710043")

	hbJoin(t, server, cookieA, hbInvite(t, server, cookieB), http.StatusOK)
	code := hbInvite(t, server, cookieA)
	hbLeave(t, server, cookieA)

	before := getUserHouseholdID(server.db, userC)
	hbJoin(t, server, cookieC, code, http.StatusGone)
	if after := getUserHouseholdID(server.db, userC); after != before {
		t.Fatalf("C moved from household %d to %d", before, after)
	}
}

// A mints an invite for H1, then joins H2 through B's invite; A's old code
// must not admit C to H1. This exercises the claim predicate, not leave.
func TestJoin_InviteCreatorMovedByJoining_Rejected(t *testing.T) {
	server := newTestServer(t)
	cookieA, _ := loginUser(t, server, "5551710051")
	cookieB, _ := loginUser(t, server, "5551710052")
	cookieC, userC := loginUser(t, server, "5551710053")

	code := hbInvite(t, server, cookieA)
	hbJoin(t, server, cookieA, hbInvite(t, server, cookieB), http.StatusOK)

	before := getUserHouseholdID(server.db, userC)
	hbJoin(t, server, cookieC, code, http.StatusGone)
	if after := getUserHouseholdID(server.db, userC); after != before {
		t.Fatalf("C moved from household %d to %d", before, after)
	}
	if n := siCount(t, server, "SELECT COUNT(*) FROM invites WHERE code = ? AND used_by IS NULL", code); n != 1 {
		t.Error("rejected join marked the invite used")
	}
}

// Positive: while the creator stays, the invite works.
func TestJoin_InviteWorksWhileCreatorStays(t *testing.T) {
	server := newTestServer(t)
	cookieA, userA := loginUser(t, server, "5551710061")
	cookieC, userC := loginUser(t, server, "5551710062")

	hbJoin(t, server, cookieC, hbInvite(t, server, cookieA), http.StatusOK)
	if getUserHouseholdID(server.db, userC) != getUserHouseholdID(server.db, userA) {
		t.Fatal("C is not in A's household")
	}
}

// Leaving expires the leaver's open invites and nobody else's.
func TestLeaveHousehold_ExpiresOwnOpenInvites(t *testing.T) {
	server := newTestServer(t)
	cookieA, userA := loginUser(t, server, "5551710071")
	cookieB, userB := loginUser(t, server, "5551710072")
	cookieD, _ := loginUser(t, server, "5551710073")

	hbJoin(t, server, cookieA, hbInvite(t, server, cookieB), http.StatusOK)
	usedByD := hbInvite(t, server, cookieA)
	hbJoin(t, server, cookieD, usedByD, http.StatusOK)
	hbInvite(t, server, cookieA)
	hbInvite(t, server, cookieA)
	bCode := hbInvite(t, server, cookieB)

	var usedExpBefore string
	server.db.QueryRow("SELECT expires_at::text FROM invites WHERE code = ?", usedByD).Scan(&usedExpBefore)

	hbLeave(t, server, cookieA)

	if n := siCount(t, server, "SELECT COUNT(*) FROM invites WHERE created_by = ? AND used_by IS NULL AND expires_at > NOW()", userA); n != 0 {
		t.Errorf("%d of A's open invites still live after leave", n)
	}
	if n := siCount(t, server, "SELECT COUNT(*) FROM invites WHERE code = ? AND expires_at > NOW()", bCode); n != 1 {
		t.Error("B's invite was expired by A leaving")
	}
	if n := siCount(t, server, "SELECT COUNT(*) FROM invites WHERE created_by = ? AND used_by IS NULL", userB); n != 1 {
		t.Error("B's invite changed")
	}
	var usedExpAfter string
	server.db.QueryRow("SELECT expires_at::text FROM invites WHERE code = ?", usedByD).Scan(&usedExpAfter)
	if usedExpAfter != usedExpBefore {
		t.Errorf("A's used invite changed: %s -> %s", usedExpBefore, usedExpAfter)
	}
}

// Idempotency: leaving twice leaves the user in exactly one household.
func TestLeaveHousehold_Twice(t *testing.T) {
	server := newTestServer(t)
	cookieA, userA := loginUser(t, server, "5551710081")
	cookieB, _ := loginUser(t, server, "5551710082")
	hbJoin(t, server, cookieA, hbInvite(t, server, cookieB), http.StatusOK)

	hbLeave(t, server, cookieA)
	hbLeave(t, server, cookieA)
	if n := siCount(t, server, "SELECT COUNT(*) FROM household_members WHERE user_id = ?", userA); n != 1 {
		t.Fatalf("household_members rows = %d, want 1", n)
	}
}

// Auth: leaving needs a session.
func TestLeaveHousehold_Unauthenticated401(t *testing.T) {
	server := newTestServer(t)
	rr := doRequest(server.handleLeaveHousehold, "POST", "/api/settings/leave-household", nil, nil)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("want 401, got %d", rr.Code)
	}
}
