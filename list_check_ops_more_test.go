package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// More regression tests for the PR 164 review.

// /urgent and /claim keep the lenient body: an invalid one still flips.
func TestUrgent_InvalidBodyStillFlips(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552910019")
	itemID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")
	req := httptest.NewRequest("PATCH", fmt.Sprintf("/api/list/%d/urgent", itemID), strings.NewReader("not json"))
	req.AddCookie(cookie)
	rr := httptest.NewRecorder()
	server.handleList(rr, req)
	if rr.Code != http.StatusOK || l26Column(t, server, itemID, "urgent") != 1 {
		t.Fatalf("status %d urgent %d", rr.Code, l26Column(t, server, itemID, "urgent"))
	}
}

// A housemate's item, a scoped op from a current member: applied.
func TestCheckOp_HousemateItemWithScope_Applies(t *testing.T) {
	server := newTestServer(t)
	_, ownerID := loginUser(t, server, "5552910020")
	memberCookie, memberID := loginUser(t, server, "5552910021")
	l26JoinHousehold(t, server, ownerID, memberID)
	itemID := createListItem(t, server.db, ownerID, "Milk", "Dairy & Eggs")
	rr := l26Patch(server, togglePath(itemID), scopedOp(true, "op-hm", memberID, opHousehold(t, server, memberID), intp(0)), memberCookie)
	if rr.Code != http.StatusOK || !l26Item(t, rr).Checked {
		t.Fatalf("status %d body %s", rr.Code, rr.Body.String())
	}
}

// A plain set-state request (no op fields) answers without op_version.
func TestCheckOp_PlainSetHasNoOpVersion(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552910022")
	itemID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")
	rr := l26Patch(server, togglePath(itemID), map[string]bool{"checked": true}, cookie)
	if strings.Contains(rr.Body.String(), "op_version") {
		t.Fatalf("plain set answered with op_version: %s", rr.Body.String())
	}
}

// A refused scope op is not recorded, so the right session can still apply it.
func TestCheckOp_ScopeRefusalIsNotRecorded(t *testing.T) {
	server := newTestServer(t)
	cookieA, userA := loginUser(t, server, "5552910023")
	cookieB, userB := loginUser(t, server, "5552910024")
	l26JoinHousehold(t, server, userA, userB)
	itemID := createListItem(t, server.db, userA, "Milk", "Dairy & Eggs")
	h := opHousehold(t, server, userA)
	l26Patch(server, togglePath(itemID), scopedOp(true, "op-s", userA, h, nil), cookieB)
	rr := l26Patch(server, togglePath(itemID), scopedOp(true, "op-s", userA, h, nil), cookieA)
	if rr.Code != http.StatusOK || !l26Item(t, rr).Checked {
		t.Fatalf("status %d body %s", rr.Code, rr.Body.String())
	}
}

func TestHouseholdStore_MalformedBody400(t *testing.T) {
	server := newTestServer(t)
	cookie, _ := loginUser(t, server, "5552920008")
	for _, body := range []interface{}{map[string]int{"store_name": 3}, map[string]string{}} {
		if rr := doRequest(server.handleHouseholdStore, "PUT", "/api/household/store", body, []*http.Cookie{cookie}); rr.Code != http.StatusBadRequest {
			t.Errorf("body %v: status %d, want 400", body, rr.Code)
		}
	}
}

func TestHouseholdStore_SharedByTheHousehold(t *testing.T) {
	server := newTestServer(t)
	cookieA, userA := loginUser(t, server, "5552920009")
	_, userB := loginUser(t, server, "5552920010")
	l26JoinHousehold(t, server, userA, userB)
	doRequest(server.handleHouseholdStore, "PUT", "/api/household/store", map[string]string{"store_name": "  Aldi  "}, []*http.Cookie{cookieA})
	if name, _ := householdSelectedStore(server.db, int64(opHousehold(t, server, userB))); name != "Aldi" {
		t.Fatalf("housemate sees %q, want Aldi (trimmed)", name)
	}
}
